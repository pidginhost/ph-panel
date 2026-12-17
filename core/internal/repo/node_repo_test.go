package repo_test

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestNodeRepo_ListAllIncludesTheEntireFleet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	prefix := "egress-" + uuid.NewString() + "-"
	_, err := db.ExecContext(t.Context(), `INSERT INTO nodes (name, hostname, ip_address, agent_url, status)
		SELECT $1 || i::text, 'example.com', '192.0.2.1', 'https://example.com:9443', 'disabled'
		FROM generate_series(1, 10001) AS i`, prefix)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM nodes WHERE name LIKE $1`, prefix+"%")
		require.NoError(t, err)
	})

	nodes, err := repo.NewNodeRepo(db).ListAll(t.Context())
	require.NoError(t, err)
	byName := make(map[string]models.Node, len(nodes))
	for _, node := range nodes {
		byName[node.Name] = node
	}
	for i := 1; i <= 10001; i++ {
		node, ok := byName[fmt.Sprintf("%s%d", prefix, i)]
		require.True(t, ok, "all nodes must be included regardless of status")
		require.Equal(t, "192.0.2.1", node.IPAddress)
		require.Equal(t, "https://example.com:9443", node.AgentURL)
	}
}

func TestNodeRepo_MarkBootstrapped_HappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewNodeRepo(db)

	// Before bootstrap the cert fields must be null.
	before, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, before)
	assert.Nil(t, before.AgentCertFP)
	assert.Nil(t, before.AgentCertNotAfter)
	assert.Nil(t, before.BootstrappedAt)

	fp := "sha256:deadbeef"
	notAfter := time.Now().Add(365 * 24 * time.Hour).UTC().Truncate(time.Second)
	bootAt := time.Now().UTC().Truncate(time.Second)

	require.NoError(t, r.MarkBootstrapped(t.Context(), nodeID, fp, notAfter, bootAt))

	after, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, after)
	require.NotNil(t, after.AgentCertFP)
	assert.Equal(t, fp, *after.AgentCertFP)
	require.NotNil(t, after.AgentCertNotAfter)
	assert.WithinDuration(t, notAfter, *after.AgentCertNotAfter, time.Second)
	require.NotNil(t, after.BootstrappedAt)
	assert.WithinDuration(t, bootAt, *after.BootstrappedAt, time.Second)
	// MarkBootstrapped must seed agent_cert_issued_at so the
	// RenewCert rate-limit check has a sound timestamp from day one.
	require.NotNil(t, after.AgentCertIssuedAt, "MarkBootstrapped must populate AgentCertIssuedAt")
	assert.WithinDuration(t, bootAt, *after.AgentCertIssuedAt, time.Second)
}

func TestNodeRepo_UpdateAgentCert_RewritesIssuedAt(t *testing.T) {
	// Renewals must rewrite agent_cert_issued_at to "now" (the
	// time the renewal landed). Without this rewrite the rate-limit
	// check on the next RenewCert would compare against the original
	// bootstrap time forever.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewNodeRepo(db)

	bootAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, r.MarkBootstrapped(t.Context(), nodeID, "sha256:bootstrap",
		bootAt.Add(365*24*time.Hour), bootAt))

	renewAt := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, r.UpdateAgentCert(t.Context(), nodeID, models.AgentCertRotation{
		ExpectedFingerprint: new("sha256:bootstrap"),
		Fingerprint:         "sha256:renewed",
		NotAfter:            renewAt.Add(365 * 24 * time.Hour),
		IssuedAt:            renewAt,
		PrevFingerprint:     "sha256:bootstrap",
		PrevValidUntil:      renewAt.Add(time.Hour),
	}))

	after, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, after.AgentCertIssuedAt)
	assert.WithinDuration(t, renewAt, *after.AgentCertIssuedAt, time.Second,
		"UpdateAgentCert must rewrite agent_cert_issued_at to renewal time")
	require.NotNil(t, after.BootstrappedAt)
	assert.WithinDuration(t, bootAt, *after.BootstrappedAt, time.Second,
		"UpdateAgentCert must NOT touch bootstrapped_at — that field records first issue, not last")
}

func TestNodeRepo_MarkBootstrapped_PromotesProvisioningToActive(t *testing.T) {
	// CreateNode hardcodes status='provisioning'. The alerts evaluator
	// and orphan scanner gate downstream behaviour on status='active',
	// so MarkBootstrapped must flip the row to 'active' on first
	// bootstrap or every freshly-bootstrapped node will be silently
	// invisible to those features.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	// createTestNode seeds Status='active' for fixture convenience;
	// reset it to 'provisioning' to mirror the production flow that
	// CreateNode produces.
	_, err := db.Exec("UPDATE nodes SET status = 'provisioning' WHERE id = $1", nodeID)
	require.NoError(t, err)

	r := repo.NewNodeRepo(db)
	require.NoError(t, r.MarkBootstrapped(t.Context(), nodeID, "sha256:promote",
		time.Now().Add(365*24*time.Hour), time.Now()))

	after, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, after)
	assert.Equal(t, "active", after.Status,
		"a successful bootstrap must promote provisioning -> active so alerts/orphan-scanner consider the node")
}

func TestNodeRepo_MarkBootstrapped_LeavesDisabledStatusAlone(t *testing.T) {
	// Re-bootstrapping a node the operator has explicitly disabled must
	// not silently re-enable it. The status flip is scoped to the
	// provisioning -> active transition only.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	_, err := db.Exec("UPDATE nodes SET status = 'disabled' WHERE id = $1", nodeID)
	require.NoError(t, err)

	r := repo.NewNodeRepo(db)
	require.NoError(t, r.MarkBootstrapped(t.Context(), nodeID, "sha256:disabled-rebootstrap",
		time.Now().Add(365*24*time.Hour), time.Now()))

	after, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, "disabled", after.Status,
		"bootstrap must not silently re-enable an explicitly-disabled node")
}

func TestNodeRepo_MarkBootstrapped_NoSuchNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)

	r := repo.NewNodeRepo(db)
	err := r.MarkBootstrapped(t.Context(), uuid.New(), "sha256:x", time.Now().Add(time.Hour), time.Now())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such row")
}

func TestNodeRepo_RevokeUnrevoke_HappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewNodeRepo(db)

	trust, err := r.AgentCertTrust(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	assert.Nil(t, trust.RevokedAt, "fresh node must not be revoked")

	at := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, r.Revoke(t.Context(), nodeID, at))

	trust, err = r.AgentCertTrust(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	assert.NotNil(t, trust.RevokedAt, "Revoke must set the revocation the handshake check reads")

	n, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, n)
	require.NotNil(t, n.RevokedAt, "RevokedAt field must populate on read")
	assert.WithinDuration(t, at, *n.RevokedAt, time.Second)

	require.NoError(t, r.Unrevoke(t.Context(), nodeID))
	trust, err = r.AgentCertTrust(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	assert.Nil(t, trust.RevokedAt, "Unrevoke must clear the flag")
}

func TestNodeRepo_Revoke_NoSuchNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)

	err := repo.NewNodeRepo(db).Revoke(t.Context(), uuid.New(), time.Now())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such row")
}

func TestNodeRepo_Unrevoke_NoSuchNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)

	err := repo.NewNodeRepo(db).Unrevoke(t.Context(), uuid.New())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such row")
}

func TestNodeRepo_AgentCertTrust_UnknownNodeTrustsNothing(t *testing.T) {
	// A deleted node's agent still holds a leaf that chains to the CA
	// and carries a well-formed node id, so neither chain validation
	// nor CN parsing stops it. The lookup reports "no such node" and
	// the handshake check treats that as revoked.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)

	trust, err := repo.NewNodeRepo(db).AgentCertTrust(t.Context(), uuid.New())
	require.NoError(t, err)
	assert.Nil(t, trust)
}

func TestNodeRepo_Revoke_IsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewNodeRepo(db)
	first := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, r.Revoke(t.Context(), nodeID, first))

	// Second revocation overwrites the timestamp (audit: most recent
	// revoke event wins) but does not error.
	second := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, r.Revoke(t.Context(), nodeID, second))

	n, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, n.RevokedAt)
	assert.WithinDuration(t, second, *n.RevokedAt, time.Second)
}

// TestNodeRepo_Delete_CascadesConnectionLogs proves the FK on
// connection_logs.node_id is set up to ON DELETE CASCADE so admin
// DeleteNode succeeds even when the node has connection-log rows.
// node_health, node_events, and bootstrap_tokens already cascade by
// migration 33/34/35; this guard catches regressions on migration 43.
func TestNodeRepo_Delete_CascadesConnectionLogs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	_, err := db.Exec(
		`INSERT INTO connection_logs (level, node_id, node_name, target, method, path, status, duration_ms, message)
		 VALUES ('success', $1, 'cascade-test', 'agent.test', 'gRPC ApplyChange', '/CREATE', 200, 5, 'op=test')`,
		nodeID,
	)
	require.NoError(t, err, "seed connection_logs row")

	require.NoError(t, repo.NewNodeRepo(db).Delete(t.Context(), nodeID),
		"DeleteNode must cascade through connection_logs without FK violation")

	var remaining int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM connection_logs WHERE node_id = $1`, nodeID,
	).Scan(&remaining))
	assert.Equal(t, 0, remaining, "connection_logs rows must be removed by cascade")
}

