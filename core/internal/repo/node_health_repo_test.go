package repo_test

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// openTestDB connects to the Postgres instance configured via
// DATABASE_URL. Tests skip when the DB is unreachable so CI
// environments without a live DB do not fail — the repo package is
// deliberately unit-test-free and relies on these integration tests
// for correctness.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	return db
}

// createTestNode inserts a disposable node with a unique name so
// parallel tests do not collide. Returns the node ID and a cleanup
// function that deletes the node (cascades to node_health / node_events).
func createTestNode(t *testing.T, db *sql.DB) (uuid.UUID, func()) {
	t.Helper()
	n := &models.Node{
		Name:        "health-test-" + uuid.NewString(),
		Hostname:    "health-test-host",
		IPAddress:   "10.0.0.99",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("create test node: %v", err)
	}
	return n.ID, func() {
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
	}
}

func TestNodeHealthRepo_UpsertThenGet(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeHealthRepo(db)
	ctx := t.Context()

	now := time.Now().UTC().Truncate(time.Second)
	in := &models.NodeHealth{
		NodeID:        nodeID,
		ReceivedAt:    now,
		AgentSentAt:   sql.NullTime{Time: now.Add(-50 * time.Millisecond), Valid: true},
		AgentVersion:  "v1.2.3",
		BuildHash:     "abc1234",
		UptimeSeconds: 3600,
		TenantCount:   7,
	}
	if err := r.Upsert(ctx, in); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err := r.Get(ctx, nodeID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatal("expected a row after Upsert, got nil")
	}
	if got.AgentVersion != "v1.2.3" {
		t.Errorf("agent_version: want v1.2.3, got %q", got.AgentVersion)
	}
	if got.UptimeSeconds != 3600 {
		t.Errorf("uptime_seconds: want 3600, got %d", got.UptimeSeconds)
	}
	if got.TenantCount != 7 {
		t.Errorf("tenant_count: want 7, got %d", got.TenantCount)
	}
	if got.ReceivedAt.Unix() != now.Unix() {
		t.Errorf("received_at: want %v, got %v", now, got.ReceivedAt)
	}
	if !got.AgentSentAt.Valid || got.AgentSentAt.Time.Unix() != in.AgentSentAt.Time.Unix() {
		t.Errorf("agent_sent_at: want %v, got %+v", in.AgentSentAt, got.AgentSentAt)
	}
}

func TestNodeHealthRepo_UpsertOverwrites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeHealthRepo(db)
	ctx := t.Context()

	first := &models.NodeHealth{NodeID: nodeID, AgentVersion: "v1", TenantCount: 1}
	if err := r.Upsert(ctx, first); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second := &models.NodeHealth{NodeID: nodeID, AgentVersion: "v2", TenantCount: 5}
	if err := r.Upsert(ctx, second); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	got, err := r.Get(ctx, nodeID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.AgentVersion != "v2" || got.TenantCount != 5 {
		t.Errorf("upsert did not overwrite: version=%q count=%d", got.AgentVersion, got.TenantCount)
	}
}

func TestNodeHealthRepo_GetUnknownReturnsNil(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewNodeHealthRepo(db)
	got, err := r.Get(t.Context(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Errorf("unknown node should return nil, got %+v", got)
	}
}

func TestNodeHealthRepo_IsFresh(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeHealthRepo(db)
	ctx := t.Context()

	// Never-seen node: not fresh.
	fresh, err := r.IsFresh(ctx, nodeID, 30*time.Second)
	if err != nil || fresh {
		t.Fatalf("never-seen node: fresh=%v err=%v", fresh, err)
	}

	// Fresh heartbeat: within window.
	if err := r.Upsert(ctx, &models.NodeHealth{NodeID: nodeID, ReceivedAt: time.Now()}); err != nil {
		t.Fatalf("upsert fresh: %v", err)
	}
	fresh, err = r.IsFresh(ctx, nodeID, 30*time.Second)
	if err != nil {
		t.Fatalf("is-fresh: %v", err)
	}
	if !fresh {
		t.Error("just-received heartbeat must be fresh")
	}

	// Stale heartbeat: older than window.
	oldTime := time.Now().Add(-5 * time.Minute)
	if err := r.Upsert(ctx, &models.NodeHealth{NodeID: nodeID, ReceivedAt: oldTime}); err != nil {
		t.Fatalf("upsert stale: %v", err)
	}
	fresh, err = r.IsFresh(ctx, nodeID, 30*time.Second)
	if err != nil {
		t.Fatalf("is-fresh stale: %v", err)
	}
	if fresh {
		t.Error("5-minute-old heartbeat must not be fresh with 30s window")
	}
}

func TestNodeHealthRepo_IsFreshRejectsNonPositiveWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewNodeHealthRepo(db)
	if _, err := r.IsFresh(t.Context(), uuid.New(), 0); err == nil {
		t.Fatal("zero window must be rejected")
	}
	if _, err := r.IsFresh(t.Context(), uuid.New(), -time.Second); err == nil {
		t.Fatal("negative window must be rejected")
	}
}

