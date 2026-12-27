//go:build phctl_integration

package account

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func hostingPlan(*models.Plan, *models.Node) (*uuid.UUID, []string) {
	return nil, []string{models.StaticSitesCapability}
}

func hostingSite(t *testing.T, db *sql.DB, _ *models.Account, d *models.Domain) {
	t.Helper()
	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{DomainID: d.ID, SPAMode: models.StaticSPAModeAuto}))
}