// A renewal makes the new leaf current and keeps the leaf that
// authenticated it as the previous one, accepted until its overlap
// window ends. A re-bootstrap trusts only the new leaf.
func TestNodeRepo_AgentCertTrust_FollowsRotation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewNodeRepo(db)
	ctx := t.Context()

	trust, err := r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	assert.Nil(t, trust.Fingerprint, "a node that never bootstrapped trusts no leaf")

	bootAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:first", bootAt.Add(365*24*time.Hour), bootAt))
	trust, err = r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust.Fingerprint)
	assert.Equal(t, "sha256:first", *trust.Fingerprint)
	assert.Nil(t, trust.PrevFingerprint)
	assert.Nil(t, trust.PrevValidUntil)

	renewAt := time.Now().UTC().Truncate(time.Second)
	overlapEnd := renewAt.Add(72 * time.Hour)
	require.NoError(t, r.UpdateAgentCert(ctx, nodeID, models.AgentCertRotation{
		ExpectedFingerprint: new("sha256:first"),
		Fingerprint:         "sha256:second",
		NotAfter:            renewAt.Add(365 * 24 * time.Hour),
		IssuedAt:            renewAt,
		PrevFingerprint:     "sha256:first",
		PrevValidUntil:      overlapEnd,
	}))
	trust, err = r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust.Fingerprint)
	assert.Equal(t, "sha256:second", *trust.Fingerprint)
	require.NotNil(t, trust.PrevFingerprint)
	assert.Equal(t, "sha256:first", *trust.PrevFingerprint)
	require.NotNil(t, trust.PrevValidUntil)
	assert.WithinDuration(t, overlapEnd, *trust.PrevValidUntil, time.Second)

	node, err := r.FindByID(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, *trust, node.AgentCertTrust(), "the node row and the handshake lookup must agree")

	rebootAt := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:rebootstrapped", rebootAt.Add(365*24*time.Hour), rebootAt))
	trust, err = r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust.Fingerprint)
	assert.Equal(t, "sha256:rebootstrapped", *trust.Fingerprint)
	assert.Nil(t, trust.PrevFingerprint, "re-bootstrap must drop every earlier leaf at once")
	assert.Nil(t, trust.PrevValidUntil)
}

