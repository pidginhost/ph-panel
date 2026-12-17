package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The owner can verify any domain, including names the automatic checks
// never verify. Verifying emits the event that turns the domain's mail on
// once; verifying again changes nothing.
func TestAdminVerifyDomainOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events, audit := setupTestRouterFull(t)
	token := ownerToken(t, ownerID)
	nodeID, cleanupNode := seedFleetNode(t, db, nil)
	t.Cleanup(cleanupNode)
	accountID := seedMigrationAccount(t, db, ownerID, nodeID, "own-"+uuid.NewString()[:8])
	domainID := uuid.New()
	_, err := db.Exec(`INSERT INTO domains (id, account_id, name, type, status, document_root)
		VALUES ($1, $2, $3, 'addon', 'active', 'public_html')`, domainID, accountID, "own-"+uuid.NewString()[:8]+".example")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, domainID) })
	var emitted []service.Event
	events.On(service.EventDomainOwnershipVerified, func(_ context.Context, e service.Event) { emitted = append(emitted, e) })

	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for range 2 {
		rec := post("/domains/" + domainID.String() + "/ownership/verify")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body struct {
			Data models.Domain `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, models.OwnershipViaOwner, body.Data.OwnershipVerifiedVia)
		require.NotNil(t, body.Data.OwnershipVerifiedAt)
	}
	require.Len(t, emitted, 1)
	require.Equal(t, accountID, emitted[0].AccountID)
	require.Equal(t, domainID, emitted[0].Domain.ID)
	audit.Flush()
	var audited int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE resource_type = 'domain' AND resource_id = $1`,
		domainID.String()).Scan(&audited))
	require.Equal(t, 1, audited)

	rec := post("/domains/" + uuid.NewString() + "/ownership/verify")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	rec = post("/domains/not-a-uuid/ownership/verify")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
