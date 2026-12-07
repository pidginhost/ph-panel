package admin_test

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedFleetNode inserts a node row with the supplied modifications and
// returns the id plus a cleanup. Used by the fleet-health tests to
// give the handler something to enumerate without depending on the
// other admin test fixtures (which mix multiple concerns).
func seedFleetNode(t *testing.T, db *sql.DB, apply func(*models.Node)) (uuid.UUID, func()) {
	t.Helper()
	n := &models.Node{
		Name:        "fleet-" + uuid.NewString()[:8],
		Hostname:    "fleet-host-" + uuid.NewString()[:8],
		IPAddress:   "10.0.0.1",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if apply != nil {
		apply(n)
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	return n.ID, func() {
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
	}
}

func TestFleetHealth_NeverSeenNodeIsStale(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	req := httptest.NewRequest("GET", "/fleet/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code, w.Body.String())

	var got []admin.FleetHealthEntry
	decodeData(t, w.Body.Bytes(), &got)

	var found *admin.FleetHealthEntry
	for i := range got {
		if got[i].NodeID == nodeID.String() {
			found = &got[i]
			break
		}
	}
	require.NotNil(t, found, "seeded node must be in the fleet response")
	assert.False(t, found.IsFresh, "node with no heartbeat row must not be fresh")
	assert.Nil(t, found.ReceivedAt, "never-seen node has no received_at")
	assert.Nil(t, found.CPUPct, "never-seen node has no load data")
	assert.False(t, found.Bootstrapped)
	assert.False(t, found.Revoked)
}

func TestFleetHealth_FreshHeartbeatWithLoadReportsReady(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	// Write a fresh heartbeat row with load data so the handler has
	// something to surface.
	health := repo.NewNodeHealthRepo(db)
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{
		NodeID:         nodeID,
		ReceivedAt:     time.Now().UTC(),
		AgentVersion:   "v1.2.3",
		UptimeSeconds:  3600,
		TenantCount:    5,
		CPUPct:         sql.NullFloat64{Float64: 12.5, Valid: true},
		MemPct:         sql.NullFloat64{Float64: 47.25, Valid: true},
		DiskPct:        sql.NullFloat64{Float64: 8.0, Valid: true},
		CPUCount:       sql.NullInt32{Int32: 8, Valid: true},
		MemTotalBytes:  sql.NullInt64{Int64: 16 * 1024 * 1024 * 1024, Valid: true},
		DiskTotalBytes: sql.NullInt64{Int64: 500 * 1024 * 1024 * 1024, Valid: true},
	}))

	req := httptest.NewRequest("GET", "/fleet/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code, w.Body.String())

	var got []admin.FleetHealthEntry
	decodeData(t, w.Body.Bytes(), &got)

	var entry *admin.FleetHealthEntry
	for i := range got {
		if got[i].NodeID == nodeID.String() {
			entry = &got[i]
			break
		}
	}
	require.NotNil(t, entry)
	assert.True(t, entry.IsFresh, "fresh heartbeat must flag IsFresh=true")
	assert.Equal(t, "v1.2.3", entry.AgentVersion)
	assert.Equal(t, int64(3600), entry.UptimeSeconds)
	assert.Equal(t, int32(5), entry.TenantCount)
	require.NotNil(t, entry.CPUPct)
	assert.InDelta(t, 12.5, *entry.CPUPct, 0.001)
	require.NotNil(t, entry.MemPct)
	assert.InDelta(t, 47.25, *entry.MemPct, 0.001)
	require.NotNil(t, entry.CPUCount)
	assert.Equal(t, int32(8), *entry.CPUCount)
	require.NotNil(t, entry.MemTotalBytes)
	assert.Equal(t, int64(16*1024*1024*1024), *entry.MemTotalBytes)
}

func TestFleetHealth_StaleHeartbeatFlaggedOffline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	// Write a heartbeat row that's hours old — well past any
	// reasonable HeartbeatStaleAfter default.
	old := time.Now().Add(-2 * time.Hour).UTC()
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, ReceivedAt: old, AgentVersion: "v1",
	}))

	req := httptest.NewRequest("GET", "/fleet/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)

	var got []admin.FleetHealthEntry
	decodeData(t, w.Body.Bytes(), &got)

	var entry *admin.FleetHealthEntry
	for i := range got {
		if got[i].NodeID == nodeID.String() {
			entry = &got[i]
			break
		}
	}
	require.NotNil(t, entry)
	assert.False(t, entry.IsFresh, "stale heartbeat must flag IsFresh=false")
	assert.Equal(t, "v1", entry.AgentVersion)
	require.NotNil(t, entry.ReceivedAt)
}