// These writes represent a renewal authorized before the trust row changed.
func TestNodeRepo_UpdateAgentCert_RejectsStaleTrust(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	r := repo.NewNodeRepo(db)
	ctx := t.Context()
	for _, change := range []string{"rebootstrap", "revoke", "expired previous leaf", "delete"} {
		t.Run(change, func(t *testing.T) {
			nodeID, cleanup := createTestNode(t, db)
			t.Cleanup(cleanup)
			now := time.Now().UTC().Truncate(time.Microsecond)
			require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:original", now.Add(time.Hour), now.Add(-48*time.Hour)))
			rot := models.AgentCertRotation{
				ExpectedFingerprint: new("sha256:original"),
				Fingerprint:         "sha256:stale-renewal", NotAfter: now.Add(365 * 24 * time.Hour), IssuedAt: now,
				PrevFingerprint: "sha256:original", PrevValidUntil: now.Add(72 * time.Hour),
			}
			switch change {
			case "rebootstrap":
				require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:rebootstrap", now.Add(time.Hour), now))
			case "revoke":
				require.NoError(t, r.Revoke(ctx, nodeID, now))
			case "expired previous leaf":
				rot.PrevFingerprint = "sha256:expired"
				_, err := db.ExecContext(ctx, `UPDATE nodes SET agent_cert_prev_fingerprint = $2,
      agent_cert_prev_valid_until = $3 WHERE id = $1`, nodeID, rot.PrevFingerprint, now.Add(-time.Second))
				require.NoError(t, err)
			case "delete":
				require.NoError(t, r.Delete(ctx, nodeID))
			}
			before, err := r.FindByID(ctx, nodeID)
			require.NoError(t, err)
			require.ErrorIs(t, r.UpdateAgentCert(ctx, nodeID, rot), models.ErrAgentCertChanged, "stale authorization must not change trust")
			after, err := r.FindByID(ctx, nodeID)
			require.NoError(t, err)
			assert.Equal(t, before, after, "a rejected renewal must leave the row unchanged")
		})
	}
}

