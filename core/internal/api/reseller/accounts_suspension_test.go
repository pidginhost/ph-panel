package reseller_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestResellerStatusEditClaimsBandwidthSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	user := &models.User{Username: "suspend-" + uuid.NewString()[:8], Email: uuid.NewString() + "@example.com",
		PasswordHash: "x", Role: models.RoleAccount, Status: models.StatusSuspended}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), user))
	var nodeID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT id FROM nodes ORDER BY created_at DESC LIMIT 1`).Scan(&nodeID))
	account := &models.Account{UserID: user.ID, ResellerID: ownerID, NodeID: &nodeID, Status: models.StatusSuspended}
	require.NoError(t, repo.NewAccountRepo(db).Create(t.Context(), account))
	t.Cleanup(func() {
		// t.Context is canceled before cleanups run.
		require.NoError(t, repo.NewAccountRepo(db).HardDelete(context.Background(), account.ID))
		require.NoError(t, repo.NewUserRepo(db).HardDelete(context.Background(), user.ID))
	})
	_, err := db.Exec(`UPDATE accounts SET suspension_reason='bandwidth' WHERE id=$1`, account.ID)
	require.NoError(t, err)
	req := httptest.NewRequest("PUT", "/accounts/"+account.ID.String(), bytes.NewBufferString(`{"status":"suspended"}`))
	req.Header.Set("Authorization", "Bearer "+makeToken(t, ownerID, models.RoleOwner))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	current, err := repo.NewAccountRepo(db).FindByID(t.Context(), account.ID)
	require.NoError(t, err)
	require.Empty(t, current.SuspensionReason, "the reseller owns an explicit suspension even when the status is unchanged")
	writer := service.NewBandwidthEnforcingUsageWriter(db, nil, nil)
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, account.ID, 0))
	current, err = repo.NewAccountRepo(db).FindByID(t.Context(), account.ID)
	require.NoError(t, err)
	require.Equal(t, models.StatusSuspended, current.Status)
}
