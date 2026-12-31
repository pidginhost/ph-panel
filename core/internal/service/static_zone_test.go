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

func (f *staticZoneFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(query, args...)
	require.NoError(t, err)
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

	zone, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Equal(t, service.StaticZoneChange{Created: true}, change)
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
// address. The node answers for sites on a dedicated IPv6 address only, so
// its own is published for nameserver names alone.
func TestEnableStaticZoneNamesAndIPv6(t *testing.T) {
	f := newStaticZoneFixture(t, "a.shop.")
	f.exec(t, `UPDATE nodes SET ipv6_address = '2001:db8::10' WHERE id = $1`, f.web.ID)
	// A nameserver outside the zone gets no address in it.
	f.bindFleet(t, f.fleet()[0], service.FleetNameserver{Name: "ns2.fleet.test", NodeID: uuid.New()})

	_, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Equal(t, service.StaticZoneChange{Created: true}, change)
	require.Equal(t, []string{
		"@ 3600 A 192.0.2.10",
		"@ 3600 NS ns1." + f.site.Name + ".",
		"@ 3600 NS ns2.fleet.test.",
		"a.shop 3600 A 192.0.2.10",
		"ns1 3600 A 192.0.2.10",
		"ns1 3600 AAAA 2001:db8::10",
	}, f.records(t, f.site.ID))
}

// A nameserver can join the fleet after the zone was made. Nobody may write
// its record by hand then, so the same request adds it.
func TestEnableStaticZoneAddsNewNameservers(t *testing.T) {
	f := newStaticZoneFixture(t)
	fleet := f.fleet()
	f.bindFleet(t, fleet[1])
	first, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	before := f.records(t, f.site.ID)
	require.NotContains(t, before, "ns1 3600 A 192.0.2.10")

	f.bindFleet(t, fleet...)
	// The address an existing nameserver has is not this request's to change.
	f.exec(t, `UPDATE nodes SET ip_address = '192.0.2.21', ipv6_address = '' WHERE id = $1`, f.ns2.ID)
	f.exec(t, `UPDATE nodes SET ip_address = '' WHERE id = $1`, f.web.ID)
	_, _, err = f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.ErrorIs(t, err, service.ErrNodeAddressMissing)
	require.Equal(t, before, f.records(t, f.site.ID))

	f.exec(t, `UPDATE nodes SET ip_address = '192.0.2.10', ipv6_address = '2001:db8::10' WHERE id = $1`, f.web.ID)
	second, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Equal(t, service.StaticZoneChange{AddedNameservers: []string{"ns1." + f.site.Name}}, change)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, first.Serial+1, second.Serial, "two new records raise the serial once")
	want := append(before, "ns1 3600 A 192.0.2.10", "ns1 3600 AAAA 2001:db8::10")
	sort.Strings(want)
	require.Equal(t, want, f.records(t, f.site.ID))

	third, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Zero(t, change)
	require.Equal(t, second, third)
	require.Equal(t, want, f.records(t, f.site.ID))

	// A complete zone needs neither the nameservers' nodes nor a fleet.
	fleet[1].NodeID = uuid.New()
	f.bindFleet(t, fleet...)
	_, change, err = f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Zero(t, change)
	setNameservers(t, f.db)
	_, change, err = f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Zero(t, change)
}

func (f *staticZoneFixture) addRecord(t *testing.T, zone *models.DnsZone, recType, name, content string) *models.DnsRecord {
	t.Helper()
	rec := &models.DnsRecord{ZoneID: zone.ID, Type: recType, Name: name, Content: content, TTL: 3600}
	require.NoError(t, repo.NewDnsRecordRepo(f.db).Create(t.Context(), rec))
	return rec
}

// A CNAME written before its name joined the fleet leaves no room for the
// nameserver's address, so the owner must hear about it.
func TestEnableStaticZoneNameserverCNAME(t *testing.T) {
	f := newStaticZoneFixture(t)
	third := service.FleetNameserver{Name: "a." + f.site.Name, NodeID: f.web.ID}
	fleet := f.fleet()
	f.bindFleet(t, fleet[1])
	zone, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	cname := f.addRecord(t, zone, "CNAME", "NS1."+f.site.Name+".", "elsewhere.example.")
	before := f.records(t, f.site.ID)

	// The nameserver a has no records either; it must not be added alone.
	f.bindFleet(t, third, fleet[0], fleet[1])
	got, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.ErrorIs(t, err, service.ErrNameserverRecordConflict)
	require.ErrorContains(t, err, "ns1."+f.site.Name)
	require.Nil(t, got)
	require.Zero(t, change)
	require.Equal(t, before, f.records(t, f.site.ID))
	kept, err := repo.NewDnsZoneRepo(f.db).FindByDomainID(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Equal(t, zone.Serial, kept.Serial)

	require.NoError(t, repo.NewDnsRecordRepo(f.db).Delete(t.Context(), cname.ID))
	_, change, err = f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"a." + f.site.Name, "ns1." + f.site.Name}, change.AddedNameservers)
	require.Contains(t, f.records(t, f.site.ID), "ns1 3600 A 192.0.2.10")
}

