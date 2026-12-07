package admin_test

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
)

// Adoption creates a domain and its zone, so it applies the zone name cap.
func TestAdoptOrphanDomainZoneNameLength(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	fix := seedOrphanFixture(t, db)
	defer fix.Cleanup()

	for _, tc := range []struct {
		length int
		status int
		code   string
	}{
		{235, 422, "domain_name_too_long"},
		{234, 201, ""},
	} {
		name := domainnametest.OfLength("adopt-"+uuid.NewString()[:8], tc.length)
		seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, "domain", name)
		req := httptest.NewRequest("POST", "/fleet/orphans/adopt", adoptBody(t, map[string]string{
			"node_id":       fix.NodeID.String(),
			"tenant_id":     fix.AccountID.String(),
			"resource_type": "domain",
			"resource_id":   name,
		}))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, tc.status, rec.Code, "%d characters: %s", tc.length, rec.Body.String())
		if tc.code != "" {
			require.Contains(t, rec.Body.String(), tc.code)
		}
	}
}
