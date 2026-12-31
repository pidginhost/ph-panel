package service_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// staticZoneFixture is a static site on a node that is also ns1, with a
// second DNS-only node as ns2. Both nameserver names are inside the site's
// domain, and one of its aliases is outside.
type staticZoneFixture struct {
	db        *sql.DB
	web, ns2  *models.Node
	accountID uuid.UUID
	site      *models.Domain
	names     *staticsite.Service
	creator   *service.ZoneCreator
}

func newStaticZoneFixture(t *testing.T, aliases ...string) *staticZoneFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	node := func(kind, ipv4, ipv6 string) *models.Node {
		n := &models.Node{
			Name: "static-zone-" + uuid.NewString()[:8], Hostname: "node-" + uuid.NewString()[:8] + ".example.net",
			IPAddress: ipv4, IPv6Address: ipv6, NodeType: kind, Mode: models.NodeModeAllInOne,
			Status: models.NodeStatusActive, MaxAccounts: 100, AgentURL: "bufnet://agent", AgentToken: "test", DNSEnabled: true,
		}
		require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
		return n
	}
	f := &staticZoneFixture{
		db: db, web: node(models.NodeTypeStatic, "192.0.2.10", ""), ns2: node(models.NodeTypeDNSOnly, "192.0.2.20", "2001:db8::20"),
		names: staticsite.NewService(db, nil, nil, nil, nil, time.Minute), creator: service.NewZoneCreator(db),
	}
	f.accountID = f.staticAccount(t)
	f.site = f.addSite(t, "phost-"+uuid.NewString()[:8]+".example")
	for _, alias := range aliases {
		require.NoError(t, f.names.AddName(t.Context(), f.site, alias+f.site.Name))
	}
	f.bindFleet(t, f.fleet()...)
	return f
}

func (f *staticZoneFixture) staticAccount(t *testing.T) uuid.UUID {
	t.Helper()
	user, account := uuid.New(), uuid.New()
	_, err := f.db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id = $1`, user) })
	_, err = f.db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $2, $3, $4, '/home/test', 'active', 'static', 'static', '')`, account, user, f.web.ID, account.String()+".example")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM accounts WHERE id = $1`, account) })
	return account
}

// addSite creates the site the way the account API does.
func (f *staticZoneFixture) addSite(t *testing.T, name string) *models.Domain {
	t.Helper()
	d := &models.Domain{AccountID: f.accountID, Name: name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive,
		OwnershipVerifiedVia: models.OwnershipViaOwner}
	require.NoError(t, service.NewLimitChecker(f.db).AddDomain(t.Context(), d))
	return d
}

func (f *staticZoneFixture) fleet() []service.FleetNameserver {
	return []service.FleetNameserver{
		{Name: "ns1." + f.site.Name, NodeID: f.web.ID},
		{Name: "ns2." + f.site.Name, NodeID: f.ns2.ID},
	}
}

// bindFleet makes entries the fleet nameservers for the rest of the test.
func (f *staticZoneFixture) bindFleet(t *testing.T, entries ...service.FleetNameserver) {
	t.Helper()
	setNameservers(t, f.db, "placeholder.example")
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "entries": entries})
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE system_settings SET value = $2 WHERE key = $1`, service.FleetNameserversKey, string(raw))
	require.NoError(t, err)
}

