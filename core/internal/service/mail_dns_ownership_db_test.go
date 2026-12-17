package service_test

import (
	"context"
	"database/sql"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

const (
	mailDNSTestIPv4 = "203.0.113.10"
	mailDNSTestIPv6 = "2001:db8::10"
)

// mailDNSStub answers GetMailDNS the way a mail-enabled agent does once
// the domain's DKIM key exists.
type mailDNSStub struct {
	agentv1.UnimplementedMailServiceServer
}

func (mailDNSStub) GetMailDNS(context.Context, *agentv1.GetMailDNSRequest) (*agentv1.GetMailDNSResponse, error) {
	return &agentv1.GetMailDNSResponse{
		MailIpv4: mailDNSTestIPv4,
		MailIpv6: mailDNSTestIPv6,
		DkimRecord: &agentv1.DKIMRecord{
			Present:  true,
			Selector: "phpanel",
			Value:    "v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA",
		},
	}, nil
}

type mailDNSFixture struct {
	db        *sql.DB
	nodeID    uuid.UUID
	accountID uuid.UUID
	domain    *models.Domain
	zone      *models.DnsZone
	domains   *repo.DomainRepo
	accounts  *repo.AccountRepo
	zones     *repo.DnsZoneRepo
	records   *repo.DnsRecordRepo
	nodes     *repo.NodeRepo
	pusher    *service.ApplyChangePusher
}

func newMailDNSFixture(t *testing.T, routing string) *mailDNSFixture {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterMailServiceServer(srv, mailDNSStub{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	})

	nodes := repo.NewNodeRepo(db)
	node := &models.Node{
		Name:        "mail-dns-" + uuid.NewString()[:8],
		Hostname:    "node-" + uuid.NewString()[:8] + ".example.net",
		IPAddress:   mailDNSTestIPv4,
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "bufnet://agent",
		AgentToken:  "test",
	}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", node.ID) })

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	_, err := db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, node.ID, accountID)
	require.NoError(t, err)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "tenant-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MailRouting:  routing,
		MTASTSMode:   models.MTASTSModeNone,
		// Mail DNS is published only for a verified domain.
		OwnershipVerifiedVia: models.OwnershipViaOwner,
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

	return &mailDNSFixture{
		db: db, nodeID: node.ID, accountID: accountID, domain: domain, zone: zone,
		domains: domains, accounts: repo.NewAccountRepo(db), zones: zones,
		records: repo.NewDnsRecordRepo(db), nodes: nodes, pusher: pusher,
	}
}

func (f *mailDNSFixture) seed(t *testing.T, recs ...models.DnsRecord) []models.DnsRecord {
	t.Helper()
	out := make([]models.DnsRecord, 0, len(recs))
	for _, rec := range recs {
		rec.ZoneID = f.zone.ID
		require.NoError(t, f.records.Create(t.Context(), &rec))
		out = append(out, rec)
	}
	return out
}

func (f *mailDNSFixture) mailDNS(events *service.EventDispatcher) *service.MailDNSAutoConfig {
	return service.NewMailDNSAutoConfig(f.pusher, f.domains, f.accounts, f.zones, f.records, f.nodes,
		events, quietLogger(), "https://panel.example.net")
}

func (f *mailDNSFixture) list(t *testing.T) []models.DnsRecord {
	t.Helper()
	got, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	return got
}

// requireRowsUnchanged asserts every seeded row still exists with the
// same id and identical content, TTL, priority and ownership.
func requireRowsUnchanged(t *testing.T, got, seeded []models.DnsRecord) {
	t.Helper()
	byID := make(map[uuid.UUID]models.DnsRecord, len(got))
	for _, rec := range got {
		byID[rec.ID] = rec
	}
	for _, want := range seeded {
		have, ok := byID[want.ID]
		require.Truef(t, ok, "tenant row %s %s %q was removed", want.Type, want.Name, want.Content)
		require.Equal(t, want.Type, have.Type)
		require.Equal(t, want.Name, have.Name)
		require.Equalf(t, want.Content, have.Content, "tenant row %s %s was rewritten", want.Type, want.Name)
		require.Equal(t, want.TTL, have.TTL)
		require.Equal(t, want.Priority, have.Priority)
		require.False(t, have.Managed, "tenant row %s %s was taken over", want.Type, want.Name)
	}
}

