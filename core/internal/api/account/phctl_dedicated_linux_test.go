//go:build phctl_integration

package account

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func staticPlan(t *testing.T, db *sql.DB, owner *models.User) *models.Plan {
	t.Helper()
	p := &models.Plan{Name: "Static", Kind: models.KindStatic, MaxDomains: 1, DiskSpaceMB: 512, BandwidthMB: 1024, CreatedBy: &owner.ID}
	if os.Getenv("PHCTL_TEST_LARGE") == "1" {
		p.DiskSpaceMB = 4096
	}
	if os.Getenv("PHCTL_TEST_MANAGED") == "1" {
		p.DiskSpaceMB = 1024
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), p))
	return p
}

func dedicatedPlan(plan *models.Plan, node *models.Node) (*uuid.UUID, []string) {
	node.NodeType = models.NodeTypeStatic
	return &plan.ID, []string{models.StaticSitesCapability, models.StaticProfileCapability}
}

func dedicatedSite(t *testing.T, db *sql.DB, acct *models.Account, d *models.Domain) {
	t.Helper()
	require.Equal(t, "static", acct.RuntimeName)
	require.Nil(t, acct.DbClusterID)
	names := staticsite.NewService(db, nil, service.NewLimitChecker(db), nil, nil, time.Minute)
	require.NoError(t, names.AddName(t.Context(), d, "www."+d.Name))
}
