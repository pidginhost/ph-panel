package repo_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

func dnsIdentityDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func createDNSIdentityNode(t *testing.T, db *sql.DB, ipv4, ipv6 string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "dnsid-" + uuid.NewString(), Hostname: "dnsid.example.test",
		IPAddress: ipv4, IPv6Address: ipv6,
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 10,
		AgentURL: "https://192.0.2.1:9443", AgentToken: "test", DNSEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
	return n.ID
}

func createDNSIdentityAdmin(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	suffix := uuid.NewString()[:8]
	u := &models.User{
		Email: "dnsid-" + suffix + "@test.local", Username: "dnsid-" + suffix, PasswordHash: "x",
		Role: models.RoleOwner, DisplayName: "DNS identity", Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), u))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE user_id = $1`, u.ID)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, u.ID)
	})
	return u.ID
}

func testPin(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func readyIdentity(pin []byte) *panelv1.DNSClusterIdentity {
	return &panelv1.DNSClusterIdentity{
		TlsPin:            pin,
		KnotVersion:       "3.4.6",
		KnotTls:           true,
		CsmTcpInAllow:     true,
		CsmFirewallActive: true,
		CsmIpv6Filtering:  true,
		State:             panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_STANDALONE,
	}
}

type triggerCounter struct{ n atomic.Int32 }

func (c *triggerCounter) fire(context.Context, repo.DBTX, uuid.UUID) error {
	c.n.Add(1)
	return nil
}

func TestDNSIdentityFirstPinIsApprovedAutomatically(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.20", "")
	var trig triggerCounter
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(trig.fire)

	changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, int32(1), trig.n.Load())

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, testPin(1), got.ApprovedPin)
	assert.Equal(t, testPin(1), got.ReportedPin)
	assert.Nil(t, got.PendingPin)
	assert.Nil(t, got.PinApprovedBy, "mTLS enrollment has no approving admin")
	require.NotNil(t, got.PinApprovedAt)
	assert.Equal(t, models.DNSIdentityStateStandalone, got.State)
	assert.True(t, got.KnotTLS)
	assert.Equal(t, "3.4.6", got.KnotVersion)

	// The same pin again changes nothing.
	changed, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, int32(1), trig.n.Load())
}

func TestDNSIdentityAbsentMessageMarksUnavailableAndKeepsApprovedPin(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.21", "")
	var trig triggerCounter
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(trig.fire)
	id := readyIdentity(testPin(1))
	id.DesiredGeneration, id.AppliedGeneration = 4, 4
	id.CsmWarnings = []string{"infra_ips 192.0.2.99/32 admits 853"}
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)

	changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, nil)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, int32(1), trig.n.Load())

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateUnavailable, got.State)
	assert.False(t, got.KnotTLS)
	assert.False(t, got.CSMTCPInAllow)
	assert.False(t, got.CSMFirewallActive)
	assert.False(t, got.CSMIPv6Filtering)
	assert.Empty(t, got.KnotVersion)
	assert.Nil(t, got.ReportedPin)
	assert.Empty(t, got.CSMWarnings)
	assert.Zero(t, got.DesiredGeneration)
	assert.Equal(t, testPin(1), got.ApprovedPin, "approved pin survives a beat without identity")
}

func TestDNSIdentityAbsentFirstBeatCreatesUnavailableRow(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.22", "")
	r := repo.NewNodeDNSIdentityRepo(db)

	changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, nil)
	require.NoError(t, err)
	assert.False(t, changed)
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.DNSIdentityStateUnavailable, got.State)
	assert.Nil(t, got.ApprovedPin)
}

func TestDNSIdentityChangedPinWaitsForApproval(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.23", "")
	var trig triggerCounter
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(trig.fire)
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)

	changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, int32(2), trig.n.Load())

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, testPin(1), got.ApprovedPin)
	assert.Equal(t, testPin(2), got.PendingPin)
	assert.Equal(t, testPin(2), got.ReportedPin)

	// Repeating the pending pin is not a change.
	changed, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, int32(2), trig.n.Load())

	// An empty pin leaves the pending approval alone.
	changed, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(nil))
	require.NoError(t, err)
	assert.False(t, changed)
	got, err = r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, testPin(2), got.PendingPin)
	assert.Nil(t, got.ReportedPin)

	// The approved pin reappearing clears the mismatch.
	changed, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, int32(3), trig.n.Load())
	got, err = r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, testPin(1), got.ApprovedPin)
	assert.Nil(t, got.PendingPin)
}

func TestDNSIdentityInvalidPinIsIgnored(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.24", "")
	var trig triggerCounter
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(trig.fire)
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)

	changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(bytes.Repeat([]byte{3}, 31)))
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, int32(1), trig.n.Load())

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateInvalid, got.State)
	assert.Contains(t, got.Reason, "32 bytes")
	assert.Nil(t, got.ReportedPin)
	assert.Nil(t, got.PendingPin)
	assert.Equal(t, testPin(1), got.ApprovedPin)
	assert.False(t, got.KnotTLS, "an invalid identity keeps no readiness")
}

func TestDNSIdentityInvalidPinNeverEnrolls(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.25", "")
	r := repo.NewNodeDNSIdentityRepo(db)

	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(bytes.Repeat([]byte{3}, 33)))
	require.NoError(t, err)
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateInvalid, got.State)
	assert.Nil(t, got.ApprovedPin)
}

func TestDNSIdentityListenAddressesMustBeEntered(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.26", "2001:db8::26")
	r := repo.NewNodeDNSIdentityRepo(db)

	id := readyIdentity(testPin(1))
	id.State = panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_READY
	id.TlsListenAddresses = []string{"192.0.2.26", "2001:db8::26"}
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateReady, got.State)
	assert.Equal(t, []string{"192.0.2.26", "2001:db8::26"}, got.TLSListenAddresses)

	for _, bad := range [][]string{
		{"192.0.2.26", "198.51.100.9"},
		{"2001:DB8::26"}, // non-canonical spelling
		{"0.0.0.0"},
	} {
		id.TlsListenAddresses = bad
		changed, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
		require.NoError(t, err)
		assert.False(t, changed)
		got, err = r.Get(t.Context(), nodeID)
		require.NoError(t, err)
		assert.Equal(t, models.DNSIdentityStateInvalid, got.State, "addresses %v", bad)
		assert.Empty(t, got.TLSListenAddresses, "addresses %v", bad)
		assert.NotContains(t, got.Reason, "198.51.100.9")
		assert.Equal(t, testPin(1), got.ApprovedPin)
	}
}

func TestDNSIdentityUnknownStateIsInvalid(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.27", "")
	r := repo.NewNodeDNSIdentityRepo(db)

	for _, st := range []panelv1.DNSClusterNodeState{
		panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_UNSPECIFIED,
		panelv1.DNSClusterNodeState(99),
	} {
		id := readyIdentity(testPin(1))
		id.State = st
		_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
		require.NoError(t, err)
		got, err := r.Get(t.Context(), nodeID)
		require.NoError(t, err)
		assert.Equal(t, models.DNSIdentityStateInvalid, got.State)
		assert.Nil(t, got.ApprovedPin, "an invalid identity never enrolls")
	}
}

func TestDNSIdentityBoundsReasonAndWarnings(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.28", "")
	r := repo.NewNodeDNSIdentityRepo(db)

	id := readyIdentity(testPin(1))
	id.State = panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_BLOCKED
	id.Reason = "bad\x00reason " + strings.Repeat("x", 5000)
	id.KnotVersion = strings.Repeat("9", 500)
	for i := range 100 {
		id.CsmWarnings = append(id.CsmWarnings, strings.Repeat("w", 1000)+string(rune('a'+i%26)))
	}
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got.Reason), 1024)
	assert.NotContains(t, got.Reason, "\x00")
	assert.True(t, strings.HasPrefix(got.Reason, "badreason"))
	assert.LessOrEqual(t, len(got.KnotVersion), 64)
	assert.LessOrEqual(t, len(got.CSMWarnings), 32)
	for _, w := range got.CSMWarnings {
		assert.LessOrEqual(t, len(w), 256)
	}
}

func TestDNSIdentityGenerationsAreObservational(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.29", "")
	r := repo.NewNodeDNSIdentityRepo(db)

	id := readyIdentity(testPin(1))
	id.DesiredGeneration, id.AppliedGeneration = 7, 6
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)

	// A stale report (agent restored from backup) replaces it as-is.
	id.DesiredGeneration, id.AppliedGeneration = 3, 2
	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, int64(3), got.DesiredGeneration)
	assert.Equal(t, int64(2), got.AppliedGeneration)

	id.DesiredGeneration = math.MaxInt64 + 1
	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, id)
	require.NoError(t, err)
	got, err = r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateInvalid, got.State)
	assert.Zero(t, got.DesiredGeneration)
}

func TestDNSIdentityApprovePendingPin(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.30", "")
	adminID := createDNSIdentityAdmin(t, db)
	var trig triggerCounter
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(trig.fire)

	// Nothing reported yet.
	err := r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(2))
	require.ErrorIs(t, err, repo.ErrDNSPinNotPending)

	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	// No pending pin.
	require.ErrorIs(t, r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(1)), repo.ErrDNSPinNotPending)

	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
	require.NoError(t, err)
	before := trig.n.Load()

	// Stale expectation.
	require.ErrorIs(t, r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(9)), repo.ErrDNSPinNotPending)
	assert.Equal(t, before, trig.n.Load())

	require.NoError(t, r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(2)))
	assert.Equal(t, before+1, trig.n.Load())
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, testPin(2), got.ApprovedPin)
	assert.Nil(t, got.PendingPin)
	require.NotNil(t, got.PinApprovedBy)
	assert.Equal(t, adminID, *got.PinApprovedBy)
	require.NotNil(t, got.PinApprovedAt)

	var role, action string
	var details []byte
	require.NoError(t, db.QueryRow(`SELECT role, action, details FROM audit_logs
		WHERE user_id = $1 AND resource_type = 'node_dns_pin' AND resource_id = $2`,
		adminID, nodeID.String()).Scan(&role, &action, &details))
	assert.Equal(t, models.RoleOwner, role)
	assert.Equal(t, models.AuditUpdate, action)
	assert.Contains(t, string(details), "previous_pin")
	assert.Contains(t, string(details), "approved_pin")

	// Approving again finds nothing pending.
	require.ErrorIs(t, r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(2)), repo.ErrDNSPinNotPending)
}

// The trigger gets the transaction that moved the pins: it sees the
// uncommitted move, and its own writes commit or roll back with it.
func TestDNSIdentityTriggerRunsInPinTransaction(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.33", "")
	adminID := createDNSIdentityAdmin(t, db)
	var seenApproved, seenPending [][]byte
	r := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(func(ctx context.Context, tx repo.DBTX, id uuid.UUID) error {
		var approved, pending []byte
		if err := tx.QueryRowContext(ctx,
			`SELECT approved_pin, pending_pin FROM node_dns_identity WHERE node_id = $1`, id).Scan(&approved, &pending); err != nil {
			return err
		}
		seenApproved, seenPending = append(seenApproved, approved), append(seenPending, pending)
		// A write through tx that the next statement in tx observes.
		_, err := tx.ExecContext(ctx, `UPDATE node_dns_identity SET reason = 'marked' WHERE node_id = $1`, id)
		return err
	})

	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
	require.NoError(t, err)
	require.NoError(t, r.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(2)))

	require.Len(t, seenApproved, 3)
	assert.Equal(t, [][]byte{testPin(1), testPin(1), testPin(2)}, seenApproved)
	assert.Equal(t, [][]byte{nil, testPin(2), nil}, seenPending)
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, "marked", got.Reason, "the trigger's write committed with the approval")
}

func TestDNSIdentityApprovalRollsBackWhenTriggerFails(t *testing.T) {
	db := dnsIdentityDB(t)
	nodeID := createDNSIdentityNode(t, db, "192.0.2.31", "")
	adminID := createDNSIdentityAdmin(t, db)
	r := repo.NewNodeDNSIdentityRepo(db)
	_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
	require.NoError(t, err)
	_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
	require.NoError(t, err)

	boom := errors.New("dirty marker failed")
	failing := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(func(context.Context, repo.DBTX, uuid.UUID) error { return boom })
	require.ErrorIs(t, failing.ApprovePendingPin(t.Context(), nodeID, adminID, testPin(2)), boom)

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, testPin(1), got.ApprovedPin)
	assert.Equal(t, testPin(2), got.PendingPin)
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE user_id = $1`, adminID).Scan(&n))
	assert.Zero(t, n, "no audit row without the pin move")
}