// countOwner returns how many rows exist at (type, name).
func countOwner(recs []models.DnsRecord, typ, name string) int {
	n := 0
	for _, rec := range recs {
		if rec.Type == typ && rec.Name == name {
			n++
		}
	}
	return n
}

func findOwner(recs []models.DnsRecord, typ, name string) *models.DnsRecord {
	for i := range recs {
		if recs[i].Type == typ && recs[i].Name == name {
			return &recs[i]
		}
	}
	return nil
}

func remoteTenantMailRecords() []models.DnsRecord {
	return []models.DnsRecord{
		{Type: "MX", Name: "@", TTL: 3600, Priority: 0, Content: "tenant-example-com.mail.protection.example.net."},
		{Type: "TXT", Name: "@", TTL: 3600, Content: `"v=spf1 include:spf.protection.example.net -all"`},
		{Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=reject; rua=mailto:dmarc@example.net"`},
		{Type: "A", Name: "mail", TTL: 3600, Content: "198.51.100.20"},
		{Type: "TXT", Name: "_mta-sts", TTL: 3600, Content: `"v=STSv1; id=tenant2026"`},
		{Type: "CNAME", Name: "mta-sts", TTL: 3600, Content: "mta-sts.provider.example.net."},
	}
}

func requireNoPanelMailStack(t *testing.T, got []models.DnsRecord) {
	t.Helper()
	require.Equal(t, 1, countOwner(got, "MX", "@"), "a second MX was added next to the tenant's")
	require.Equal(t, 1, countOwner(got, "TXT", "_dmarc"), "a second DMARC record was added")
	require.Equal(t, 1, countOwner(got, "A", "mail"), "a second mail A record was added")
	require.Zero(t, countOwner(got, "AAAA", "mail"), "mail AAAA published for remote-routed mail")
	for _, rec := range got {
		if rec.Type == "TXT" && rec.Name == "@" {
			require.Equal(t, `"v=spf1 include:spf.protection.example.net -all"`, rec.Content, "a second SPF record was added")
		}
	}
}

// Mailbox creation runs EnsureForDomain. On a domain whose mail is routed
// to another provider, the tenant's MX, SPF, DMARC p=reject, mail host and
// MTA-STS policy must come out of it untouched.
func TestMailDNSEnsureKeepsTenantRecordsOnRemoteDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingRemote)
	seeded := f.seed(t, remoteTenantMailRecords()...)

	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))

	got := f.list(t)
	requireRowsUnchanged(t, got, seeded)
	requireNoPanelMailStack(t, got)
	dkim := findOwner(got, "TXT", "phpanel._domainkey")
	require.NotNil(t, dkim, "the panel's own DKIM key should still be published")
	require.True(t, dkim.Managed)
}

// Admin "Push Config" (and a tenant migration) replays EventDomainCreated
// for every domain on the node. The replay must not reset tenant mail DNS.
func TestMailDNSPushConfigReplayKeepsTenantRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingRemote)
	seeded := f.seed(t, remoteTenantMailRecords()...)

	events := service.NewEventDispatcher()
	hooks := service.RegisterDNSHooks(events, f.zones, f.records, f.domains, f.nodes, f.accounts, service.NewZoneCreator(f.db))
	hooks.WithMailDNS(f.mailDNS(events))
	changed := make(chan service.Event, 8)
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		if e.Domain != nil {
			changed <- e
		}
	})

	require.NoError(t, service.NewNodePushService(f.db, nil, events).PushNodeState(t.Context(), f.nodeID))

	// The replay waits for mail DNS to publish the missing DKIM key and
	// report the zone change before returning.
	select {
	case event := <-changed:
		require.Equal(t, f.domain.ID, event.Domain.ID)
		require.Equal(t, f.accountID, event.AccountID)
		require.False(t, event.Replay, "publishing a missing DKIM key is a new change, eligible for webhooks")
	case <-time.After(10 * time.Second):
		t.Fatal("push config replay did not finish the mail DNS pass")
	}

	got := f.list(t)
	requireRowsUnchanged(t, got, seeded)
	requireNoPanelMailStack(t, got)
	require.NotNil(t, findOwner(got, "TXT", "phpanel._domainkey"))
}

