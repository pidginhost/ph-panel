package admin_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const stageTestPath = "/dns/nameservers/stage"

type stageView struct {
	Stage *models.NSStageJob `json:"stage"`
}

func TestAdminDNSNameserverStage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, audit := setupTestRouterFull(t)
	clear := func() { _, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`) }
	clear()
	t.Cleanup(clear)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type = 'dns_nameserver_stage'`) })
	token := ownerToken(t, ownerID)
	get := func() stageView {
		t.Helper()
		rec := doRequest(t, router, token, http.MethodGet, stageTestPath, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var v stageView
		decodeData(t, rec.Body.Bytes(), &v)
		return v
	}

	require.Nil(t, get().Stage, "no stage yet")
	rec := doRequest(t, router, token, http.MethodPost, stageTestPath, map[string]string{"action": "cancel"})
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	node := createNSNode(t, db, "192.0.2.91", "")
	job := &models.NSStageJob{BaseRevision: 1, Candidates: []uuid.UUID{node.ID},
		Entries: []models.NSStageEntry{{Name: "ns3.fleet.example.test", NodeID: node.ID}}}
	require.NoError(t, repo.CreateNSStageJob(t.Context(), db, job))
	_, err := db.Exec(`UPDATE dns_ns_stage_jobs SET blocked_reason = '1 of 3 zones copied', zones_total = 3, zones_ready = 1 WHERE id = $1`, job.ID)
	require.NoError(t, err)
	v := get()
	require.NotNil(t, v.Stage)
	assert.Equal(t, models.NSStagePhaseStaging, v.Stage.Phase)
	assert.Equal(t, "1 of 3 zones copied", v.Stage.BlockedReason)
	assert.Equal(t, 3, v.Stage.ZonesTotal)
	assert.Equal(t, 1, v.Stage.ZonesReady)

	rec = doRequest(t, router, "", http.MethodPost, stageTestPath, map[string]string{"action": "cancel"})
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "writes require an admin")
	rec = doRequest(t, router, token, http.MethodPost, stageTestPath, map[string]string{"action": "activate"})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, models.NSStagePhaseStaging, get().Stage.Phase)

	for range 2 {
		rec = doRequest(t, router, token, http.MethodPost, stageTestPath, map[string]string{"action": "cancel"})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var after stageView
		decodeData(t, rec.Body.Bytes(), &after)
		assert.Equal(t, models.NSStagePhaseCanceling, after.Stage.Phase)
		require.NotNil(t, after.Stage.CanceledBy)
		assert.Equal(t, ownerID, *after.Stage.CanceledBy)
	}
	audit.Flush()
	var audits int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE resource_type = 'dns_nameserver_stage'
		AND resource_id = $1 AND user_id = $2 AND action = $3`, job.ID.String(), ownerID, models.AuditUpdate).Scan(&audits))
	assert.Equal(t, 1, audits, "the cancellation is audited once, with its actor")

	_, err = db.Exec(`UPDATE dns_ns_stage_jobs SET phase = 'activated', activated_at = NOW(), activated_revision = 2,
		cancel_requested_at = NULL WHERE id = $1`, job.ID)
	require.NoError(t, err)
	rec = doRequest(t, router, token, http.MethodPost, stageTestPath, map[string]string{"action": "cancel"})
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "nameserver_stage_activated")
}
