package service_test

import (
	"context"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const (
	dnsDedicatedV4 = "192.0.2.231"
	dnsDedicatedV6 = "2001:db8:2::231"
)

// newDedicatedDNSFixture is the apex fixture with a dedicated-IP plan and
// a pool on the account's node.
func newDedicatedDNSFixture(t *testing.T) (*apexFixture, uuid.UUID, uuid.UUID) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	ips := repo.NewNodeIPRepo(f.db)
	for _, addr := range []string{dnsDedicatedV4, dnsDedicatedV6} {
		_, err := ips.Add(t.Context(), f.oldNodeID, addr, "")
		require.NoError(t, err)
	}
	var shared uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT plan_id FROM accounts WHERE id=$1`, f.accountID).Scan(&shared))
	plan := &models.Plan{Name: "Dedicated " + uuid.NewString()[:8], DedicatedIP: true}
	require.NoError(t, repo.NewPlanRepo(f.db).Create(t.Context(), plan))
	t.Cleanup(func() {
		_, _ = f.db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID)
		_, _ = f.db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
	})
	return f, shared, plan.ID
}

func (f *apexFixture) addresses(t *testing.T, name string) []string {
	t.Helper()
	var out []string
	for _, rec := range f.owner(t, name) {
		out = append(out, rec.Type+" "+rec.Content)
	}
	sort.Strings(out)
	return out
}

func TestDNSFollowsDedicatedAddresses(t *testing.T) {
	f, shared, dedicated := newDedicatedDNSFixture(t)
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "www", TTL: 300, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "mail", TTL: 300, Content: apexTestOldNodeIP},
		models.DnsRecord{Type: "A", Name: "cdn", TTL: 300, Content: apexTestCDNIP},
	)
	svc := service.NewAccountService(f.db, nil, f.events)

	_, _, _, err := svc.ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	for _, name := range []string{"@", "www"} {
		require.Equal(t, []string{"A " + dnsDedicatedV4, "AAAA " + dnsDedicatedV6}, f.addresses(t, name), name)
	}
	require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, "mail"), "mail stays on the node address")
	require.Equal(t, []string{"A " + apexTestCDNIP}, f.addresses(t, "cdn"))

	_, _, _, err = svc.ChangeAccountPlan(t.Context(), f.accountID, shared)
	require.NoError(t, err)
	for _, name := range []string{"@", "www"} {
		require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, name), name)
	}
	require.Equal(t, []string{"A " + apexTestCDNIP}, f.addresses(t, "cdn"))
}

func TestDNSDefaultAAAALeavesTenantAddresses(t *testing.T) {
	f, _, dedicated := newDedicatedDNSFixture(t)
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestCDNIP},
		models.DnsRecord{Type: "CNAME", Name: "www", TTL: 300, Content: "cdn.example.net."},
	)
	_, _, _, err := service.NewAccountService(f.db, nil, f.events).ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	require.Equal(t, []string{"A " + apexTestCDNIP}, f.addresses(t, "@"), "no AAAA next to an apex the tenant pointed elsewhere")
	require.Equal(t, []string{"CNAME cdn.example.net."}, f.addresses(t, "www"))
}

func TestDNSSeedsNewDomainOnDedicatedAddresses(t *testing.T) {
	f, _, dedicated := newDedicatedDNSFixture(t)
	_, _, _, err := service.NewAccountService(f.db, nil, f.events).ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	domain := &models.Domain{
		AccountID: f.accountID, Name: "dip-" + uuid.NewString()[:8] + ".example.com",
		Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive,
	}
	require.NoError(t, f.domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = f.db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })
	zone := &models.DnsZone{DomainID: domain.ID, Status: models.DnsZoneStatusActive, AdminEmail: "admin." + domain.Name + ".",
		Serial: 1, Refresh: 3600, Retry: 900, Expire: 604800, MinimumTTL: 300}
	require.NoError(t, f.zones.Create(t.Context(), zone))
	f.events.Emit(t.Context(), service.Event{Type: service.EventDomainCreated, AccountID: f.accountID, Domain: domain})

	recs, err := f.records.ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	var got []string
	for _, rec := range recs {
		if rec.Type == "A" || rec.Type == "AAAA" {
			got = append(got, rec.Name+" "+rec.Type+" "+rec.Content)
		}
	}
	sort.Strings(got)
	require.Equal(t, []string{
		"@ A " + dnsDedicatedV4, "@ AAAA " + dnsDedicatedV6,
		"www A " + dnsDedicatedV4, "www AAAA " + dnsDedicatedV6,
	}, got)
}

func TestDNSUsesReleasedAddressesAfterReallocation(t *testing.T) {
	f, shared, dedicated := newDedicatedDNSFixture(t)
	svc := service.NewAccountService(f.db, nil, f.events)
	_, _, _, err := svc.ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	other := seedBandwidthAccountOnNode(t, f.db, f.oldNodeID, 0, nil)
	f.events.On(service.EventAccountUpdated, func(ctx context.Context, _ service.Event) {
		_, err := f.db.ExecContext(ctx, "UPDATE node_ip_addresses SET account_id=$1 WHERE node_id=$2 AND account_id IS NULL", other, f.oldNodeID)
		require.NoError(t, err)
	})
	_, _, _, err = svc.ChangeAccountPlan(t.Context(), f.accountID, shared)
	require.NoError(t, err)
	require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, "@"))
}

func TestDNSLeavesUnrelatedFreePoolAddress(t *testing.T) {
	f, _, dedicated := newDedicatedDNSFixture(t)
	_, err := repo.NewNodeIPRepo(f.db).Add(t.Context(), f.oldNodeID, "192.0.2.232", "")
	require.NoError(t, err)
	f.seed(t, models.DnsRecord{Type: "A", Name: "external", TTL: 300, Content: "192.0.2.232"})
	_, _, _, err = service.NewAccountService(f.db, nil, f.events).ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	require.Equal(t, []string{"A 192.0.2.232"}, f.addresses(t, "external"))
}

func TestDedicatedSubdomainLifecycle(t *testing.T) {
	f, _, dedicated := newDedicatedDNSFixture(t)
	sub := &models.Subdomain{DomainID: f.domain.ID, AccountID: f.accountID, Prefix: "blog", DocumentRoot: "public_html/blog", Status: models.DomainStatusActive}
	subs := repo.NewSubdomainRepo(f.db)
	require.NoError(t, subs.Create(t.Context(), sub))
	f.events.Emit(t.Context(), service.Event{Type: service.EventSubdomainCreated, AccountID: f.accountID, Subdomain: sub})
	require.Equal(t, []string{"A " + apexTestOldNodeIP}, f.addresses(t, "blog"))
	_, _, _, err := service.NewAccountService(f.db, nil, f.events).ChangeAccountPlan(t.Context(), f.accountID, dedicated)
	require.NoError(t, err)
	require.Equal(t, []string{"A " + dnsDedicatedV4, "AAAA " + dnsDedicatedV6}, f.addresses(t, "blog"))
	require.NoError(t, subs.Delete(t.Context(), sub.ID))
	f.events.Emit(t.Context(), service.Event{Type: service.EventSubdomainDeleted, AccountID: f.accountID, Subdomain: sub})
	require.Empty(t, f.addresses(t, "blog"))
}

func TestDedicatedSPFFollowsMailTransport(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	ips := repo.NewNodeIPRepo(f.db)
	for _, ip := range []string{"192.0.2.237", "2001:db8:2::237"} {
		_, err := ips.Add(t.Context(), f.nodeID, ip, "mx.example.com")
		require.NoError(t, err)
	}
	for _, family := range []int{4, 6} {
		got, err := ips.Allocate(t.Context(), f.nodeID, f.accountID, family)
		require.NoError(t, err)
		require.NotNil(t, got)
	}
	mail := f.mailDNS(nil)
	spf := func() string {
		require.NoError(t, mail.EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))
		record := findOwner(f.list(t), "TXT", "@")
		require.NotNil(t, record)
		return record.Content
	}
	require.Contains(t, spf(), "ip4:192.0.2.237 ip6:2001:db8:2::237")
	_, err := f.db.Exec("UPDATE node_ip_addresses SET hostname='' WHERE account_id=$1 AND family(address)=6", f.accountID)
	require.NoError(t, err)
	require.Equal(t, `"v=spf1 a mx ip4:`+mailDNSTestIPv4+` ip6:`+mailDNSTestIPv6+` ~all"`, spf())
}
