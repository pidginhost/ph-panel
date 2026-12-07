package service_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const (
	apexTestOldNodeIP = "203.0.113.10"
	apexTestNewNodeIP = "203.0.113.20"
	apexTestCDNIP     = "198.51.100.7"
)

type apexFixture struct {
	db        *sql.DB
	oldNodeID uuid.UUID
	newNodeID uuid.UUID
	accountID uuid.UUID
	domain    *models.Domain
	zone      *models.DnsZone
	domains   *repo.DomainRepo
	accounts  *repo.AccountRepo
	zones     *repo.DnsZoneRepo
	records   *repo.DnsRecordRepo
	nodes     *repo.NodeRepo
	events    *service.EventDispatcher
}

// newApexFixture places an account with one domain on the "old" node and
// registers the production DNS hooks on a fresh dispatcher.
func newApexFixture(t *testing.T) *apexFixture {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	nodes := repo.NewNodeRepo(db)
	seed := func(ip string) uuid.UUID {
		n := &models.Node{
			Name:        "apex-" + uuid.NewString()[:8],
			Hostname:    "node-" + uuid.NewString()[:8] + ".example.net",
			IPAddress:   ip,
			Mode:        models.NodeModeAllInOne,
			Status:      models.NodeStatusActive,
			MaxAccounts: 100,
			AgentURL:    "bufnet://agent",
			AgentToken:  "test",
		}
		require.NoError(t, nodes.Create(t.Context(), n))
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID) })
		return n.ID
	}
	oldNodeID := seed(apexTestOldNodeIP)
	newNodeID := seed(apexTestNewNodeIP)

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	_, err := db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, oldNodeID, accountID)
	require.NoError(t, err)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "apex-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, domains.Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })

	zones := repo.NewDnsZoneRepo(db)
	zone := &models.DnsZone{
		DomainID:   domain.ID,
		Status:     models.DnsZoneStatusActive,
		AdminEmail: "admin." + domain.Name + ".",
		Serial:     1,
		Refresh:    3600,
		Retry:      900,
		Expire:     604800,
		MinimumTTL: 300,
	}
	require.NoError(t, zones.Create(t.Context(), zone))

	accounts := repo.NewAccountRepo(db)
	records := repo.NewDnsRecordRepo(db)
	events := service.NewEventDispatcher()
	service.RegisterDNSHooks(events, zones, records, domains, nodes, accounts, service.NewZoneCreator(db))
	return &apexFixture{
		db: db, oldNodeID: oldNodeID, newNodeID: newNodeID, accountID: accountID,
		domain: domain, zone: zone, domains: domains, accounts: accounts,
		zones: zones, records: records, nodes: nodes, events: events,
	}
}

func (f *apexFixture) seed(t *testing.T, recs ...models.DnsRecord) []models.DnsRecord {
	t.Helper()
	out := make([]models.DnsRecord, 0, len(recs))
	for _, rec := range recs {
		rec.ZoneID = f.zone.ID
		require.NoError(t, f.records.Create(t.Context(), &rec))
		out = append(out, rec)
	}
	return out
}

func (f *apexFixture) owner(t *testing.T, name string) []models.DnsRecord {
	t.Helper()
	all, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	var out []models.DnsRecord
	for _, rec := range all {
		if rec.Name == name {
			out = append(out, rec)
		}
	}
	return out
}

func (f *apexFixture) account(t *testing.T) *models.Account {
	t.Helper()
	acct, err := f.accounts.FindByID(t.Context(), f.accountID)
	require.NoError(t, err)
	require.NotNil(t, acct)
	return acct
}

