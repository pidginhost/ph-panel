package account_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountBackupsListIsPlanGated(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	req := httptest.NewRequest("GET", "/backups", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code, rec.Body.String())

	var disabled struct {
		Enabled bool  `json:"enabled"`
		Backups []any `json:"backups"`
	}
	require.NoError(t, json.Unmarshal(responseData(t, rec.Body.Bytes()), &disabled))
	assert.False(t, disabled.Enabled)
	assert.Empty(t, disabled.Backups)

	plan := &models.Plan{
		Name:         "Self restore " + uuid.NewString()[:8],
		AppsEnabled:  []string{models.PlanFeatureBackupSelfRestore},
		DiskSpaceMB:  1024,
		BandwidthMB:  1024,
		MaxDomains:   1,
		MaxDatabases: 1,
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	account.PlanID = &plan.ID
	require.NoError(t, repo.NewAccountRepo(db).Update(t.Context(), account))

	node := &models.Node{
		Name:        "backup-self-" + uuid.NewString()[:8],
		Hostname:    "backup-self-" + uuid.NewString()[:8] + ".test",
		IPAddress:   "10.10.0.1",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	finished := time.Now().UTC()
	backup := &models.Backup{
		TenantID:         accountID,
		NodeID:           node.ID,
		ResticSnapshotID: "snap-self-restore",
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		FinishedAt:       &finished,
	}
	require.NoError(t, repo.NewBackupRepo(db).Insert(t.Context(), backup))

	req = httptest.NewRequest("GET", "/backups", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code, rec.Body.String())

	var enabled struct {
		Enabled bool `json:"enabled"`
		Backups []struct {
			ID string `json:"id"`
		} `json:"backups"`
	}
	require.NoError(t, json.Unmarshal(responseData(t, rec.Body.Bytes()), &enabled))
	assert.True(t, enabled.Enabled)
	require.Len(t, enabled.Backups, 1)
	assert.Equal(t, backup.ID.String(), enabled.Backups[0].ID)
}

func responseData(t *testing.T, body []byte) []byte {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope))
	return envelope.Data
}