// A nameserver with one of its node's two addresses gets the other, unless
// the one it has is not the node's.
func TestEnableStaticZoneCompletesNameserverAddresses(t *testing.T) {
	const v4, v6 = "192.0.2.10", "2001:db8::10"
	for name, tc := range map[string]struct {
		have   map[string][]string
		nodeV6 string
		added  bool
	}{
		"A only":                      {map[string][]string{"A": {v4}}, v6, true},
		"AAAA only":                   {map[string][]string{"AAAA": {v6}}, v6, true},
		"AAAA in another spelling":    {map[string][]string{"AAAA": {"2001:0DB8:0::10"}}, v6, true},
		"A of another host":           {map[string][]string{"A": {"192.0.2.77"}}, v6, false},
		"AAAA of another host":        {map[string][]string{"AAAA": {"2001:db8::77"}}, v6, false},
		"A of the node and another":   {map[string][]string{"A": {v4, "192.0.2.77"}}, v6, false},
		"A only, node without IPv6":   {map[string][]string{"A": {v4}}, "", false},
		"both, one from another host": {map[string][]string{"A": {v4}, "AAAA": {"2001:db8::77"}}, v6, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStaticZoneFixture(t)
			f.exec(t, `UPDATE nodes SET ipv6_address = $2 WHERE id = $1`, f.web.ID, tc.nodeV6)
			fleet := f.fleet()
			f.bindFleet(t, fleet[1])
			zone, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
			require.NoError(t, err)
			for recType, contents := range tc.have {
				for _, content := range contents {
					f.addRecord(t, zone, recType, "ns1", content)
				}
			}
			before := f.records(t, f.site.ID)
			f.bindFleet(t, fleet...)

			got, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
			require.NoError(t, err)
			if !tc.added {
				require.Zero(t, change)
				require.Equal(t, before, f.records(t, f.site.ID))
				require.Equal(t, zone.Serial, got.Serial)
				return
			}
			require.Equal(t, []string{"ns1." + f.site.Name}, change.AddedNameservers)
			require.Equal(t, zone.Serial+1, got.Serial)
			added := "ns1 3600 AAAA " + v6
			if _, hasA := tc.have["A"]; !hasA {
				added = "ns1 3600 A " + v4
			}
			want := append(before, added)
			sort.Strings(want)
			require.Equal(t, want, f.records(t, f.site.ID))

			_, change, err = f.creator.EnableStaticZone(t.Context(), f.site.ID)
			require.NoError(t, err)
			require.Zero(t, change)
		})
	}
}

// dedicate returns a plan with dedicated addresses, which the pool of the
// site's node has.
func (f *staticZoneFixture) dedicate(t *testing.T) *models.Plan {
	t.Helper()
	for _, addr := range []string{"192.0.2.99", "2001:db8::99"} {
		_, err := repo.NewNodeIPRepo(f.db).Add(t.Context(), f.web.ID, addr, "")
		require.NoError(t, err)
	}
	return f.plan(t, true)
}

func (f *staticZoneFixture) plan(t *testing.T, dedicated bool) *models.Plan {
	t.Helper()
	plan := &models.Plan{Name: "Static " + uuid.NewString()[:8], Kind: models.KindStatic, MaxDomains: 10, DedicatedIP: dedicated}
	require.NoError(t, repo.NewPlanRepo(f.db).Create(t.Context(), plan))
	t.Cleanup(func() {
		f.exec(t, `UPDATE accounts SET plan_id = NULL WHERE plan_id = $1`, plan.ID)
		f.exec(t, `UPDATE users SET plan_id = NULL WHERE plan_id = $1`, plan.ID)
		f.exec(t, `DELETE FROM plans WHERE id = $1`, plan.ID)
	})
	return plan
}

