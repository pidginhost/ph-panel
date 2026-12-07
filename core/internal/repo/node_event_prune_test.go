package repo_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// One node with one tenant produced ~120 event rows an hour, so the
// table needs a retention policy. It is tiered because the tiers are
// used differently: info is telemetry an operator skims for a day or
// two, warn and error are what an incident review reads back weeks
// later, and an unresolved orphan is outstanding work that must never
// disappear on a timer.
func TestNodeEventRepoPruneByRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := context.Background()
	now := time.Now().UTC()

	seed := func(eventType, severity string, age time.Duration, resolved bool) string {
		id := uuid.NewString()
		_, err := r.Insert(ctx, &models.NodeEvent{
			NodeID:     nodeID,
			EventID:    id,
			EventType:  eventType,
			Severity:   severity,
			OccurredAt: now.Add(-age),
		})
		require.NoError(t, err)
		// received_at defaults to NOW(); age it directly so the test does
		// not have to wait.
		args := []any{now.Add(-age), nodeID, id}
		query := `UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`
		if resolved {
			query = `UPDATE node_events SET received_at = $1, resolved_at = $1 WHERE node_id = $2 AND event_id = $3`
		}
		_, err = db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
		return id
	}

	staleInfo := seed("service_up", models.EventSeverityInfo, 20*24*time.Hour, false)
	freshInfo := seed("service_up", models.EventSeverityInfo, 2*24*time.Hour, false)
	staleWarn := seed("reconcile_failed", models.EventSeverityWarn, 100*24*time.Hour, false)
	freshWarn := seed("reconcile_failed", models.EventSeverityWarn, 30*24*time.Hour, false)
	staleError := seed("cert_renewal_failed", models.EventSeverityError, 200*24*time.Hour, false)
	freshError := seed("cert_renewal_failed", models.EventSeverityError, 100*24*time.Hour, false)
	oldOrphan := seed("orphan_detected", models.EventSeverityWarn, 400*24*time.Hour, false)
	oldResolvedOrphan := seed("orphan_detected", models.EventSeverityWarn, 400*24*time.Hour, true)

	deleted, err := r.PruneByRetention(ctx, now, repo.EventRetention{
		Info:  14 * 24 * time.Hour,
		Warn:  90 * 24 * time.Hour,
		Error: 180 * 24 * time.Hour,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(4), deleted)

	assert.False(t, eventExists(t, db, nodeID, staleInfo), "info past its window goes")
	assert.True(t, eventExists(t, db, nodeID, freshInfo))
	assert.False(t, eventExists(t, db, nodeID, staleWarn))
	assert.True(t, eventExists(t, db, nodeID, freshWarn), "warn is kept far longer than info")
	assert.False(t, eventExists(t, db, nodeID, staleError))
	assert.True(t, eventExists(t, db, nodeID, freshError), "error outlives warn")
	assert.True(t, eventExists(t, db, nodeID, oldOrphan),
		"an unresolved orphan is outstanding work, not history; it must survive any age")
	assert.False(t, eventExists(t, db, nodeID, oldResolvedOrphan),
		"once resolved an orphan is ordinary history and ages out")
}

func eventExists(t *testing.T, db *sql.DB, nodeID uuid.UUID, eventID string) bool {
	t.Helper()
	var count int
	err := db.QueryRow(`SELECT count(*) FROM node_events WHERE node_id = $1 AND event_id = $2`,
		nodeID, eventID).Scan(&count)
	require.NoError(t, err)
	return count > 0
}

