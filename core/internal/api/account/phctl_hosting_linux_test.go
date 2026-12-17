//go:build phctl_integration

package account

import (
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/stretchr/testify/require"
)

func hostingPlan(t *testing.T, _ *sql.DB, _ *models.Node) (*uuid.UUID, []string) {
	t.Helper()
	return nil, []string{models.StaticSitesCapability}
}

func hostingSite(t *testing.T, db *sql.DB, _ *models.Account, _ *models.User, d *models.Domain) func() error {
	t.Helper()
	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{DomainID: d.ID, SPAMode: models.StaticSPAModeAuto}))
	return func() error { return os.WriteFile("/tmp/push", []byte(d.Name), 0600) }
}
