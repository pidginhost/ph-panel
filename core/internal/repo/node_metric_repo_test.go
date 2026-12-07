package repo_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestNodeMetricRepo(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewNodeMetricRepo(db)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)

	t.Run("insert is idempotent for a retried sample", func(t *testing.T) {
		m := &models.NodeMetric{
			NodeID:     nodeID,
			EventID:    uuid.NewString(),
			MetricType: models.MetricTypeMailQueue,
			SampledAt:  base,
			Metadata:   json.RawMessage(`{"queue_total":"3"}`),
		}
		inserted, err := r.Insert(ctx, m)
		require.NoError(t, err)
		assert.True(t, inserted)

		// The agent resends an unacked batch; the same sample must not
		// create a second row.
		inserted, err = r.Insert(ctx, m)
		require.NoError(t, err)
		assert.False(t, inserted)
	})

	t.Run("distinct events at the same timestamp are both stored", func(t *testing.T) {
		when := base.Add(30 * time.Minute)
		metricType := "test_same_timestamp"
		for _, eventID := range []string{uuid.NewString(), uuid.NewString()} {
			inserted, err := r.Insert(ctx, &models.NodeMetric{
				NodeID:     nodeID,
				EventID:    eventID,
				MetricType: metricType,
				MetricKey:  "SAME-QUEUE-ID",
				SampledAt:  when,
				Metadata:   json.RawMessage(`{"queue_name":"active"}`),
			})
			require.NoError(t, err)
			assert.True(t, inserted)
		}

		var count int
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM node_metrics
			WHERE node_id = $1 AND metric_type = $2 AND metric_key = $3 AND sampled_at = $4`,
			nodeID, metricType, "SAME-QUEUE-ID", when).Scan(&count))
		assert.Equal(t, 2, count)
	})

	t.Run("latest returns the newest sample per key", func(t *testing.T) {
		for i, total := range []string{"1", "2", "9"} {
			require.NoError(t, mustInsert(ctx, r, &models.NodeMetric{
				NodeID:     nodeID,
				EventID:    uuid.NewString(),
				MetricType: models.MetricTypeRspamd,
				SampledAt:  base.Add(time.Duration(i) * time.Minute),
				Metadata:   json.RawMessage(`{"scanned":"` + total + `"}`),
			}))
		}

		latest, err := r.ListLatest(ctx, models.MetricTypeRspamd, 100)
		require.NoError(t, err)
		require.Len(t, latest, 1, "host-level samples collapse to one row per node")
		assert.JSONEq(t, `{"scanned":"9"}`, string(latest[0].Metadata))
	})

	t.Run("latest keeps one row per metric key", func(t *testing.T) {
		require.NoError(t, mustInsert(ctx, r, &models.NodeMetric{
			NodeID: nodeID, EventID: uuid.NewString(), MetricType: models.MetricTypeMailQueue,
			SampledAt: base.Add(-time.Millisecond), Metadata: json.RawMessage(`{"queue_total":"2"}`),
		}))
		for _, sample := range []struct {
			key   string
			when  time.Time
			state string
		}{
			{"ABC123", base, "deferred"},
			{"ABC123", base.Add(time.Minute), "active"},
			{"DEF456", base, "deferred"},
		} {
			require.NoError(t, mustInsert(ctx, r, &models.NodeMetric{
				NodeID:     nodeID,
				EventID:    uuid.NewString(),
				MetricType: models.MetricTypeMailQueueMsg,
				MetricKey:  sample.key,
				SampledAt:  sample.when,
				Metadata:   json.RawMessage(`{"queue_name":"` + sample.state + `"}`),
			}))
		}

		latest, err := r.ListLatest(ctx, models.MetricTypeMailQueueMsg, 100)
		require.NoError(t, err)
		require.Len(t, latest, 2, "one row per queue id, not one per sample")
		byKey := map[string]string{}
		for _, m := range latest {
			byKey[m.MetricKey] = string(m.Metadata)
		}
		assert.JSONEq(t, `{"queue_name":"active"}`, byKey["ABC123"])
		assert.JSONEq(t, `{"queue_name":"deferred"}`, byKey["DEF456"])
	})

	t.Run("prune uses server receipt time", func(t *testing.T) {
		oldEventID := uuid.NewString()
		old := &models.NodeMetric{
			NodeID:     nodeID,
			EventID:    oldEventID,
			MetricType: models.MetricTypeMailQueue,
			SampledAt:  base.Add(365 * 24 * time.Hour),
			Metadata:   json.RawMessage(`{"queue_total":"0"}`),
		}
		require.NoError(t, mustInsert(ctx, r, old))
		_, err := db.ExecContext(ctx,
			`UPDATE node_metrics SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
			base.Add(-48*time.Hour), nodeID, oldEventID)
		require.NoError(t, err)

		deleted, err := r.PruneOlderThan(ctx, base.Add(-24*time.Hour))
		require.NoError(t, err)
		assert.GreaterOrEqual(t, deleted, int64(1))

		latest, err := r.ListLatest(ctx, models.MetricTypeMailQueue, 100)
		require.NoError(t, err)
		require.Len(t, latest, 1)
		assert.NotEqual(t, oldEventID, latest[0].EventID,
			"a future agent timestamp must not defeat receipt-time retention")
	})

	t.Run("queue messages only include the latest queue scan", func(t *testing.T) {
		queueType := models.MetricTypeMailQueue
		messageType := models.MetricTypeMailQueueMsg
		firstScan := base.Add(3 * time.Hour)
		secondScan := firstScan.Add(5 * time.Minute)
		firstAggregateID := uuid.NewString()
		oldMessageID := uuid.NewString()
		secondAggregateID := uuid.NewString()
		currentMessageID := uuid.NewString()

		for _, m := range []*models.NodeMetric{
			{
				NodeID: nodeID, EventID: firstAggregateID, MetricType: queueType,
				SampledAt: firstScan, Metadata: json.RawMessage(`{"queue_total":"1"}`),
			},
			{
				NodeID: nodeID, EventID: oldMessageID, MetricType: messageType,
				MetricKey: "GONE", SampledAt: firstScan.Add(time.Millisecond),
				Metadata: json.RawMessage(`{"queue_id":"GONE"}`),
			},
			{
				NodeID: nodeID, EventID: secondAggregateID, MetricType: queueType,
				SampledAt: secondScan, Metadata: json.RawMessage(`{"queue_total":"1"}`),
			},
			{
				NodeID: nodeID, EventID: currentMessageID, MetricType: messageType,
				MetricKey: "HERE", SampledAt: secondScan.Add(time.Millisecond),
				Metadata: json.RawMessage(`{"queue_id":"HERE"}`),
			},
		} {
			require.NoError(t, mustInsert(ctx, r, m))
		}
		// PostgreSQL timestamps are not an ordering primitive: multiple
		// inserts can share a timestamp, and wall-clock corrections can
		// move it backwards. The serial id preserves successful insert
		// order and is the queue-snapshot boundary.
		_, err := db.ExecContext(ctx, `
			UPDATE node_metrics SET received_at = $1
			WHERE node_id = $2 AND event_id = ANY($3)`,
			firstScan, nodeID, pq.Array([]string{
				firstAggregateID, oldMessageID, secondAggregateID, currentMessageID,
			}))
		require.NoError(t, err)

		latest, err := r.ListLatest(ctx, messageType, 100)
		require.NoError(t, err)
		require.Len(t, latest, 1)
		assert.Equal(t, "HERE", latest[0].MetricKey,
			"a message absent from the newest queue scan is no longer current")
	})
}

func mustInsert(ctx context.Context, r *repo.NodeMetricRepo, m *models.NodeMetric) error {
	_, err := r.Insert(ctx, m)
	return err
}