func TestNodeRepo_UpdateAgentCert_ConcurrentRenewals(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewNodeRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:original", now.Add(time.Hour), now.Add(-48*time.Hour)))
	start := make(chan struct{})
	type result struct {
		fingerprint string
		err         error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, fp := range []string{"sha256:first", "sha256:second"} {
		wg.Go(func() {
			<-start
			err := r.UpdateAgentCert(ctx, nodeID, models.AgentCertRotation{
				ExpectedFingerprint: new("sha256:original"),
				Fingerprint:         fp, NotAfter: now.Add(365 * 24 * time.Hour), IssuedAt: now,
				PrevFingerprint: "sha256:original", PrevValidUntil: now.Add(72 * time.Hour),
			})
			results <- result{fp, err}
		})
	}
	close(start)
	wg.Wait()
	close(results)
	var accepted []string
	for result := range results {
		if result.err == nil {
			accepted = append(accepted, result.fingerprint)
		} else {
			require.ErrorIs(t, result.err, models.ErrAgentCertChanged)
		}
	}
	require.Len(t, accepted, 1, "only one renewal of the same generation may succeed")
	trust, err := r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	require.NotNil(t, trust.Fingerprint)
	assert.Equal(t, accepted[0], *trust.Fingerprint, "the successful response must remain trusted")
}

func TestNodeRepo_UpdateAgentCert_RetryKeepsOverlapDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewNodeRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(time.Hour)
	require.NoError(t, r.MarkBootstrapped(ctx, nodeID, "sha256:original", now.Add(24*time.Hour), now.Add(-48*time.Hour)))
	require.NoError(t, r.UpdateAgentCert(ctx, nodeID, models.AgentCertRotation{
		ExpectedFingerprint: new("sha256:original"),
		Fingerprint:         "sha256:undelivered",
		NotAfter:            now.Add(365 * 24 * time.Hour),
		IssuedAt:            now.Add(-48 * time.Hour),
		PrevFingerprint:     "sha256:original",
		PrevValidUntil:      deadline,
	}))
	require.NoError(t, r.UpdateAgentCert(ctx, nodeID, models.AgentCertRotation{
		ExpectedFingerprint: new("sha256:undelivered"),
		Fingerprint:         "sha256:retry",
		NotAfter:            now.Add(365 * 24 * time.Hour),
		IssuedAt:            now,
		PrevFingerprint:     "sha256:original",
		PrevValidUntil:      now.Add(72 * time.Hour),
	}))
	trust, err := r.AgentCertTrust(ctx, nodeID)
	require.NoError(t, err)
	require.NotNil(t, trust)
	require.NotNil(t, trust.PrevValidUntil)
	assert.True(t, deadline.Equal(*trust.PrevValidUntil), "a retry must preserve the original deadline")
	require.NoError(t, trust.Check("sha256:retry", deadline))
	require.ErrorIs(t, trust.Check("sha256:original", deadline), models.ErrAgentLeafNotTrusted)
}

func TestNodeRepo_UpdateLabels_NilClears(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewNodeRepo(db)

	require.NoError(t, r.UpdateLabels(t.Context(), nodeID, []string{"smoke"}))
	// A label copy of a node with no labels is nil; it must clear, not fail
	// the NOT NULL constraint.
	require.NoError(t, r.UpdateLabels(t.Context(), nodeID, nil))
	node, err := r.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, node)
	assert.Empty(t, node.Labels)
}