// The alert rules read the newest event of each state pair (service_down /
// service_up and the rest) as the current state. If retention pruned the
// newer recovery while the older failure survived, the failure would look
// current again and the alert would re-fire weeks after recovery. The
// newest row of each pair stays until the longest tier has passed.
func TestNodeEventRepoPruneKeepsLatestStateEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeEventRepo(db)
	ctx := context.Background()
	now := time.Now().UTC()
	day := 24 * time.Hour

	seed := func(eventType, severity, resourceID, bundleID string, age time.Duration) string {
		id := uuid.NewString()
		metadata := json.RawMessage(`{}`)
		if bundleID != "" {
			metadata = json.RawMessage(`{"bundle_id":"` + bundleID + `"}`)
		}
		_, err := r.Insert(ctx, &models.NodeEvent{
			NodeID:     nodeID,
			EventID:    id,
			EventType:  eventType,
			Severity:   severity,
			ResourceID: resourceID,
			Metadata:   metadata,
			OccurredAt: now.Add(-age),
		})
		require.NoError(t, err)
		_, err = db.ExecContext(ctx,
			`UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
			now.Add(-age), nodeID, id)
		require.NoError(t, err)
		return id
	}

	serviceDown := seed("service_down", models.EventSeverityError, "nginx", "", 30*day)
	serviceUp := seed("service_up", models.EventSeverityInfo, "nginx", "", 20*day)
	supersededUp := seed("service_up", models.EventSeverityInfo, "postfix", "", 25*day)
	laterDown := seed("service_down", models.EventSeverityError, "postfix", "", 22*day)
	renewalFailed := seed("cert_renewal_failed", models.EventSeverityWarn, "", "bundle-1", 40*day)
	renewed := seed("cert_renewed", models.EventSeverityInfo, "", "bundle-1", 20*day)
	runtimeDegraded := seed("runtime_degraded", models.EventSeverityError, "tenant-1", "", 30*day)
	runtimeRecovered := seed("runtime_recovered", models.EventSeverityInfo, "tenant-1", "", 20*day)
	zoneExpiring := seed("dns_zone_expiring", models.EventSeverityError, "example.com", "", 30*day)
	zoneOK := seed("dns_zone_ok", models.EventSeverityInfo, "example.com", "", 20*day)
	ancientUp := seed("service_up", models.EventSeverityInfo, "dovecot", "", 200*day)

	deleted, err := r.PruneByRetention(ctx, now, repo.EventRetention{
		Info:  14 * day,
		Warn:  90 * day,
		Error: 180 * day,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted)

	for name, id := range map[string]string{
		"service_up after service_down":     serviceUp,
		"service_down inside its tier":      serviceDown,
		"service_down after service_up":     laterDown,
		"cert_renewed after a failure":      renewed,
		"cert_renewal_failed inside tier":   renewalFailed,
		"runtime_recovered after degraded":  runtimeRecovered,
		"runtime_degraded inside its tier":  runtimeDegraded,
		"dns_zone_ok after expiring":        zoneOK,
		"dns_zone_expiring inside its tier": zoneExpiring,
	} {
		assert.True(t, eventExists(t, db, nodeID, id), name)
	}
	assert.False(t, eventExists(t, db, nodeID, supersededUp),
		"an info row a newer state event replaced ages out with its tier")
	assert.False(t, eventExists(t, db, nodeID, ancientUp),
		"even the newest state row goes once the longest tier has passed")
}

func TestNodeEventRepoPruneKeepsStateOverDelayedOrUnprunedHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	day := 24 * time.Hour
	now := time.Now().UTC()
	for _, tt := range []struct {
		name       string
		failureAge time.Duration
		retention  repo.EventRetention
	}{
		{"delayed failure", 170 * day, repo.EventRetention{Info: 14 * day, Warn: 90 * day, Error: 180 * day}},
		{"error pruning disabled", 210 * day, repo.EventRetention{Info: 14 * day, Warn: 90 * day}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			nodeID, cleanup := createTestNode(t, db)
			defer cleanup()
			r := repo.NewNodeEventRepo(db)
			for _, event := range []struct {
				id, kind, severity string
				occurred, received time.Duration
			}{
				{"0000000000000001", "runtime_degraded", models.EventSeverityError, 210 * day, tt.failureAge},
				{"0000000000000002", "runtime_recovered", models.EventSeverityInfo, 200 * day, 200 * day},
			} {
				_, err := r.Insert(t.Context(), &models.NodeEvent{
					NodeID: nodeID, EventID: event.id, EventType: event.kind, Severity: event.severity,
					ResourceID: "tenant-1", OccurredAt: now.Add(-event.occurred),
				})
				require.NoError(t, err)
				_, err = db.ExecContext(t.Context(),
					`UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
					now.Add(-event.received), nodeID, event.id)
				require.NoError(t, err)
			}
			_, err := r.PruneByRetention(t.Context(), now, tt.retention)
			require.NoError(t, err)
			assert.True(t, eventExists(t, db, nodeID, "0000000000000001"), "failure is still inside its retention policy")
			assert.True(t, eventExists(t, db, nodeID, "0000000000000002"), "recovery must outlive the superseded failure")

			if tt.retention.Error > 0 {
				_, err = r.PruneByRetention(t.Context(), now.Add(11*day), tt.retention)
				require.NoError(t, err)
				assert.False(t, eventExists(t, db, nodeID, "0000000000000001"))
				assert.False(t, eventExists(t, db, nodeID, "0000000000000002"), "state can expire with the last historical row")
			}
		})
	}
}