// A tenant who points @ at a CDN and www at the CDN by CNAME, then
// changes the PHP version (or php.ini, or the spam policy), keeps both.
// Before, the account-updated hook repointed @ at the node, exposing the
// origin, and put an A record next to the www CNAME.
func TestDNSHooksAccountUpdateLeavesTenantApexRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestCDNIP},
		models.DnsRecord{Type: "CNAME", Name: "www", TTL: 300, Content: "cdn.example.net."},
	)

	acct := f.account(t)
	acct.RuntimeVersion = "8.3"
	f.events.Emit(t.Context(), service.Event{
		Type: service.EventAccountUpdated, AccountID: acct.ID, Account: acct,
	})

	apex := f.owner(t, "@")
	require.Len(t, apex, 1)
	require.Equal(t, apexTestCDNIP, apex[0].Content)
	www := f.owner(t, "www")
	require.Len(t, www, 1, "an A record was added next to the www CNAME")
	require.Equal(t, "CNAME", www[0].Type)
}

// Push Config replays account, domain and subdomain creation for every
// account on the node. The replay must not add the node's address next
// to the tenant's own @ A, www CNAME or subdomain CNAME.
func TestPushConfigReplayKeepsTenantAddressRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	sub := &models.Subdomain{
		DomainID:     f.domain.ID,
		AccountID:    f.accountID,
		Prefix:       "blog",
		DocumentRoot: "public_html/blog",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	t.Cleanup(func() { _, _ = f.db.Exec("DELETE FROM subdomains WHERE id = $1", sub.ID) })
	f.seed(t,
		models.DnsRecord{Type: "A", Name: "@", TTL: 300, Content: apexTestCDNIP},
		models.DnsRecord{Type: "CNAME", Name: "www", TTL: 300, Content: "cdn.example.net."},
		models.DnsRecord{Type: "CNAME", Name: "blog", TTL: 300, Content: "blog.provider.example.net."},
	)

	require.NoError(t, service.NewNodePushService(f.db, nil, f.events).PushNodeState(t.Context(), f.oldNodeID))

	apex := f.owner(t, "@")
	var apexA []string
	for _, rec := range apex {
		if rec.Type == "A" {
			apexA = append(apexA, rec.Content)
		}
	}
	require.Equal(t, []string{apexTestCDNIP}, apexA, "the replay added the node address next to the tenant's @ A")
	for _, name := range []string{"www", "blog"} {
		recs := f.owner(t, name)
		require.Lenf(t, recs, 1, "the replay added a record next to the %s CNAME", name)
		require.Equal(t, "CNAME", recs[0].Type)
	}
}

// A domain with no address records of its own still gets the default
// @ and www A records on creation and on replay.
func TestPushConfigReplayCreatesMissingApexRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)

	require.NoError(t, service.NewNodePushService(f.db, nil, f.events).PushNodeState(t.Context(), f.oldNodeID))

	for _, name := range []string{"@", "www"} {
		recs := f.owner(t, name)
		require.Lenf(t, recs, 1, "owner %s", name)
		require.Equal(t, "A", recs[0].Type)
		require.Equal(t, apexTestOldNodeIP, recs[0].Content)
	}
}

func TestPushConfigReplayPublishesNewSubdomainDNSChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexFixture(t)
	sub := &models.Subdomain{
		DomainID:     f.domain.ID,
		AccountID:    f.accountID,
		Prefix:       "blog",
		DocumentRoot: "public_html/blog",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	var changed []service.Event
	f.events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		changed = append(changed, e)
	})

	svc := service.NewNodePushService(f.db, nil, f.events)
	require.NoError(t, svc.PushNodeState(t.Context(), f.oldNodeID))
	records := f.owner(t, "blog")
	require.Len(t, records, 1)
	require.Equal(t, "A", records[0].Type)
	require.Equal(t, apexTestOldNodeIP, records[0].Content)
	require.Len(t, changed, 1)
	require.NotNil(t, changed[0].Domain)
	require.Equal(t, f.domain.ID, changed[0].Domain.ID)
	require.Equal(t, f.accountID, changed[0].AccountID)
	require.False(t, changed[0].Replay, "creating a missing DNS record is a new change, eligible for webhooks")

	require.NoError(t, svc.PushNodeState(t.Context(), f.oldNodeID))
	require.Len(t, changed, 1, "replaying an existing record must not emit another DNS change")
}