// Locally routed mail still gets the full mail stack, but only where the
// tenant has not published their own record.
func TestMailDNSEnsureLocalRoutingCreatesMissingRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	seeded := f.seed(t, models.DnsRecord{
		Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=reject; rua=mailto:dmarc@example.net"`,
	})

	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))

	got := f.list(t)
	requireRowsUnchanged(t, got, seeded)
	require.Equal(t, 1, countOwner(got, "TXT", "_dmarc"))

	mx := findOwner(got, "MX", "@")
	require.NotNil(t, mx, "missing MX was not created")
	require.Equal(t, "mail."+f.domain.Name+".", mx.Content)
	require.Equal(t, 10, mx.Priority)
	require.True(t, mx.Managed)

	spf := findOwner(got, "TXT", "@")
	require.NotNil(t, spf, "missing SPF was not created")
	require.Equal(t, `"v=spf1 a mx ip4:`+mailDNSTestIPv4+` ip6:`+mailDNSTestIPv6+` ~all"`, spf.Content)
	require.True(t, spf.Managed)

	mailA := findOwner(got, "A", "mail")
	require.NotNil(t, mailA)
	require.Equal(t, mailDNSTestIPv4, mailA.Content)
	require.True(t, mailA.Managed)
	require.NotNil(t, findOwner(got, "AAAA", "mail"))
	require.NotNil(t, findOwner(got, "TXT", "phpanel._domainkey"))
}

// Rows the panel created keep following the node (a new mail IP reaches
// SPF and mail.<domain>); tenant rows next to them stay as they are.
func TestMailDNSEnsureUpdatesOnlyManagedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	managed := f.seed(t,
		models.DnsRecord{Type: "TXT", Name: "@", TTL: 3600, Content: `"v=spf1 a mx ip4:192.0.2.1 ~all"`, Managed: true},
		models.DnsRecord{Type: "A", Name: "mail", TTL: 3600, Content: "192.0.2.1", Managed: true},
		models.DnsRecord{Type: "MX", Name: "@", TTL: 3600, Priority: 10, Content: "mail." + f.domain.Name + ".", Managed: true},
	)
	tenant := f.seed(t,
		models.DnsRecord{Type: "MX", Name: "@", TTL: 3600, Priority: 20, Content: "backup-mx.example.net."},
	)

	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))

	got := f.list(t)
	requireRowsUnchanged(t, got, tenant)
	byID := map[uuid.UUID]models.DnsRecord{}
	for _, rec := range got {
		byID[rec.ID] = rec
	}
	require.Equal(t, `"v=spf1 a mx ip4:`+mailDNSTestIPv4+` ip6:`+mailDNSTestIPv6+` ~all"`, byID[managed[0].ID].Content)
	require.Equal(t, mailDNSTestIPv4, byID[managed[1].ID].Content)
	require.Equal(t, managed[2].Content, byID[managed[2].ID].Content)
	require.Equal(t, 2, countOwner(got, "MX", "@"))
	require.Equal(t, 1, countOwner(got, "TXT", "@"))
}