// seedEvent inserts one node_events row with received_at and
// occurred_at both backdated by ago so tests can control ordering.
// received_at is the column the feed sorts on and we need to set it
// explicitly via a direct UPDATE since repo.Insert defaults it to NOW.
func seedEvent(t *testing.T, events *repo.NodeEventRepo, nodeID uuid.UUID, eventID, eventType, severity, message string, ago time.Duration) error {
	t.Helper()
	if _, err := events.Insert(t.Context(), &models.NodeEvent{
		NodeID: nodeID, EventID: eventID, EventType: eventType,
		Severity: severity, Message: message,
		OccurredAt: time.Now().Add(-ago).UTC(),
	}); err != nil {
		return err
	}
	// Backdate received_at so the feed's received_at DESC ordering is
	// deterministic — Insert defaults received_at to NOW() which would
	// make all events appear in insertion order regardless of OccurredAt.
	db, err := openBackdoorDB(t)
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
		time.Now().Add(-ago).UTC(), nodeID, eventID)
	return err
}

// openBackdoorDB gives tests a direct *sql.DB for admin-side fixture
// tweaks (e.g. backdating received_at). Separate helper so the
// DATABASE_URL default stays in one place.
func openBackdoorDB(t *testing.T) (*sql.DB, error) {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	return sql.Open("postgres", dbURL)
}

func TestFleetEvents_FiltersByNodeAndSeverity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeA, cleanupA := seedFleetNode(t, db, nil)
	defer cleanupA()
	nodeB, cleanupB := seedFleetNode(t, db, nil)
	defer cleanupB()

	// Seed a mix: one info on node A, one error on node A, two info on node B.
	events := repo.NewNodeEventRepo(db)
	require.NoError(t, seedEvent(t, events, nodeA, "a-1", "cert_renewal_failed", "error", "cert on node A", 5*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeA, "a-2", "reconciler_drift", "info", "drift on node A", 4*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeB, "b-1", "reconciler_drift", "info", "drift on node B", 3*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeB, "b-2", "reconciler_drift", "info", "drift on node B later", 2*time.Minute))

	// Filter to node A, errors only — expect the single cert event.
	req := httptest.NewRequest("GET", "/fleet/events?node_id="+nodeA.String()+"&severity=error", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())

	var resp struct {
		Events []struct {
			EventID   string `json:"event_id"`
			EventType string `json:"event_type"`
			Severity  string `json:"severity"`
			NodeID    string `json:"node_id"`
		} `json:"events"`
		Total int `json:"total"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 1, resp.Total)
	require.Len(t, resp.Events, 1)
	assert.Equal(t, "a-1", resp.Events[0].EventID)
	assert.Equal(t, "error", resp.Events[0].Severity)
	assert.Equal(t, nodeA.String(), resp.Events[0].NodeID)
}

func TestFleetEvents_NewestFirst(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Ordering invariant: ORDER BY received_at DESC must apply across
	// the filter, even when the agents' own occurred_at fields are
	// out of sync with wall-clock insertion order.
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	events := repo.NewNodeEventRepo(db)
	// Insert in reverse chronological order so the test picks up an
	// ordering regression that happens to match insertion order.
	require.NoError(t, seedEvent(t, events, nodeID, "newer", "x", "info", "newer msg", time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "older", "x", "info", "older msg", 10*time.Minute))

	req := httptest.NewRequest("GET", "/fleet/events?node_id="+nodeID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)

	var resp struct {
		Events []struct {
			EventID string `json:"event_id"`
		} `json:"events"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	require.Len(t, resp.Events, 2)
	assert.Equal(t, "newer", resp.Events[0].EventID, "newest received_at must land first")
	assert.Equal(t, "older", resp.Events[1].EventID)
}

