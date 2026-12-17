package account_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// Interleave a competing request after the handler reads the row but
// before it hears back from the node.
func (f *folderFixture) onNextDial(t *testing.T, fn func()) {
	t.Helper()
	once := sync.OnceFunc(fn)
	f.router = accountRouterWithInstallDialer(t, f.db, func(id uuid.UUID, addr string) (*agentclient.Client, error) {
		once()
		return f.dialer(id, addr)
	})
}

func TestInstallStatusLateFailureKeepsReadyDatabase(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("late"))), "/blog")
	db, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	f.onNextDial(t, func() {
		ok, err := repo.NewInstalledAppRepo(f.db).MarkReady(t.Context(), row.ID, "https://example.test/blog", false)
		require.NoError(t, err)
		require.True(t, ok)
	})
	f.answer(nodeForgot)
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code)
	var got models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &got)
	require.Equal(t, "ready", got.Status)
	require.Equal(t, row.DatabaseID, got.DatabaseID)
	require.False(t, f.droppedDatabase(db.Name))
}

func TestInstallStatusRejectedRollbackKeepsDatabaseForUninstall(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("retry"))), "/blog")
	f.answer(nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true, already: true})
	f.stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Success: false})
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code)
	got := f.stored(t, row.ID)
	require.Equal(t, "failed", got.Status)
	require.True(t, got.WroteNothing)
	require.Equal(t, row.DatabaseID, got.DatabaseID)
	f.stub.setDeleteDatabaseResult(nil)
	require.Equal(t, http.StatusOK, f.uninstall(t, row.ID, "").Code)
	require.Empty(t, f.stub.snapUninstallReqs())
	db, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	require.Nil(t, db)
}

func TestUninstallAppStaleRequestCannotWipeRemovedInstall(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("stale"))), "/blog")
	require.Equal(t, http.StatusOK, doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String()).Code)
	f.onNextDial(t, func() {
		require.NoError(t, repo.NewInstalledAppRepo(f.db).Delete(t.Context(), row.ID))
	})
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, f.stub.snapUninstallReqs())
}

func TestUninstallAppProtectsNestedWordPressAfterMove(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("moved"))), "/blog")
	stored := f.stored(t, row.ID)
	require.NotNil(t, stored.DocumentRoot)
	shop := *stored.DocumentRoot + "/shop"
	f.wordpress(t, uuid.MustParse(f.domainID), "/blog/shop", &shop)
	f.setRoot(t, "sites/new")
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
	require.Empty(t, f.stub.snapUninstallReqs())
}

func TestInstallStatusExpandsDomainCronFolder(t *testing.T) {
	for _, root := range []string{"", "sites/old"} {
		t.Run("root="+root, func(t *testing.T) {
			f := setupFolderFixture(t)
			domain := f.domain(t, models.DomainTypeAddon, root)
			row, _ := f.installOn(t, domain.ID.String(), f.seedApp(t, makeCronManifest(folderSlug("home"))), "")
			account, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), f.accountID)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, doInstallStatus(t, f.router, f.token, domain.ID.String(), row.ID.String()).Code)
			jobs, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			want := root
			if want == "" {
				want = "public_html"
			}
			require.Equal(t, "wp cron event run --due-now --path='"+account.HomeDir+"/"+want+"'", jobs[0].Command)
		})
	}
}

func TestUninstallAppLateFailureRespectsReadyFolder(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("settled"))), "")
	f.subdomain(t, "shop", "public_html/shop")
	f.onNextDial(t, func() {
		ok, err := repo.NewInstalledAppRepo(f.db).MarkReady(t.Context(), row.ID, "https://example.test", false)
		require.NoError(t, err)
		require.True(t, ok)
	})
	f.answer(nodeForgot)
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
	got := f.stored(t, row.ID)
	require.Equal(t, "ready", got.Status)
	require.Equal(t, row.DatabaseID, got.DatabaseID)
}

type cronObserver struct {
	fakeCronJobStore
	beforeCreate func()
}

func (c *cronObserver) Create(ctx context.Context, job *models.CronJob) error {
	c.beforeCreate()
	return c.fakeCronJobStore.Create(ctx, job)
}

func TestInstallStatusCronVisibility(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeCronManifest(folderSlug("visibility"))), "/blog")
	observer := &cronObserver{beforeCreate: func() {
		// Another request must not see ready and uninstall the app before
		// all its scheduled jobs are linked.
		require.Equal(t, "installing", f.stored(t, row.ID).Status)
	}}
	router := accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) { h.WithCronJobs(observer) })
	require.Equal(t, http.StatusOK, doInstallStatus(t, router, f.token, f.domainID, row.ID.String()).Code)
	require.Len(t, observer.jobs, 1)
	require.Equal(t, "ready", f.stored(t, row.ID).Status)
}

func TestInstallStatusFailureNotStoredPreservesDatabase(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("unstored"))), "/blog")
	db, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), "ALTER TABLE installed_apps ADD CONSTRAINT test_failure_store CHECK (id <> '"+row.ID.String()+"' OR status <> 'failed')")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.db.Exec("ALTER TABLE installed_apps DROP CONSTRAINT test_failure_store")
		require.NoError(t, err)
	})
	f.answer(nodeAnswer{found: true, state: agentv1.InstallJobState_FAILED})
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	requireErrorCode(t, rec.Body.Bytes(), "app_install_state_unknown")
	require.False(t, f.droppedDatabase(db.Name))
	require.Equal(t, row.DatabaseID, f.stored(t, row.ID).DatabaseID)
}

func TestUninstallAppWithoutPusher(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	placeAccountOnAgentNode(t, db, accountID)
	f := &folderFixture{router: router, db: db, token: accountToken(t, userID), domainID: mainDomainID(t, db, accountID)}
	row := &models.InstalledApp{AccountID: accountID, DomainID: uuid.MustParse(f.domainID), AppSlug: "blog",
		AppVersion: "1", Status: "installing", AgentJobID: "job"}
	require.NoError(t, repo.NewInstalledAppRepo(db).Create(t.Context(), row))
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "installing", f.stored(t, row.ID).Status)
}

func TestInstallStatusMissingNodePreservesInstall(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("unplaced"))), "/blog")
	_, err := f.db.ExecContext(t.Context(), "UPDATE accounts SET node_id = NULL WHERE id = $1", f.accountID)
	require.NoError(t, err)
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code)
	got := f.stored(t, row.ID)
	require.Equal(t, "unconfirmed", got.Status)
	require.Equal(t, row.DatabaseID, got.DatabaseID)
}