func (f *staticZoneFixture) records(t *testing.T, domainID uuid.UUID) []string {
	t.Helper()
	zone, err := repo.NewDnsZoneRepo(f.db).FindByDomainID(t.Context(), domainID)
	require.NoError(t, err)
	require.NotNil(t, zone)
	rows, err := repo.NewDnsRecordRepo(f.db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	out := make([]string, 0, len(rows))
	for _, rec := range rows {
		out = append(out, fmt.Sprintf("%s %d %s %s", rec.Name, rec.TTL, rec.Type, rec.Content))
	}
	sort.Strings(out)
	return out
}

// wantRecords is what the fixture's zone holds with the alias www.
func (f *staticZoneFixture) wantRecords() []string {
	want := []string{
		"@ 3600 A 192.0.2.10",
		"@ 3600 NS ns1." + f.site.Name + ".",
		"@ 3600 NS ns2." + f.site.Name + ".",
		"ns1 3600 A 192.0.2.10",
		"ns2 3600 A 192.0.2.20",
		"ns2 3600 AAAA 2001:db8::20",
		"www 3600 A 192.0.2.10",
	}
	sort.Strings(want)
	return want
}

func TestEnableStaticZone(t *testing.T) {
	f := newStaticZoneFixture(t, "www.")
	other := "other-" + uuid.NewString()[:8] + ".example"
	require.NoError(t, f.names.AddName(t.Context(), f.site, other))
	require.Zero(t, zoneCount(t, f.db, f.site.ID), "adding a static site creates no zone")

	zone, created, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, f.site.ID, zone.DomainID)
	require.Equal(t, models.DnsZoneStatusActive, zone.Status)
	require.Equal(t, []string{"ns1." + f.site.Name + ".", "ns2." + f.site.Name + "."}, []string(zone.Nameservers))
	require.Equal(t, f.wantRecords(), f.records(t, f.site.ID))
	var aliasZones int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		WHERE d.alias_target_domain_id = $1`, f.site.ID).Scan(&aliasZones))
	require.Zero(t, aliasZones, "aliases get no zone of their own")
}

// Without a www name on the site nothing answers there, so it gets no
// address. An IPv6 address of the site's node is published for every name.
func TestEnableStaticZoneNamesAndIPv6(t *testing.T) {
	f := newStaticZoneFixture(t, "a.shop.")
	_, err := f.db.Exec(`UPDATE nodes SET ipv6_address = '2001:db8::10' WHERE id = $1`, f.web.ID)
	require.NoError(t, err)
	// Nameservers outside the zone get no address in it.
	f.bindFleet(t, service.FleetNameserver{Name: "ns1.fleet.test", NodeID: f.web.ID}, service.FleetNameserver{Name: "ns2.fleet.test", NodeID: uuid.New()})

	_, created, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, []string{
		"@ 3600 A 192.0.2.10",
		"@ 3600 AAAA 2001:db8::10",
		"@ 3600 NS ns1.fleet.test.",
		"@ 3600 NS ns2.fleet.test.",
		"a.shop 3600 A 192.0.2.10",
		"a.shop 3600 AAAA 2001:db8::10",
	}, f.records(t, f.site.ID))
}

func TestEnableStaticZoneTwice(t *testing.T) {
	t.Run("one after the other", func(t *testing.T) {
		f := newStaticZoneFixture(t, "www.")
		first, created, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
		require.NoError(t, err)
		require.True(t, created)
		// Names added later get their records by hand.
		require.NoError(t, f.names.AddName(t.Context(), f.site, "later."+f.site.Name))

		again, created, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
		require.NoError(t, err)
		require.False(t, created)
		require.Equal(t, first, again)
		require.Equal(t, f.wantRecords(), f.records(t, f.site.ID))
	})
	t.Run("at once", func(t *testing.T) {
		f := newStaticZoneFixture(t, "www.")
		const callers = 8
		zones := make([]*models.DnsZone, callers)
		created := make([]bool, callers)
		errs := make([]error, callers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range callers {
			wg.Go(func() {
				<-start
				zones[i], created[i], errs[i] = f.creator.EnableStaticZone(t.Context(), f.site.ID)
			})
		}
		close(start)
		wg.Wait()
		creators := 0
		for i := range callers {
			require.NoError(t, errs[i])
			require.Equal(t, zones[0], zones[i])
			if created[i] {
				creators++
			}
		}
		require.Equal(t, 1, creators)
		require.Equal(t, 1, zoneCount(t, f.db, f.site.ID))
		require.Equal(t, f.wantRecords(), f.records(t, f.site.ID))
	})
}

func TestEnableStaticZoneRefusals(t *testing.T) {
	exec := func(t *testing.T, f *staticZoneFixture, query string, args ...any) {
		t.Helper()
		_, err := f.db.Exec(query, args...)
		require.NoError(t, err)
	}
	for name, tc := range map[string]struct {
		want error
		// prepare returns the domain to turn on when it is not the site.
		prepare func(*testing.T, *staticZoneFixture) uuid.UUID
	}{
		"hosting account": {service.ErrNotStaticAccount, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			d := seedZoneCreatorDomain(t, f.db)
			exec(t, f, `UPDATE domains SET name = $2 WHERE id = $1`, d.ID, "host-"+uuid.NewString()[:8]+".example")
			return d.ID
		}},
		"alias": {service.ErrDomainIsAlias, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			name := "alias-" + uuid.NewString()[:8] + ".example"
			require.NoError(t, f.names.AddName(t.Context(), f.site, name))
			alias, err := repo.NewDomainRepo(f.db).FindActiveByName(t.Context(), name)
			require.NoError(t, err)
			return alias.ID
		}},
		"below a registrable name": {service.ErrDomainNotRegistrable, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			return f.addSite(t, "shop."+f.site.Name).ID
		}},
		"node without DNS": {service.ErrNodeDNSDisabled, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			exec(t, f, `UPDATE nodes SET dns_enabled = false WHERE id = $1`, f.web.ID)
			return uuid.Nil
		}},
		"no fleet nameservers": {service.ErrFleetNameserversUnset, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			setNameservers(t, f.db)
			return uuid.Nil
		}},
		"nameserver without a node": {service.ErrNodeAddressMissing, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			fleet := f.fleet()
			fleet[1].NodeID = uuid.New()
			f.bindFleet(t, fleet...)
			return uuid.Nil
		}},
		"nameserver without an address": {service.ErrNodeAddressMissing, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			exec(t, f, `UPDATE nodes SET ip_address = '', ipv6_address = '' WHERE id = $1`, f.ns2.ID)
			return uuid.Nil
		}},
		"nameserver with an invalid address": {service.ErrNodeAddressMissing, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			exec(t, f, `UPDATE nodes SET ip_address = 'ns2.example.net' WHERE id = $1`, f.ns2.ID)
			return uuid.Nil
		}},
		"removed domain": {service.ErrDomainRemoved, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			exec(t, f, `UPDATE domains SET status = 'deleted' WHERE id = $1`, f.site.ID)
			return uuid.Nil
		}},
		"zone still being removed": {service.ErrZoneDeletionPending, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			exec(t, f, `INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
				VALUES ($1, $2, $3, $4, false, false, 'none')`, uuid.New(), f.site.Name, f.ns2.ID, f.accountID)
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE zone = $1`, f.site.Name) })
			return uuid.Nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStaticZoneFixture(t)
			id := tc.prepare(t, f)
			if id == uuid.Nil {
				id = f.site.ID
			}
			zone, created, err := f.creator.EnableStaticZone(t.Context(), id)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, zone)
			require.False(t, created)
			require.Zero(t, zoneCount(t, f.db, id))
		})
	}
}

