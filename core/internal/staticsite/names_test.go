package staticsite_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestCanonicalAliasAcrossFirstPublish(t *testing.T) {
	f := setupSitesForKind(t, models.KindStatic)
	ctx, pushed := service.SynchronousAgentPushes(t.Context())
	domains, err := repo.NewDomainRepo(f.db).ListByAccount(ctx, f.account.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	d := &domains[0]
	alias := "www." + d.Name
	require.NoError(t, f.svc.AddName(ctx, d, alias))
	require.NoError(t, f.svc.SetCanonical(ctx, d, alias))

	check := func(canonical, release string) {
		t.Helper()
		require.NoError(t, pushed())
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		got := f.node.pushed[d.Name]
		require.Equal(t, []string{alias}, got.GetAliases())
		require.Equal(t, canonical, got.GetCanonicalName())
		site := got.GetStaticSite()
		require.Equal(t, d.Name, site.GetSite())
		require.Equal(t, release == "", site.GetPlaceholder())
		require.Equal(t, release, site.GetReleaseId())
	}
	check(alias, "")

	f.start(t)
	deploy := f.finish(t, d)
	f.waitState(t, deploy.ID, models.StaticDeployActive)
	check(alias, deploy.ID.String())

	require.NoError(t, f.svc.SetCanonical(ctx, d, ""))
	check("", deploy.ID.String())
}