func TestNodeHealthRepo_RejectsUnknownNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewNodeHealthRepo(db)
	err := r.Upsert(t.Context(), &models.NodeHealth{NodeID: uuid.New()})
	if err == nil {
		t.Fatal("heartbeat for non-existent node must fail (FK violation)")
	}
}

func TestNodeHealthRepo_Delete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeHealthRepo(db)
	ctx := t.Context()
	if err := r.Upsert(ctx, &models.NodeHealth{NodeID: nodeID}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := r.Delete(ctx, nodeID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	got, err := r.Get(ctx, nodeID)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if got != nil {
		t.Error("node_health row should be gone after Delete")
	}
}

func TestNodeHealthRepo_LastHeartbeats(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	seen, cleanupSeen := createTestNode(t, db)
	defer cleanupSeen()
	silent, cleanupSilent := createTestNode(t, db)
	defer cleanupSilent()

	r := repo.NewNodeHealthRepo(db)
	received := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	if err := r.Upsert(t.Context(), &models.NodeHealth{NodeID: seen, ReceivedAt: received, Capabilities: []string{models.StaticProfileCapability}}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err := r.LastHeartbeats(t.Context())
	if err != nil {
		t.Fatalf("last heartbeats: %v", err)
	}
	require.True(t, got[seen].StaticProfile)
	if !got[seen].ReceivedAt.Equal(received) {
		t.Errorf("last heartbeat = %s, want %s", got[seen].ReceivedAt, received)
	}
	if _, ok := got[silent]; ok {
		t.Error("a node that never sent a heartbeat must have no entry")
	}
}

func primaryWakes(t *testing.T, db *sql.DB, nodeID uuid.UUID) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM dns_zone_publication_wakes WHERE kind = 'primary' AND node_id = $1`, nodeID).Scan(&n); err != nil {
		t.Fatalf("count wakes: %v", err)
	}
	return n
}

func TestNodeHealthRepo_RecordHeartbeatIgnoresOlderSnapshot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()
	r := repo.NewNodeHealthRepo(db)
	now := time.Now().Truncate(time.Microsecond)
	latest := &models.NodeHealth{NodeID: nodeID, ReceivedAt: now, UptimeSeconds: 100, AgentVersion: "1.2.0"}
	require.NoError(t, r.Upsert(t.Context(), latest))
	// An earlier request can wait for a pooled connection or row lock
	// while the later request commits first.
	returned, err := r.RecordHeartbeat(t.Context(), &models.NodeHealth{
		NodeID: nodeID, ReceivedAt: now.Add(-time.Minute), UptimeSeconds: 40, AgentVersion: "1.1.0",
	}, 30*time.Second, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.False(t, returned)
	assert.Zero(t, primaryWakes(t, db, nodeID))
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, latest.UptimeSeconds, got.UptimeSeconds)
	assert.Equal(t, latest.AgentVersion, got.AgentVersion)
	assert.True(t, latest.ReceivedAt.Equal(got.ReceivedAt))
}

func TestNodeHealthRepo_RecordHeartbeatZeroUptimeIsUnknown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()
	r := repo.NewNodeHealthRepo(db)
	now := time.Now().Truncate(time.Microsecond)
	require.NoError(t, r.Upsert(t.Context(), &models.NodeHealth{NodeID: nodeID, ReceivedAt: now, UptimeSeconds: 100}))
	for _, step := range []struct {
		uptime int64
		want   bool
	}{
		{0, false},   // The agent sends zero when its sampler fails.
		{120, false}, // Sampling recovers without a process restart.
		{0, false},   // A real restart can also first report zero.
		{10, true},   // Its first positive sample confirms the restart.
		{20, false},
	} {
		now = now.Add(10 * time.Second)
		returned, err := r.RecordHeartbeat(t.Context(), &models.NodeHealth{
			NodeID: nodeID, ReceivedAt: now, UptimeSeconds: step.uptime,
		}, 30*time.Second, now.Add(-time.Hour))
		require.NoError(t, err)
		assert.Equal(t, step.want, returned, "uptime %d", step.uptime)
		got, err := r.Get(t.Context(), nodeID)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.True(t, now.Equal(got.ReceivedAt), "liveness still advances")
	}
	assert.Equal(t, 1, primaryWakes(t, db, nodeID), "only the confirmed restart wakes publications")
	now = now.Add(time.Minute)
	returned, err := r.RecordHeartbeat(t.Context(), &models.NodeHealth{
		NodeID: nodeID, ReceivedAt: now,
	}, 30*time.Second, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.True(t, returned, "a stale-to-fresh return does not need an uptime sample")
	assert.Equal(t, 2, primaryWakes(t, db, nodeID))
}

// A heartbeat ends a gap when the node had no fresh heartbeat or the agent
// restarted; only such a beat wakes the node's publications waiting for it,
// in the heartbeat's own transaction. It counts as the agent's return only
// when the beat before the gap arrived after the caller started.
func TestNodeHealthRepo_RecordHeartbeatReportsRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()

	r := repo.NewNodeHealthRepo(db)
	ctx := t.Context()
	const window = 30 * time.Second
	now := time.Now().Truncate(time.Microsecond) // PostgreSQL rounds sub-microsecond input
	started := now.Add(-20 * time.Minute)
	steps := []struct {
		name     string
		since    time.Time
		received time.Time
		uptime   int64
		gap      bool
		returned bool
	}{
		{"first heartbeat", started, now.Add(-10 * time.Minute), 100, true, false},
		{"fresh beat from the same process", started, now.Add(-10*time.Minute + 10*time.Second), 110, false, false},
		{"beat after the stale window", started, now.Add(-5 * time.Minute), 400, true, true},
		{"fresh beat from a new process", started, now.Add(-5*time.Minute + 10*time.Second), 5, true, true},
		{"next fresh beat", started, now.Add(-5*time.Minute + 20*time.Second), 15, false, false},
		{"beat exactly at the window", started, now.Add(-5*time.Minute + 50*time.Second), 45, false, false},
		{"stale beat after the caller restarted", now.Add(-time.Minute), now.Add(-30 * time.Second), 330, true, false},
		{"restarted agent after the caller restarted", now.Add(-time.Minute), now.Add(-20 * time.Second), 2, true, true},
	}
	wakes := 0
	for _, s := range steps {
		returned, err := r.RecordHeartbeat(ctx, &models.NodeHealth{NodeID: nodeID, ReceivedAt: s.received, UptimeSeconds: s.uptime, AgentVersion: "v1.2.0"}, window, s.since)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if returned != s.returned {
			t.Errorf("%s: returned = %v, want %v", s.name, returned, s.returned)
		}
		if s.gap {
			wakes++
		}
		if got := primaryWakes(t, db, nodeID); got != wakes {
			t.Errorf("%s: %d primary wakes, want %d", s.name, got, wakes)
		}
		h, err := r.Get(ctx, nodeID)
		if err != nil || h == nil {
			t.Fatalf("%s: get: %v", s.name, err)
		}
		if h.UptimeSeconds != s.uptime || h.AgentVersion != "v1.2.0" || !h.ReceivedAt.Equal(s.received.Truncate(time.Microsecond)) {
			t.Errorf("%s: stored %+v", s.name, h)
		}
	}

	if _, err := r.RecordHeartbeat(ctx, &models.NodeHealth{NodeID: nodeID}, 0, started); err == nil {
		t.Error("a zero stale window must be rejected")
	}
	if _, err := r.RecordHeartbeat(ctx, &models.NodeHealth{NodeID: uuid.New()}, window, started); err == nil {
		t.Error("a heartbeat for an unknown node must fail")
	}
}

// Whether a node's agent reports DNS cluster support decides whether the
// publishers pull from it as a zone primary, so a heartbeat that gains or
// loses the capability marks every node for a new snapshot in its own
// transaction. Other beats mark nothing.
func TestNodeHealthRepo_RecordHeartbeatMarksClusterOnCapabilityChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()
	allMarks := func() int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_dirty_marks WHERE node_id IS NULL`).Scan(&n))
		return n
	}
	r := repo.NewNodeHealthRepo(db)
	now := time.Now().Truncate(time.Microsecond)
	for i, step := range []struct {
		caps []string
		mark bool
	}{
		{nil, false},
		{[]string{"other"}, false},
		{[]string{"other", models.DNSClusterCapability}, true},
		{[]string{models.DNSClusterCapability}, false},
		{nil, true},
	} {
		before := allMarks()
		now = now.Add(10 * time.Second)
		_, err := r.RecordHeartbeat(t.Context(), &models.NodeHealth{NodeID: nodeID, ReceivedAt: now, UptimeSeconds: int64(100 + i),
			Capabilities: step.caps}, 30*time.Second, now.Add(-time.Hour))
		require.NoError(t, err)
		assert.Equal(t, step.mark, allMarks() > before, "step %d %v", i, step.caps)
	}
}