// A plan change that gives the account its own addresses either comes first
// and is in the zone, or comes after the zone and updates it.
func TestEnableStaticZoneWaitsForAddressChange(t *testing.T) {
	f := newStaticZoneFixture(t, "www.")
	plan := f.dedicate(t)
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	account, err := service.LockAccountForChange(t.Context(), tx, f.accountID)
	require.NoError(t, err)
	account.PlanID = &plan.ID
	_, err = service.SyncDedicatedIPs(t.Context(), tx, account, true)
	require.NoError(t, err)
	var pid int
	require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))

	done := make(chan error, 1)
	go func() {
		_, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
		done <- err
	}()
	finished := false
	require.Eventually(t, func() bool {
		select {
		case err := <-done:
			finished = true
			done <- err
			return true
		default:
		}
		var blocked bool
		err := f.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond)
	require.False(t, finished, "the zone must wait for the account's change")
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	got := f.records(t, f.site.ID)
	for _, want := range []string{"@ 3600 A 192.0.2.99", "@ 3600 AAAA 2001:db8::99", "www 3600 A 192.0.2.99", "www 3600 AAAA 2001:db8::99", "ns1 3600 A 192.0.2.10"} {
		require.Contains(t, got, want)
	}
}

// The DNS pass after an address change locks the zone, the domain and the
// account, in that order, and holds them while it works.
func TestEnableStaticZoneBesideDNSPass(t *testing.T) {
	f := newStaticZoneFixture(t)
	zone, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	done := make(chan error, 1)
	err = repo.NewDnsRecordRepo(f.db).WithZoneLock(t.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
		var pid int
		if err := records.Query().QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		go func() {
			_, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
			done <- err
		}()
		require.Eventually(t, func() bool {
			var blocked bool
			err := f.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
			return err == nil && blocked
		}, 10*time.Second, 10*time.Millisecond)
		if _, err := records.LockDomain(t.Context()); err != nil {
			return err
		}
		_, err := records.LockAccountDNSNode(t.Context(), f.accountID)
		return err
	})
	require.NoError(t, err)
	require.NoError(t, <-done)
}

// The site's names follow the account to its own addresses and back.
func TestStaticZoneFollowsDedicatedAddresses(t *testing.T) {
	f := newStaticZoneFixture(t, "www.")
	_, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
	// A name added later gets its records by hand; this one has none yet.
	require.NoError(t, f.names.AddName(t.Context(), f.site, "later."+f.site.Name))
	want := f.wantRecords()

	events := service.NewEventDispatcher()
	service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(f.db), repo.NewDnsRecordRepo(f.db), repo.NewDomainRepo(f.db),
		repo.NewNodeRepo(f.db), repo.NewAccountRepo(f.db), f.creator)
	accounts := service.NewAccountService(f.db, nil, events)
	ctx, _ := service.SynchronousAgentPushes(t.Context())

	_, _, _, err = accounts.ChangeAccountPlan(ctx, f.accountID, f.dedicate(t).ID)
	require.NoError(t, err)
	dedicated := []string{
		"@ 3600 A 192.0.2.99", "@ 3600 AAAA 2001:db8::99",
		"@ 3600 NS ns1." + f.site.Name + ".", "@ 3600 NS ns2." + f.site.Name + ".",
		"ns1 3600 A 192.0.2.10", "ns2 3600 A 192.0.2.20", "ns2 3600 AAAA 2001:db8::20",
		"www 3600 A 192.0.2.99", "www 3600 AAAA 2001:db8::99",
	}
	sort.Strings(dedicated)
	require.Equal(t, dedicated, f.records(t, f.site.ID))

	_, _, _, err = accounts.ChangeAccountPlan(ctx, f.accountID, f.plan(t, false).ID)
	require.NoError(t, err)
	require.Equal(t, want, f.records(t, f.site.ID))
}