func TestNodeRepo_NodeTypeAndIPv6RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	r := repo.NewNodeRepo(db)

	n := &models.Node{
		Name: "nodetype-" + uuid.NewString(), Hostname: "ns.example.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://192.0.2.53:9443",
	}
	require.NoError(t, r.Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })

	got, err := r.FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, models.NodeTypeHosting, got.NodeType, "an unset type defaults to hosting")
	assert.Empty(t, got.IPv6Address)

	got.NodeType = models.NodeTypeDNSOnly
	got.IPv6Address = "2001:db8::53"
	require.NoError(t, r.Update(t.Context(), got))
	got, err = r.FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, models.NodeTypeDNSOnly, got.NodeType)
	assert.Equal(t, "2001:db8::53", got.IPv6Address)
	assert.False(t, got.Hosts(models.KindHosting))
}

// seedDNSOnlyTestUsers inserts an account owner and reseller that the
// trigger tests attach accounts to.
func seedDNSOnlyTestUsers(t *testing.T, db *sql.DB) (userID, resellerID uuid.UUID) {
	t.Helper()
	userID, resellerID = uuid.New(), uuid.New()
	suffix := uuid.NewString()[:8]
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
		userID, "dnsonly-"+suffix, "dnsonly-"+suffix+"@example.test",
		resellerID, "dnsonly-r-"+suffix, "dnsonly-r-"+suffix+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE user_id = $1`, userID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
	})
	return userID, resellerID
}

type sqlExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertDNSOnlyTestAccount(db sqlExecer, userID, resellerID uuid.UUID, nodeID *uuid.UUID) (uuid.UUID, error) {
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, status)
		VALUES ($1, $2, $3, $4, $5, 'active')`, id, userID, resellerID, nodeID, "dnsonly-"+id.String()[:8]+".test")
	return id, err
}

func requireDNSOnlyViolation(t *testing.T, err error) {
	t.Helper()
	var pqErr *pq.Error
	require.Truef(t, errors.As(err, &pqErr), "want a check violation, got %v", err)
	assert.Equal(t, "23514", string(pqErr.Code))
	assert.Contains(t, pqErr.Message, "dns_only")
}

func createDNSOnlyTestNode(t *testing.T, db *sql.DB, nodeType string) uuid.UUID {
	t.Helper()
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM cpanel_migrations WHERE node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM accounts WHERE node_id = $1`, nodeID)
	})
	_, err := db.Exec(`UPDATE nodes SET node_type = $2 WHERE id = $1`, nodeID, nodeType)
	require.NoError(t, err)
	return nodeID
}

func TestDNSOnlyNodeRefusesAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	userID, resellerID := seedDNSOnlyTestUsers(t, db)
	dnsNode := createDNSOnlyTestNode(t, db, models.NodeTypeDNSOnly)
	hostingNode := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)

	_, err := insertDNSOnlyTestAccount(db, userID, resellerID, &dnsNode)
	requireDNSOnlyViolation(t, err)

	_, err = insertDNSOnlyTestAccount(db, userID, resellerID, nil)
	require.NoError(t, err, "an account without a node is not hosted anywhere")

	accountID, err := insertDNSOnlyTestAccount(db, userID, resellerID, &hostingNode)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET node_id = $2 WHERE id = $1`, accountID, dnsNode)
	requireDNSOnlyViolation(t, err)

	_, err = db.Exec(`UPDATE nodes SET node_type = 'dns_only' WHERE id = $1`, hostingNode)
	requireDNSOnlyViolation(t, err)

	var nodeType string
	require.NoError(t, db.QueryRow(`SELECT node_type FROM nodes WHERE id = $1`, hostingNode).Scan(&nodeType))
	assert.Equal(t, models.NodeTypeHosting, nodeType)
}

// waitForLockWait blocks until backend pid is queued on a row lock, so the
// test knows the second transaction is parked behind the first.
func waitForLockWait(t *testing.T, db *sql.DB, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		require.NoError(t, db.QueryRow(`SELECT COALESCE(wait_event_type = 'Lock', false)
			FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&waiting))
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("backend %d never waited on a lock", pid)
}

// countDNSOnlyNodeReferences counts the work placed on nodeID while it is
// dns_only: accounts, allow-list entries and in-flight migrations.
func countDNSOnlyNodeReferences(t *testing.T, db *sql.DB, nodeID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COALESCE((SELECT
		(SELECT count(*) FROM accounts WHERE node_id = n.id)
		+ (SELECT count(*) FROM users WHERE n.id = ANY(allowed_node_ids))
		+ (SELECT count(*) FROM account_migrations WHERE status = 'running' AND (source_node_id = n.id OR dest_node_id = n.id))
		+ (SELECT count(*) FROM cpanel_migrations WHERE status IN ('pending', 'running') AND node_id = n.id)
		FROM nodes n WHERE n.id = $1 AND n.node_type = 'dns_only'), 0)`, nodeID).Scan(&n))
	return n
}