func TestMailDNSEnsurePreservesConcurrentTenantEdit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, owner := range []string{"_dmarc", "_mta-sts"} {
		t.Run(owner, func(t *testing.T) {
			f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
			content := `"v=DMARC1; p=none"`
			tenantContent := `"v=DMARC1; p=reject"`
			if owner == "_mta-sts" {
				content = `"v=STSv1; id=old"`
				tenantContent = `"v=STSv1; id=tenant"`
			}
			seeded := f.seed(t, models.DnsRecord{Type: "TXT", Name: owner, Content: content, TTL: 7200, Managed: true})
			tx, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var lockedID uuid.UUID
			require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT id FROM dns_zones WHERE id=$1 FOR UPDATE`, f.zone.ID).Scan(&lockedID))
			var pid int
			require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.mailDNS(nil).EnsureForDomain(ctx, f.accountID, f.domain.ID, f.nodeID) }()
			// Wait for the reconcile to reach the database, without depending
			// on how quickly the agent RPC or the scheduler completes.
			require.Eventually(t, func() bool {
				var blocked bool
				err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond)

			_, err = tx.ExecContext(ctx, `UPDATE dns_records SET content=$2, managed=false WHERE id=$1`, seeded[0].ID, tenantContent)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			require.NoError(t, <-done)
			seeded[0].Content = tenantContent
			seeded[0].Managed = false
			got := f.list(t)
			requireRowsUnchanged(t, got, seeded)
			require.Equal(t, 1, countOwner(got, "TXT", owner), "the edit must not get a competing panel record")
		})
	}
}

func TestMailDNSEnsureRollsBackFailedPass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	_, err := f.db.Exec(`ALTER TABLE dns_records ADD CONSTRAINT mail_dns_test_failure CHECK (zone_id <> '` + f.zone.ID.String() + `' OR type <> 'MX')`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.db.Exec(`ALTER TABLE dns_records DROP CONSTRAINT mail_dns_test_failure`)
		require.NoError(t, err)
	})
	events := service.NewEventDispatcher()
	emitted := false
	events.On(service.EventDomainDnsChanged, func(context.Context, service.Event) { emitted = true })
	err = f.mailDNS(events).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID)
	require.Error(t, err, "a failed write must reach the caller")
	require.Empty(t, f.list(t), "earlier writes in the failed pass must roll back")
	require.False(t, emitted, "a failed pass must not publish a partial zone")
}

func TestDNSRecordMutationsWaitForZoneReconcile(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	seeded := f.seed(t, models.DnsRecord{Type: "TXT", Name: "@", Content: `"verification"`, TTL: 300})
	for _, operation := range []string{"create", "update", "delete", "delete zone records"} {
		t.Run(operation, func(t *testing.T) {
			err := f.records.WithZoneLock(t.Context(), f.zone.ID, func(locked *repo.DnsRecordRepo) error {
				ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
				defer cancel()
				record := seeded[0]
				record.Content = `"tenant edit"`
				var err error
				switch operation {
				case "create":
					err = f.records.Create(ctx, &record)
				case "update":
					err = f.records.Update(ctx, &record)
				case "delete":
					err = f.records.Delete(ctx, record.ID)
				case "delete zone records":
					err = f.records.DeleteByZone(ctx, f.zone.ID)
				}
				require.Error(t, err, "writer must wait for the reconcile's zone lock")
				require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
				got, err := locked.ListByZone(t.Context(), f.zone.ID)
				require.NoError(t, err)
				require.Equal(t, seeded, got, "timed-out writes must not modify the zone")
				return nil
			})
			require.NoError(t, err)
		})
	}
}

func TestMailDNSEnsureUsesCurrentPolicyAfterWaiting(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, routing := range []string{models.DomainMailRoutingRemote, models.DomainMailRoutingLocal} {
		t.Run(routing, func(t *testing.T) {
			f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
			require.NoError(t, f.domains.SetMTASTSMode(t.Context(), f.domain.ID, models.MTASTSModeEnforce))
			tx, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var id uuid.UUID
			require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT id FROM dns_zones WHERE id=$1 FOR UPDATE`, f.zone.ID).Scan(&id))
			var pid int
			require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.mailDNS(nil).EnsureForDomain(ctx, f.accountID, f.domain.ID, f.nodeID) }()
			require.Eventually(t, func() bool {
				var blocked bool
				err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond)
			_, err = tx.ExecContext(ctx, `UPDATE domains SET mail_routing=$2, mta_sts_mode='none' WHERE id=$1`, f.domain.ID, routing)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			require.NoError(t, <-done)
			got := f.list(t)
			if routing == models.DomainMailRoutingRemote {
				require.Len(t, got, 1, "a delayed local pass must not add mail defaults after switching to remote routing")
				require.Equal(t, "phpanel._domainkey", got[0].Name)
			} else {
				require.NotNil(t, findOwner(got, "MX", "@"))
				for _, record := range got {
					require.NotContains(t, []string{"mta-sts", "_mta-sts"}, record.Name, "a delayed pass must not republish a disabled policy")
				}
			}
		})
	}
}

// Mail DNS waits for the domain's ownership to be verified: the node does
// not take its mail before then, and its DKIM key does not exist yet.
func TestMailDNSEnsureWaitsForOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newMailDNSFixture(t, models.DomainMailRoutingLocal)
	_, err := f.db.Exec(`UPDATE domains SET ownership_verified_at = NULL, ownership_verified_via = NULL WHERE id = $1`, f.domain.ID)
	require.NoError(t, err)

	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))
	require.Empty(t, f.list(t))

	marked, err := f.domains.MarkOwnershipVerified(t.Context(), f.domain.ID, models.OwnershipViaTXT)
	require.NoError(t, err)
	require.True(t, marked)
	require.NoError(t, f.mailDNS(nil).EnsureForDomain(t.Context(), f.accountID, f.domain.ID, f.nodeID))
	require.NotNil(t, findOwner(f.list(t), "MX", "@"))
}