func TestFleetEvents_LimitClamped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	req := httptest.NewRequest("GET", "/fleet/events?limit=999999", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)

	var resp struct {
		Limit int `json:"limit"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 1000, resp.Limit,
		"server must cap the limit even if the client asked for more")
}

func TestFleetEvents_InvalidNodeIDIs400(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	req := httptest.NewRequest("GET", "/fleet/events?node_id=not-a-uuid", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code)
}

func TestFleetHealth_RevokedNodeIsNeverFresh(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// A revoked node whose agent may still be heartbeating must surface
	// as offline on the dashboard. The VerifyPeerCertificate hook is
	// the authoritative enforcement; the dashboard reflects that
	// posture by refusing to call a revoked node "fresh" even with a
	// live heartbeat row.
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, ReceivedAt: time.Now().UTC(), AgentVersion: "v1",
	}))
	require.NoError(t, repo.NewNodeRepo(db).Revoke(t.Context(), nodeID, time.Now().UTC()))

	req := httptest.NewRequest("GET", "/fleet/health", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)

	var got []admin.FleetHealthEntry
	decodeData(t, w.Body.Bytes(), &got)

	var entry *admin.FleetHealthEntry
	for i := range got {
		if got[i].NodeID == nodeID.String() {
			entry = &got[i]
			break
		}
	}
	require.NotNil(t, entry)
	assert.True(t, entry.Revoked, "Revoked flag must surface from nodes.revoked_at")
	require.NotNil(t, entry.RevokedAt)
	assert.False(t, entry.IsFresh,
		"revoked node must read as offline on the dashboard regardless of heartbeat age")
}

// A converged fleet emits drift_fixed and service_up on a schedule.
// They belong in the log, but they buried the rows an operator opened
// the page to read, so the feed hides them unless asked.
func TestFleetEvents_HidesRoutineEventsWhenAsked(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	events := repo.NewNodeEventRepo(db)
	require.NoError(t, seedEvent(t, events, nodeID, "r-1", "drift_fixed", "info", "corrected 6 changes", 5*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "r-2", "service_up", "info", "postfix is active", 4*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "r-3", "cert_renewal_failed", "error", "order failed", 3*time.Minute))
	// The same type at a higher severity is never routine.
	require.NoError(t, seedEvent(t, events, nodeID, "r-4", "runtime_progress", "error", "launch failed", 2*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "r-5", "runtime_progress", "info", "provision completed", time.Minute))

	req := httptest.NewRequest("GET", "/fleet/events?node_id="+nodeID.String()+"&hide_routine=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())

	var resp struct {
		Events []struct {
			EventID string `json:"event_id"`
		} `json:"events"`
		Total int `json:"total"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	got := map[string]bool{}
	for _, e := range resp.Events {
		got[e.EventID] = true
	}
	assert.Equal(t, 2, resp.Total)
	assert.True(t, got["r-3"], "an error must always show")
	assert.True(t, got["r-4"], "a routine type at error severity is not routine")
	assert.False(t, got["r-1"])
	assert.False(t, got["r-2"])
	assert.False(t, got["r-5"])

	// Without the flag the feed is unchanged: nothing is lost, only hidden.
	req = httptest.NewRequest("GET", "/fleet/events?node_id="+nodeID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 5, resp.Total)
}

func TestFleetMetrics_ReturnsLatestSamplePerNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	metrics := repo.NewNodeMetricRepo(db)
	base := time.Now().UTC().Add(-time.Hour)
	for i, total := range []string{"1", "5", "9"} {
		_, err := metrics.Insert(t.Context(), &models.NodeMetric{
			NodeID:     nodeID,
			EventID:    uuid.NewString(),
			MetricType: models.MetricTypeMailQueue,
			SampledAt:  base.Add(time.Duration(i) * time.Minute),
			Metadata:   json.RawMessage(`{"queue_total":"` + total + `"}`),
		})
		require.NoError(t, err)
	}

	req := httptest.NewRequest("GET", "/fleet/metrics?metric_type="+models.MetricTypeMailQueue, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())

	var resp struct {
		Metrics []struct {
			NodeID   string            `json:"node_id"`
			EventID  string            `json:"event_id"`
			Metadata map[string]string `json:"metadata"`
		} `json:"metrics"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	require.Len(t, resp.Metrics, 1, "repeated samples collapse to the newest per node")
	assert.Equal(t, nodeID.String(), resp.Metrics[0].NodeID)
	assert.NotEmpty(t, resp.Metrics[0].EventID)
	assert.Equal(t, "9", resp.Metrics[0].Metadata["queue_total"])
}

func TestFleetMetrics_RequiresAMetricType(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	req := httptest.NewRequest("GET", "/fleet/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, 400, w.Code)
}

// A panel upgraded from before the telemetry split still holds weeks of
// metric rows in node_events. They outnumber everything else in the feed
// until retention clears them, so the routine filter hides them too.
func TestFleetEvents_HidesLegacyTelemetryRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	events := repo.NewNodeEventRepo(db)
	require.NoError(t, seedEvent(t, events, nodeID, "l-1", "tenant_usage", "info", "disk 42", 5*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "l-2", "mail_queue_metrics", "info", "queue 0", 4*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "l-3", "rspamd_metrics", "info", "scanned 3", 3*time.Minute))
	require.NoError(t, seedEvent(t, events, nodeID, "l-4", "cert_renewal_failed", "error", "order failed", time.Minute))

	req := httptest.NewRequest("GET", "/fleet/events?node_id="+nodeID.String()+"&hide_routine=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())

	var resp struct {
		Events []struct {
			EventID string `json:"event_id"`
		} `json:"events"`
		Total int `json:"total"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 1, resp.Total)
	require.Len(t, resp.Events, 1)
	assert.Equal(t, "l-4", resp.Events[0].EventID)
}