// PostgreSQL timestamps can tie, including when sub-microsecond event times
// round to the same instant. The outbox sequence must break the tie identically
// in state queries and retention, even if an older event arrives last.
func TestNodeEventStateSequenceBreaksTimestampTies(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	now := time.Now().UTC()
	day := 24 * time.Hour
	for _, tt := range []struct{ failure, recovery, key string }{
		{"service_down", "service_up", "nginx"},
		{"cert_renewal_failed", "cert_renewed", "bundle-1"},
		{"runtime_degraded", "runtime_recovered", "tenant-1"},
		{"dns_zone_expiring", "dns_zone_ok", "example.com"},
	} {
		t.Run(tt.failure, func(t *testing.T) {
			nodeID, cleanup := createTestNode(t, db)
			defer cleanup()
			r := repo.NewNodeEventRepo(db)
			for i, kind := range []string{tt.failure, tt.recovery} {
				id, severity := "0000000000000001", models.EventSeverityError
				if i == 1 {
					id, severity = "0000000000000002", models.EventSeverityInfo
				}
				metadata, err := json.Marshal(map[string]string{"bundle_id": tt.key})
				require.NoError(t, err)
				_, err = r.Insert(t.Context(), &models.NodeEvent{
					NodeID: nodeID, EventID: id, EventType: kind, Severity: severity,
					ResourceID: tt.key, Metadata: metadata, OccurredAt: now.Add(-30 * day),
				})
				require.NoError(t, err)
				_, err = db.ExecContext(t.Context(),
					`UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
					now.Add(-time.Duration(19+i)*day), nodeID, id)
				require.NoError(t, err)
			}
			adapter := alerts.NewEventAdapter(db)
			checkState := func(want string) {
				t.Helper()
				states := make(map[uuid.UUID]string)
				switch tt.failure {
				case "service_down":
					rows, err := adapter.LatestServiceState(t.Context())
					require.NoError(t, err)
					for _, row := range rows {
						states[row.NodeID] = row.EventType
					}
				case "cert_renewal_failed":
					rows, err := adapter.LatestCertRenewalState(t.Context())
					require.NoError(t, err)
					for _, row := range rows {
						states[row.NodeID] = row.EventType
					}
				default:
					rows, err := adapter.LatestResourceState(t.Context(), []string{tt.failure, tt.recovery})
					require.NoError(t, err)
					for _, row := range rows {
						states[row.NodeID] = row.EventType
					}
				}
				assert.Equal(t, want, states[nodeID])
			}
			checkState(tt.recovery)
			_, err := r.PruneByRetention(t.Context(), now, repo.EventRetention{Info: 14 * day, Warn: 90 * day, Error: 180 * day})
			require.NoError(t, err)
			assert.True(t, eventExists(t, db, nodeID, "0000000000000002"))
			checkState(tt.recovery)

			// The next sequence can be a failure as well: this must follow
			// event order, not prefer recovery whenever timestamps tie.
			metadata, err := json.Marshal(map[string]string{"bundle_id": tt.key})
			require.NoError(t, err)
			_, err = r.Insert(t.Context(), &models.NodeEvent{
				NodeID: nodeID, EventID: "0000000000000003", EventType: tt.failure,
				Severity: models.EventSeverityError, ResourceID: tt.key,
				Metadata: metadata, OccurredAt: now.Add(-30 * day),
			})
			require.NoError(t, err)
			checkState(tt.failure)
			_, err = r.PruneByRetention(t.Context(), now, repo.EventRetention{Info: 14 * day, Warn: 90 * day, Error: 180 * day})
			require.NoError(t, err)
			assert.False(t, eventExists(t, db, nodeID, "0000000000000002"), "superseded recovery follows its ordinary tier")
			checkState(tt.failure)
		})
	}
}