func insertDNSOnlyTestCpanelMigration(db sqlExecer, resellerID, nodeID uuid.UUID) error {
	_, err := db.Exec(`INSERT INTO cpanel_migrations (created_by, reseller_id, source_kind, node_id)
		VALUES ($1, $1, 'upload', $2)`, resellerID, nodeID)
	return err
}

func setDNSOnlyTestAllowList(db sqlExecer, resellerID, nodeID uuid.UUID) error {
	_, err := db.Exec(`UPDATE users SET allowed_node_ids = ARRAY[$2::uuid] WHERE id = $1`, resellerID, nodeID)
	return err
}

func TestDNSOnlyTypeChangeRacesAccountInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	userID, resellerID := seedDNSOnlyTestUsers(t, db)

	typeChange := func(tx *sql.Tx, nodeID uuid.UUID) error {
		_, err := tx.Exec(`UPDATE nodes SET node_type = 'dns_only' WHERE id = $1`, nodeID)
		return err
	}
	accountInsert := func(tx *sql.Tx, nodeID uuid.UUID) error {
		_, err := insertDNSOnlyTestAccount(tx, userID, resellerID, &nodeID)
		return err
	}
	allowList := func(tx *sql.Tx, nodeID uuid.UUID) error {
		return setDNSOnlyTestAllowList(tx, resellerID, nodeID)
	}
	cpanelMigration := func(tx *sql.Tx, nodeID uuid.UUID) error {
		return insertDNSOnlyTestCpanelMigration(tx, resellerID, nodeID)
	}

	// Each ordering parks the second transaction behind the first one's row
	// lock, then commits the first: the second must fail, never both win.
	type ordering struct {
		name          string
		first, second func(*sql.Tx, uuid.UUID) error
	}
	var orderings []ordering
	for _, op := range []struct {
		name string
		fn   func(*sql.Tx, uuid.UUID) error
	}{
		{"account_insert", accountInsert},
		{"allow_list", allowList},
		{"cpanel_migration", cpanelMigration},
	} {
		orderings = append(orderings,
			ordering{"type_change_before_" + op.name, typeChange, op.fn},
			ordering{op.name + "_before_type_change", op.fn, typeChange})
	}
	for _, tc := range orderings {
		t.Run(tc.name, func(t *testing.T) {
			nodeID := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)
			txFirst, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer txFirst.Rollback() //nolint:errcheck
			txSecond, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer txSecond.Rollback() //nolint:errcheck

			var secondPID int
			require.NoError(t, txSecond.QueryRow(`SELECT pg_backend_pid()`).Scan(&secondPID))
			require.NoError(t, tc.first(txFirst, nodeID))

			done := make(chan error, 1)
			go func() { done <- tc.second(txSecond, nodeID) }()
			waitForLockWait(t, db, secondPID)
			require.NoError(t, txFirst.Commit())

			requireDNSOnlyViolation(t, <-done)
			assert.Zero(t, countDNSOnlyNodeReferences(t, db, nodeID))
		})
	}

	t.Run("unordered", func(t *testing.T) {
		for i := 0; i < 20; i++ {
			nodeID := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)
			var wg sync.WaitGroup
			start := make(chan struct{})
			errs := make([]error, 2)
			for j, op := range []func(*sql.Tx, uuid.UUID) error{typeChange, accountInsert} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					tx, err := db.BeginTx(t.Context(), nil)
					if err != nil {
						errs[j] = err
						return
					}
					defer tx.Rollback() //nolint:errcheck
					<-start
					if err := op(tx, nodeID); err != nil {
						errs[j] = err
						return
					}
					errs[j] = tx.Commit()
				}()
			}
			close(start)
			wg.Wait()

			failed := 0
			for _, err := range errs {
				if err != nil {
					requireDNSOnlyViolation(t, err)
					failed++
				}
			}
			require.Equal(t, 1, failed, "exactly one side must lose the race")
			require.Zero(t, countDNSOnlyNodeReferences(t, db, nodeID))
		}
	})
}

