package control_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/control"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// homedTenant is one account placed on a node, with one domain and one
// mailbox, as the control-channel side effects see it.
type homedTenant struct {
	accountID uuid.UUID
	domain    string
	mailbox   string
}

// seedHomedTenant places an active account with a bandwidth-capped plan
// on nodeID and gives it a domain and a mailbox.
func seedHomedTenant(t *testing.T, db *sql.DB, nodeID uuid.UUID, planBandwidthMB int64) homedTenant {
	t.Helper()
	ctx := t.Context()
	suffix := uuid.NewString()[:8]
	ownerID, userID, accountID := uuid.New(), uuid.New(), uuid.New()

	_, err := db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'owner', 'active')`,
		ownerID, "own-o-"+suffix, "own-o-"+suffix+"@ownership.test")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "own-u-"+suffix, "own-u-"+suffix+"@ownership.test")
	require.NoError(t, err)

	var planID uuid.UUID
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO plans (name, bandwidth_mb) VALUES ($1, $2) RETURNING id`,
		"ownership-"+suffix, planBandwidthMB).Scan(&planID))

	domain := "own-" + suffix + ".test"
	_, err = db.ExecContext(ctx, `INSERT INTO accounts
		(id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, $4, $5, 'active', $6)`,
		accountID, userID, ownerID, planID, nodeID, domain)
	require.NoError(t, err)

	var domainID uuid.UUID
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO domains (account_id, name, type, document_root, status)
		VALUES ($1, $2, 'main', 'public_html', 'active') RETURNING id`,
		accountID, domain).Scan(&domainID))
	_, err = db.ExecContext(ctx, `INSERT INTO email_accounts (account_id, domain_id, local_part, password_hash, quota_mb, status)
		VALUES ($1, $2, 'info', 'x', 250, 'active')`, accountID, domainID)
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", planID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})
	return homedTenant{accountID: accountID, domain: domain, mailbox: "info@" + domain}
}

type tenantSnapshot struct {
	status         string
	diskUsedMB     int64
	bandwidthUsed  int64
	sslIssuer      string
	sslFingerprint string
	mailboxUsedMB  int
}

func snapshotTenant(t *testing.T, db *sql.DB, tenant homedTenant) tenantSnapshot {
	t.Helper()
	var s tenantSnapshot
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT status, disk_used_mb, bandwidth_used_mb FROM accounts WHERE id = $1`,
		tenant.accountID).Scan(&s.status, &s.diskUsedMB, &s.bandwidthUsed))
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT ssl_issuer, ssl_fingerprint FROM domains WHERE name = $1 AND status != 'deleted'`,
		tenant.domain).Scan(&s.sslIssuer, &s.sslFingerprint))
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT e.used_mb FROM email_accounts e WHERE e.account_id = $1 AND e.local_part = 'info'`,
		tenant.accountID).Scan(&s.mailboxUsedMB))
	return s
}

func newProductionShapedControlService(db *sql.DB) *control.Service {
	logger := quietLogger()
	return control.NewService(
		repo.NewNodeHealthRepo(db),
		repo.NewNodeEventRepo(db),
		nil, nil, logger,
	).WithUsageWriter(service.NewBandwidthEnforcingUsageWriter(db, service.NewEventDispatcher(), logger)).
		WithSSLStatusWriter(repo.NewDomainRepo(db)).
		WithMailboxUsageWriter(repo.NewEmailAccountRepo(db))
}

func sideEffectEvents(prefix string, tenant homedTenant, bandwidthMB, diskMB, mailboxMB, issuer string) []*panelv1.Event {
	return []*panelv1.Event{
		{
			EventId: prefix + "1", EventType: "tenant_usage", Severity: "info",
			Metadata: map[string]string{
				"tenant_id":         tenant.accountID.String(),
				"bandwidth_used_mb": bandwidthMB,
				"disk_used_mb":      diskMB,
			},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: prefix + "2", EventType: "cert_renewed", Severity: "info",
			Metadata: map[string]string{
				"domains":     "[" + tenant.domain + "]",
				"expires_at":  time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339),
				"issuer":      issuer,
				"fingerprint": "sha256:" + issuer,
			},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: prefix + "3", EventType: "mailbox_usage", Severity: "info",
			Metadata: map[string]string{
				"address": tenant.mailbox,
				"used_mb": mailboxMB,
			},
			OccurredAt: timestamppb.Now(),
		},
	}
}

// A compromised agent holds a valid leaf for its own node only. The
// per-event tenant, domain and mailbox identifiers are its claims, so
// none of them may reach a resource homed on another node: not the
// usage columns, not the bandwidth suspension, not the SSL status, not
// the mailbox quota figure.
func TestReportEvents_SideEffectsIgnoreResourcesHomedOnOtherNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	attacker, cleanupAttacker := createTestNode(t, db)
	defer cleanupAttacker()
	victimNode, cleanupVictim := createTestNode(t, db)
	defer cleanupVictim()
	victim := seedHomedTenant(t, db, victimNode, 1000)
	before := snapshotTenant(t, db, victim)

	svc := newProductionShapedControlService(db)
	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: attacker.String(),
		Events: sideEffectEvents("a", victim, "5000", "777", "999", "forged"),
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a1", "a2", "a3"}, resp.AcceptedEventIds,
		"foreign events are dropped, not left in the outbox to be retried forever")

	after := snapshotTenant(t, db, victim)
	assert.Equal(t, before, after, "another node's report must not change the victim tenant")
	assert.Equal(t, "active", after.status, "another node's bandwidth figure must not suspend the tenant")
}

// The node the tenant lives on keeps driving every side effect.
func TestReportEvents_SideEffectsApplyToResourcesHomedOnReportingNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	home, cleanupHome := createTestNode(t, db)
	defer cleanupHome()
	tenant := seedHomedTenant(t, db, home, 1000)

	svc := newProductionShapedControlService(db)
	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: home.String(),
		Events: sideEffectEvents("h", tenant, "1001", "321", "12", "Home CA"),
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"h1", "h2", "h3"}, resp.AcceptedEventIds)

	got := snapshotTenant(t, db, tenant)
	assert.Equal(t, int64(1001), got.bandwidthUsed)
	assert.Equal(t, int64(321), got.diskUsedMB)
	assert.Equal(t, "suspended", got.status, "the home node's bandwidth figure still enforces the cap")
	assert.Equal(t, "Home CA", got.sslIssuer)
	assert.Equal(t, "sha256:Home CA", got.sslFingerprint)
	assert.Equal(t, 12, got.mailboxUsedMB)
}

func TestReportEventsExactTraffic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	node, cleanup := createTestNode(t, db)
	defer cleanup()
	tenant := seedHomedTenant(t, db, node, 1)
	svc := newProductionShapedControlService(db)
	month := time.Now().UTC().Format("2006-01")
	event := sideEffectEvents("exact", tenant, "1", "0", "0", "")[0]
	event.Metadata["bandwidth_month"] = month
	event.Metadata["bandwidth_used_bytes"] = "1048577"
	event.Metadata["bandwidth_previous_bytes"] = "0"
	event.Metadata["bandwidth_sites"] = `{"one.example":1048577}`
	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: node.String(), Events: []*panelv1.Event{event}})
	require.NoError(t, err)
	require.Contains(t, resp.AcceptedEventIds, event.EventId)
	require.Equal(t, "suspended", snapshotTenant(t, db, tenant).status)
	var n int64
	require.NoError(t, db.QueryRow("SELECT used_bytes FROM account_traffic WHERE account_id=$1 AND month=$2", tenant.accountID, month).Scan(&n))
	require.Equal(t, int64(1048577), n)
}