// Only EnableStaticZone gives a static site a zone, and nothing adds to that
// zone what the site does not serve.
func TestStaticAccountsGetNoZoneElsewhere(t *testing.T) {
	f := newStaticZoneFixture(t)
	mail := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	plain := f.addSite(t, "plain-"+uuid.NewString()[:8]+".example")
	_, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	want := f.records(t, f.site.ID)

	zones, domains := repo.NewDnsZoneRepo(f.db), repo.NewDomainRepo(f.db)
	events := service.NewEventDispatcher()
	hooks := service.RegisterDNSHooks(events, zones, repo.NewDnsRecordRepo(f.db), domains,
		repo.NewNodeRepo(f.db), repo.NewAccountRepo(f.db), f.creator)
	mailDNS := mail.mailDNS(events)
	hooks.WithMailDNS(mailDNS)
	hooks.WithCAA(service.NewCAAService(f.db, events))
	// Dependent work runs before Emit returns.
	ctx, _ := service.SynchronousAgentPushes(t.Context())

	check := func(step string) {
		t.Helper()
		require.Zero(t, zoneCount(t, f.db, plain.ID), step)
		require.Equal(t, want, f.records(t, f.site.ID), step)
	}
	zone, err := f.creator.EnsureZone(ctx, plain)
	require.NoError(t, err)
	require.Nil(t, zone)
	// Some callers know only the domain's id and name.
	zone, err = f.creator.EnsureZone(ctx, &models.Domain{ID: plain.ID, Name: plain.Name})
	require.NoError(t, err)
	require.Nil(t, zone)
	check("zone requested")
	events.Emit(ctx, service.Event{Type: service.EventDomainCreated, AccountID: f.accountID, Domain: plain})
	check("domain created")
	require.NoError(t, hooks.BackfillZones(ctx))
	check("backfill")
	events.Emit(ctx, service.Event{Type: service.EventAccountAddressChanged, AccountID: f.accountID, NodeID: &f.web.ID, PreviousNodeID: &f.web.ID})
	check("account address changed")
	for _, d := range []*models.Domain{f.site, plain} {
		require.NoError(t, mailDNS.EnsureForDomain(ctx, f.accountID, d.ID, f.web.ID))
	}
	check("mail DNS")
}

func TestStaticAccountWithZoneCannotMove(t *testing.T) {
	f := newStaticZoneFixture(t)
	check := func() error {
		tx, err := f.db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		defer tx.Rollback() //nolint:errcheck
		return (&service.DNSClusterGuard{}).CheckAccountMove(t.Context(), tx, f.accountID)
	}
	require.NoError(t, check(), "a static account without a zone moves")
	_, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.ErrorIs(t, check(), service.ErrClusterMoveUnavailable)
}