// An agent marked incompatible, or whose snapshot was rejected, is tried
// again when it restarts with the cluster capability, even on the version
// the panel recorded: that version may be taken from a heartbeat sent
// before the agent that answered was swapped in. A restart without the
// capability, or a beat that is no restart, revives nothing.
func TestNodeHealthRepo_RecordHeartbeatRevivesRestartedAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, parked := range []string{"incompatible", "rejected"} {
		t.Run(parked, func(t *testing.T) {
			db := openTestDB(t)
			defer db.Close() //nolint:errcheck
			nodeID, cleanup := createTestNode(t, db)
			defer cleanup()
			defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()
			const recorded = "v1.1.0-58-g3e72784"
			_, err := db.Exec(`INSERT INTO dns_cluster_node_state (node_id, last_state, incompatible,
				incompatible_version) VALUES ($1, $2, $3, $4)`, nodeID,
				map[bool]string{true: "sending", false: "rejected"}[parked == "incompatible"], parked == "incompatible", recorded)
			require.NoError(t, err)
			states := repo.NewDNSClusterStateRepo(db, nil)
			r := repo.NewNodeHealthRepo(db)
			now := time.Now().Truncate(time.Microsecond)
			for i, step := range []struct {
				version string
				uptime  int64
				capable bool
				revived bool
			}{
				{recorded, 1000, true, false},
				{"1.1.0", 4, false, false}, // restarted into an agent without support
				{"1.1.0", 19, false, false},
				{recorded, 3, true, true}, // back on the recorded build, which implements it
			} {
				now = now.Add(15 * time.Second)
				var caps []string
				if step.capable {
					caps = []string{models.DNSClusterCapability}
				}
				_, err := r.RecordHeartbeat(t.Context(), &models.NodeHealth{NodeID: nodeID, ReceivedAt: now,
					UptimeSeconds: step.uptime, AgentVersion: step.version, Capabilities: caps}, 30*time.Second, now.Add(-time.Hour))
				require.NoError(t, err)
				require.NoError(t, states.ReviveIncompatible(t.Context()))
				st, err := states.Get(t.Context(), nodeID)
				require.NoError(t, err)
				parkedNow := st.Incompatible || st.LastState == repo.DNSClusterStateRejected
				assert.Equal(t, !step.revived, parkedNow, "step %d", i)
				if step.revived {
					assert.True(t, st.Dirty(), "the revived node is due work")
					assert.Empty(t, st.IncompatibleVersion)
				}
			}
		})
	}
}
