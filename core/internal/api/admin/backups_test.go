package admin_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestListBackupEventsReturnsOnlyBackupResourceEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	catalogID := uuid.NewString()
	events := repo.NewNodeEventRepo(db)
	require.NoError(t, seedBackupEvent(t, events, nodeID, "backup-progress-1", "backup_progress", catalogID, "Dump started", 3*time.Minute))
	require.NoError(t, seedBackupEvent(t, events, nodeID, "restore-progress-1", "restore_progress", "snap-1", "Restore started", 2*time.Minute))
	require.NoError(t, seedNonBackupEvent(t, events, nodeID, "tenant-usage-1"))

	req := httptest.NewRequest("GET", "/backups/events?limit=10", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code, w.Body.String())
	var resp struct {
		Events []struct {
			EventID      string `json:"event_id"`
			EventType    string `json:"event_type"`
			ResourceType string `json:"resource_type"`
			ResourceID   string `json:"resource_id"`
		} `json:"events"`
		Total int `json:"total"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 2, resp.Total)
	require.Len(t, resp.Events, 2)
	assert.Equal(t, "restore-progress-1", resp.Events[0].EventID, "newest backup event must appear first")
	for _, event := range resp.Events {
		assert.Equal(t, "backup", event.ResourceType)
	}
}

func TestListBackupEventsFiltersByBackupID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	events := repo.NewNodeEventRepo(db)
	require.NoError(t, seedBackupEvent(t, events, nodeID, "backup-a", "backup_progress", "catalog-a", "A", time.Minute))
	require.NoError(t, seedBackupEvent(t, events, nodeID, "backup-b", "backup_progress", "catalog-b", "B", 30*time.Second))

	req := httptest.NewRequest("GET", "/backups/events?backup_id=catalog-a", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code, w.Body.String())
	var resp struct {
		Events []struct {
			EventID    string `json:"event_id"`
			ResourceID string `json:"resource_id"`
		} `json:"events"`
		Total int `json:"total"`
	}
	decodeData(t, w.Body.Bytes(), &resp)
	assert.Equal(t, 1, resp.Total)
	require.Len(t, resp.Events, 1)
	assert.Equal(t, "backup-a", resp.Events[0].EventID)
	assert.Equal(t, "catalog-a", resp.Events[0].ResourceID)
}

func seedBackupEvent(t *testing.T, events *repo.NodeEventRepo, nodeID uuid.UUID, eventID, eventType, resourceID, message string, ago time.Duration) error {
	t.Helper()
	ok, err := events.Insert(t.Context(), &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      eventID,
		EventType:    eventType,
		Severity:     models.EventSeverityInfo,
		ResourceType: "backup",
		ResourceID:   resourceID,
		Message:      message,
		Metadata:     []byte(`{"step":"dump","status":"started"}`),
		OccurredAt:   time.Now().Add(-ago).UTC(),
	})
	if err != nil {
		return err
	}
	if !ok {
		t.Fatalf("seed event %s was not inserted", eventID)
	}
	db, err := openBackdoorDB(t)
	if err != nil {
		return err
	}
	_, err = db.Exec(
		`UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`,
		time.Now().Add(-ago).UTC(), nodeID, eventID)
	return err
}

func seedNonBackupEvent(t *testing.T, events *repo.NodeEventRepo, nodeID uuid.UUID, eventID string) error {
	t.Helper()
	_, err := events.Insert(t.Context(), &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      eventID,
		EventType:    "tenant_usage",
		Severity:     models.EventSeverityInfo,
		ResourceType: "tenant",
		ResourceID:   uuid.NewString(),
		Message:      "usage",
		Metadata:     []byte(`{}`),
		OccurredAt:   time.Now().UTC(),
	})
	return err
}
