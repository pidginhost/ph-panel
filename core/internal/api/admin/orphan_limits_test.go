package admin_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAdoptOrphanEnforcesPlanCountLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	for _, tc := range []struct {
		kind, domainType, label string
		limit                   func(*models.Plan)
	}{
		{"domain", "addon", "domain", func(p *models.Plan) { p.MaxDomains = 2 }},
		{"domain", "parked", "parked domain", func(p *models.Plan) { p.MaxParkedDomains = 1 }},
		{"subdomain", "", "subdomain", func(p *models.Plan) { p.MaxSubdomains = 1 }},
	} {
		t.Run(tc.label, func(t *testing.T) {
			fix := seedOrphanFixture(t, db)
			plan := &models.Plan{Name: "adopt-limit-" + uuid.NewString()}
			tc.limit(plan)
			require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
			t.Cleanup(func() {
				fix.Cleanup()
				_, err := db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
				require.NoError(t, err)
			})
			_, err := db.Exec(`UPDATE accounts SET plan_id=$1 WHERE id=$2`, plan.ID, fix.AccountID)
			require.NoError(t, err)
			domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), fix.AccountID)
			require.NoError(t, err)
			require.Len(t, domains, 1)
			for i, want := range []int{http.StatusCreated, http.StatusForbidden} {
				name := "adopt-" + uuid.NewString() + ".test"
				if tc.kind == "subdomain" {
					name = "sub-" + uuid.NewString()[:8] + "." + domains[0].Name
				}
				seedOrphanDetectedEvent(t, db, fix.NodeID, fix.AccountID, tc.kind, name)
				rec := postOrphanAction(t, router, ownerToken(t, ownerID), "adopt", map[string]string{
					"node_id": fix.NodeID.String(), "tenant_id": fix.AccountID.String(),
					"resource_type": tc.kind, "resource_id": name, "domain_type": tc.domainType, "document_root": "/srv/site",
				})
				require.Equal(t, want, rec.Code, rec.Body.String())
				if i == 1 {
					require.Contains(t, rec.Body.String(), tc.label+" limit reached")
					open, err := repo.NewNodeEventRepo(db).HasUnresolvedOrphanDetected(t.Context(), fix.NodeID, fix.AccountID.String(), tc.kind, name)
					require.NoError(t, err)
					require.True(t, open, "refusal must keep the orphan actionable")
					owners, err := repo.NewResourceRefRepo(db).Owners(t.Context(), tc.kind, name)
					require.NoError(t, err)
					require.Empty(t, owners, "refused resource must not be inserted")
				}
			}
		})
	}
}