// An approval races a heartbeat that replaces the pending pin. The
// approval either lands on the pin the operator saw or is refused; the
// newer pin is never approved by it.
func TestDNSIdentityApprovalRacesHeartbeat(t *testing.T) {
	db := dnsIdentityDB(t)
	adminID := createDNSIdentityAdmin(t, db)
	r := repo.NewNodeDNSIdentityRepo(db)

	for i := range 10 {
		nodeID := createDNSIdentityNode(t, db, "192.0.2.32", "")
		_, err := r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(1)))
		require.NoError(t, err)
		_, err = r.ReplaceFromHeartbeat(t.Context(), nodeID, readyIdentity(testPin(2)))
		require.NoError(t, err)

		var wg sync.WaitGroup
		var approveErr, beatErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			approveErr = r.ApprovePendingPin(context.Background(), nodeID, adminID, testPin(2))
		}()
		go func() {
			defer wg.Done()
			_, beatErr = r.ReplaceFromHeartbeat(context.Background(), nodeID, readyIdentity(testPin(3)))
		}()
		wg.Wait()
		require.NoError(t, beatErr, "round %d", i)

		got, err := r.Get(t.Context(), nodeID)
		require.NoError(t, err)
		assert.Equal(t, testPin(3), got.PendingPin, "round %d", i)
		if approveErr == nil {
			assert.Equal(t, testPin(2), got.ApprovedPin, "round %d", i)
		} else {
			require.ErrorIs(t, approveErr, repo.ErrDNSPinNotPending, "round %d", i)
			assert.Equal(t, testPin(1), got.ApprovedPin, "round %d", i)
		}
	}
}
