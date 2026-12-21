//go:build phctl_integration

package account

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func dedicatedPlan(t *testing.T, db *sql.DB, node *models.Node) (*uuid.UUID, []string) {
	t.Helper()
	node.NodeType = models.NodeTypeStatic
	p := &models.Plan{Name: "Static", Kind: models.KindStatic, MaxDomains: 1, DiskSpaceMB: 512}
	if os.Getenv("PHCTL_TEST_LARGE") == "1" {
		p.DiskSpaceMB = 4096
	}
	if os.Getenv("PHCTL_TEST_MANAGED") == "1" {
		p.DiskSpaceMB = 1024
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), p))
	return &p.ID, []string{models.StaticSitesCapability, models.StaticProfileCapability}
}

func dedicatedSite(t *testing.T, db *sql.DB, acct *models.Account, user *models.User, d *models.Domain) func() error {
	t.Helper()
	ctx := t.Context()
	require.Equal(t, "static", acct.RuntimeName)
	require.Nil(t, acct.DbClusterID)
	names := staticsite.NewService(db, nil, service.NewLimitChecker(db), nil, nil, time.Minute)
	require.NoError(t, names.AddName(ctx, d, "www."+d.Name))
	// Exchange the panel's real tenant protobuf over the fixture directory.
	// Only the control-plane transport is replaced.
	push := func(path string) error {
		req, err := service.NewAgentPushHooks(nil, db, nil, nil).TenantCreateRequest(ctx, acct.ID, acct, user.Username, d)
		if err != nil {
			return err
		}
		b, err := proto.Marshal(req.GetTenant())
		if err != nil {
			return err
		}
		if err = os.WriteFile(path+".new", b, 0600); err != nil {
			return err
		}
		return os.Rename(path+".new", path)
	}

	require.NoError(t, push("/tmp/initial-"+user.Username))
	return func() error { return push("/tmp/push-" + user.Username) }
}