func TestEnableStaticZoneTwice(t *testing.T) {
	t.Run("one after the other", func(t *testing.T) {
		f := newStaticZoneFixture(t, "www.")
		first, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
		require.NoError(t, err)
		require.Equal(t, service.StaticZoneChange{Created: true}, change)
		// Names added later get their records by hand.
		require.NoError(t, f.names.AddName(t.Context(), f.site, "later."+f.site.Name))

		again, change, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
		require.NoError(t, err)
		require.Zero(t, change)
		require.Equal(t, first, again)
		require.Equal(t, f.wantRecords(), f.records(t, f.site.ID))
	})
	t.Run("at once", func(t *testing.T) {
		f := newStaticZoneFixture(t, "www.")
		const callers = 8
		zones := make([]*models.DnsZone, callers)
		changes := make([]service.StaticZoneChange, callers)
		errs := make([]error, callers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range callers {
			wg.Go(func() {
				<-start
				zones[i], changes[i], errs[i] = f.creator.EnableStaticZone(t.Context(), f.site.ID)
			})
		}
		close(start)
		wg.Wait()
		creators := 0
		for i := range callers {
			require.NoError(t, errs[i])
			require.Equal(t, zones[0], zones[i])
			if changes[i].Created {
				creators++
			}
		}
		require.Equal(t, 1, creators)
		require.Equal(t, 1, zoneCount(t, f.db, f.site.ID))
		require.Equal(t, f.wantRecords(), f.records(t, f.site.ID))
	})
}

func TestEnableStaticZoneRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		want error
		// prepare returns the domain to turn on when it is not the site.
		prepare func(*testing.T, *staticZoneFixture) uuid.UUID
	}{
		"hosting account": {service.ErrNotStaticAccount, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			d := seedZoneCreatorDomain(t, f.db)
			f.exec(t, `UPDATE domains SET name = $2 WHERE id = $1`, d.ID, "host-"+uuid.NewString()[:8]+".example")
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
			f.exec(t, `UPDATE nodes SET dns_enabled = false WHERE id = $1`, f.web.ID)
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
			f.exec(t, `UPDATE nodes SET ip_address = '', ipv6_address = '' WHERE id = $1`, f.ns2.ID)
			return uuid.Nil
		}},
		"nameserver with an invalid address": {service.ErrNodeAddressMissing, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			f.exec(t, `UPDATE nodes SET ip_address = 'ns2.example.net' WHERE id = $1`, f.ns2.ID)
			return uuid.Nil
		}},
		"removed domain": {service.ErrDomainRemoved, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			f.exec(t, `UPDATE domains SET status = 'deleted' WHERE id = $1`, f.site.ID)
			return uuid.Nil
		}},
		"zone still being removed": {service.ErrZoneDeletionPending, func(t *testing.T, f *staticZoneFixture) uuid.UUID {
			f.exec(t, `INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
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
			zone, change, err := f.creator.EnableStaticZone(t.Context(), id)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, zone)
			require.Zero(t, change)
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

// A node resync replays the domain's creation. A static site's zone holds
// what turning DNS on wrote and what the customer did since, so the replay
// adds no default address to it; a hosting domain still gets its defaults.
func TestResyncAddsNoAddressToStaticZone(t *testing.T) {
	resync := func(t *testing.T, f *staticZoneFixture, accountID uuid.UUID) {
		t.Helper()
		events := service.NewEventDispatcher()
		hooks := service.RegisterDNSHooks(events, repo.NewDnsZoneRepo(f.db), repo.NewDnsRecordRepo(f.db),
			repo.NewDomainRepo(f.db), repo.NewNodeRepo(f.db), repo.NewAccountRepo(f.db), f.creator)
		hooks.WithCAA(service.NewCAAService(f.db, events))
		require.NoError(t, service.NewNodePushService(f.db, nil, events).PushAccountState(t.Context(), accountID))
	}
	for _, tc := range []struct {
		name       string
		deleteApex bool
	}{
		{name: "a site without www"},
		{name: "the customer deleted the apex address", deleteApex: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStaticZoneFixture(t)
			zone, _, err := f.creator.EnableStaticZone(t.Context(), f.site.ID)
			require.NoError(t, err)
			// Turning DNS on publishes the CAA records too.
			_, _, err = service.NewCAAService(f.db, service.NewEventDispatcher()).Reconcile(t.Context(), zone.ID)
			require.NoError(t, err)
			if tc.deleteApex {
				f.exec(t, `DELETE FROM dns_records WHERE zone_id = $1 AND name = '@' AND type = 'A'`, zone.ID)
			}
			zones := repo.NewDnsZoneRepo(f.db)
			before, err := zones.FindByDomainID(t.Context(), f.site.ID)
			require.NoError(t, err)
			records := f.records(t, f.site.ID)

			resync(t, f, f.accountID)

			require.Equal(t, records, f.records(t, f.site.ID))
			after, err := zones.FindByDomainID(t.Context(), f.site.ID)
			require.NoError(t, err)
			require.Equal(t, before.Serial, after.Serial)
		})
	}
	t.Run("a hosting domain", func(t *testing.T) {
		f := newStaticZoneFixture(t)
		f.exec(t, `UPDATE nodes SET node_type = 'hosting' WHERE id = $1`, f.ns2.ID)
		f.accountID = seedBandwidthAccountOnNode(t, f.db, f.ns2.ID, 1000, nil)
		domain := f.addSite(t, "hosted-"+uuid.NewString()[:8]+".example")

		resync(t, f, f.accountID)

		records := f.records(t, domain.ID)
		require.Contains(t, records, "@ 3600 A 192.0.2.20")
		require.Contains(t, records, "www 3600 A 192.0.2.20")
	})
}