// Every kind of work that targets a node blocks its conversion to dns_only,
// both in the repo's locked check and in the database trigger, and none of
// it can be pointed at a node that already is dns_only.
func TestDNSOnlyConversionRefusedByReferences(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	userID, resellerID := seedDNSOnlyTestUsers(t, db)
	r := repo.NewNodeRepo(db)

	runningMigration := func(t *testing.T, source, dest uuid.UUID) error {
		accountID, err := insertDNSOnlyTestAccount(db, userID, resellerID, &source)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id)
			VALUES ($1, $2, $3)`, accountID, source, dest)
		return err
	}

	for _, tc := range []struct {
		name       string
		constraint string
		want       error
		// reference points work at node; finish ends it in a final state
		// where it no longer blocks, or is nil when it cannot end.
		reference func(t *testing.T, node uuid.UUID) error
		finish    func(t *testing.T, node uuid.UUID)
	}{
		{
			name: "allow_list", constraint: "nodes_dns_only_allow_list", want: repo.ErrNodeInAllowList,
			reference: func(t *testing.T, node uuid.UUID) error { return setDNSOnlyTestAllowList(db, resellerID, node) },
			finish: func(t *testing.T, node uuid.UUID) {
				_, err := db.Exec(`UPDATE users SET allowed_node_ids = NULL WHERE id = $1`, resellerID)
				require.NoError(t, err)
			},
		},
		{
			name: "account_migration_destination", constraint: "nodes_dns_only_migration", want: repo.ErrNodeHasMigration,
			reference: func(t *testing.T, node uuid.UUID) error {
				return runningMigration(t, createDNSOnlyTestNode(t, db, models.NodeTypeHosting), node)
			},
			finish: func(t *testing.T, node uuid.UUID) {
				_, err := db.Exec(`UPDATE account_migrations SET status = 'success', finished_at = NOW() WHERE dest_node_id = $1`, node)
				require.NoError(t, err)
			},
		},
		{
			name: "cpanel_migration", constraint: "nodes_dns_only_migration", want: repo.ErrNodeHasMigration,
			reference: func(t *testing.T, node uuid.UUID) error {
				return insertDNSOnlyTestCpanelMigration(db, resellerID, node)
			},
			finish: func(t *testing.T, node uuid.UUID) {
				_, err := db.Exec(`UPDATE cpanel_migrations SET status = 'canceled', finished_at = NOW() WHERE node_id = $1`, node)
				require.NoError(t, err)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dnsNode := createDNSOnlyTestNode(t, db, models.NodeTypeDNSOnly)
			requireDNSOnlyViolation(t, tc.reference(t, dnsNode))

			node := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)
			require.NoError(t, tc.reference(t, node))

			require.ErrorIs(t, r.DNSOnlyConflict(t.Context(), node), tc.want)

			_, err := db.Exec(`UPDATE nodes SET node_type = 'dns_only' WHERE id = $1`, node)
			var pqErr *pq.Error
			require.Truef(t, errors.As(err, &pqErr), "want a check violation, got %v", err)
			assert.Equal(t, "23514", string(pqErr.Code))
			assert.Equal(t, tc.constraint, pqErr.Constraint)

			stored, err := r.FindByID(t.Context(), node)
			require.NoError(t, err)
			stored.NodeType = models.NodeTypeDNSOnly
			require.ErrorIs(t, r.Update(t.Context(), stored), tc.want)

			tc.finish(t, node)
			require.NoError(t, r.DNSOnlyConflict(t.Context(), node))
			require.NoError(t, r.Update(t.Context(), stored))
		})
	}

	t.Run("accounts", func(t *testing.T) {
		node := createDNSOnlyTestNode(t, db, models.NodeTypeHosting)
		_, err := insertDNSOnlyTestAccount(db, userID, resellerID, &node)
		require.NoError(t, err)
		require.ErrorIs(t, r.DNSOnlyConflict(t.Context(), node), repo.ErrNodeHasAccounts)
		stored, err := r.FindByID(t.Context(), node)
		require.NoError(t, err)
		stored.NodeType = models.NodeTypeDNSOnly
		require.ErrorIs(t, r.Update(t.Context(), stored), repo.ErrNodeHasAccounts)
	})
}
