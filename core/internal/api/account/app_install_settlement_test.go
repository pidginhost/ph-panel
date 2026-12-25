package account_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// Both requests read the installing row. The first poll commits while
// the second request is waiting to end the same install.
func TestInstallStatusConcurrentAbandonment(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("timeout"))), "/blog")
			require.NotNil(t, row.DatabaseID)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, err := f.db.ExecContext(ctx, `UPDATE installed_apps SET agent_job_id = NULL,
				created_at = NOW() - interval '1 day' WHERE id = $1`, row.ID)
			require.NoError(t, err)
			tx, err := f.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var blocker int
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blocker))
			ended, err := repo.NewInstalledAppRepo(tx).EndAbandoned(ctx, row.ID)
			require.NoError(t, err)
			require.True(t, ended)

			req := httptest.NewRequestWithContext(ctx, method, "/domains/"+f.domainID+"/apps/installs/"+row.ID.String(), nil)
			req.Header.Set("Authorization", "Bearer "+f.token)
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.router.ServeHTTP(rec, req)
			}()
			defer func() {
				cancel()
				<-done
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := f.db.QueryRowContext(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit())
			<-done
			requireStatus(t, rec, http.StatusOK)
			if method == http.MethodGet {
				var got models.InstalledApp
				decodeData(t, rec.Body.Bytes(), &got)
				require.Equal(t, "unconfirmed", got.Status)
				require.Equal(t, row.DatabaseID, got.DatabaseID)
			} else {
				require.Nil(t, f.stored(t, row.ID))
				require.Empty(t, f.stub.snapUninstallReqs())
				db, err := repo.NewDatabaseRepo(f.db).FindByID(ctx, *row.DatabaseID)
				require.NoError(t, err)
				require.Nil(t, db)
			}
		})
	}
}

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

// An install that ends before the node is asked to install must leave no
// database behind: it would use up the plan and block the path.
func TestInstallAppGivesBackItsDatabaseWhenItCannotStart(t *testing.T) {
	databases := func(t *testing.T, f *folderFixture) int {
		t.Helper()
		rows, err := repo.NewDatabaseRepo(f.db).ListByAccount(t.Context(), f.accountID)
		require.NoError(t, err)
		return len(rows)
	}
	for _, tt := range []struct {
		name, code string
		fail       func(*testing.T, *folderFixture)
	}{
		{"node refuses the database", "db_provision_rejected", func(_ *testing.T, f *folderFixture) {
			f.stub.createDatabaseResult = &agentv1.ChangeResult{Success: false, Message: "no space"}
		}},
		{"node unreachable for the install", "install_failed", func(t *testing.T, f *folderFixture) {
			var failNext atomic.Bool
			f.stub.createDatabaseHook = func() { failNext.Store(true) }
			f.router = accountRouterWithInstallDialer(t, f.db, func(id uuid.UUID, addr string) (*agentclient.Client, error) {
				if failNext.CompareAndSwap(true, false) {
					return nil, errors.New("connection refused")
				}
				return f.dialer(id, addr)
			})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			before := databases(t, f)
			slug := f.seedApp(t, makeDBManifest(folderSlug("nostart")))
			router := f.router
			tt.fail(t, f)
			rec := doInstall(t, f.router, f.token, f.domainID, slug,
				installBody(map[string]string{"site_title": "Blog"}, "/blog", "small"))
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), tt.code)
			require.Equal(t, before, databases(t, f))

			f.stub.createDatabaseResult, f.stub.createDatabaseHook = nil, nil
			f.router = router
			f.install(t, slug, "/blog")
		})
	}
}

func TestRejectedInstallDatabaseKeepsExistingNodeDatabase(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeDBManifest(folderSlug("collision")))
	// The panel has no row for a database the node already knows.
	f.stub.createDatabaseHook = func() {
		db := f.stub.applyReqs[len(f.stub.applyReqs)-1].GetDatabase()
		f.stub.agentDatabases[db.Name] = &agentv1.Database{Name: db.Name, Engine: db.Engine, Username: "previous_owner"}
	}
	f.stub.createDatabaseResult = &agentv1.ChangeResult{Message: "database already exists"}
	rec := doInstall(t, f.router, f.token, f.domainID, slug,
		installBody(map[string]string{"site_title": "Blog"}, "/blog", "small"))
	require.Equal(t, http.StatusBadGateway, rec.Code)
	requireErrorCode(t, rec.Body.Bytes(), "db_provision_rejected")
	f.stub.mu.Lock()
	defer f.stub.mu.Unlock()
	require.Len(t, f.stub.agentDatabases, 1)
	for _, db := range f.stub.agentDatabases {
		require.Equal(t, "previous_owner", db.Username)
	}
	for _, req := range f.stub.applyReqs {
		require.False(t, req.Type == agentv1.ChangeType_DELETE && req.GetDatabase() != nil)
	}
	rows, err := repo.NewDatabaseRepo(f.db).ListByAccount(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestFailedInstallKeepsDatabaseInUseByAnotherApp(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	other := &models.InstalledApp{AccountID: f.accountID, DomainID: row.DomainID, DatabaseID: &own.ID,
		InstallPath: "/other", AppSlug: "other", AppVersion: "1", Status: "ready"}
	require.NoError(t, repo.NewInstalledAppRepo(f.db).Create(t.Context(), other))
	requireStatus(t, doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String()), http.StatusOK)
	require.False(t, f.droppedDatabase(own.Name))
	require.Equal(t, &own.ID, f.stored(t, other.ID).DatabaseID)
	require.Nil(t, f.stored(t, row.ID).DatabaseID, "a later uninstall must leave the database alone too")
}

func TestRejectedInstallDatabaseCleansUpPartialCreation(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeDBManifest(folderSlug("partial")))
	f.stub.createDatabaseHook = func() {
		db := f.stub.applyReqs[len(f.stub.applyReqs)-1].GetDatabase()
		f.stub.agentDatabases[db.Name] = db
	}
	f.stub.createDatabaseResult = &agentv1.ChangeResult{Message: "a later step failed"}
	rec := doInstall(t, f.router, f.token, f.domainID, slug,
		installBody(map[string]string{"site_title": "Blog"}, "/blog", "small"))
	requireStatus(t, rec, http.StatusBadGateway)
	f.stub.mu.Lock()
	defer f.stub.mu.Unlock()
	require.Empty(t, f.stub.agentDatabases)
	rows, err := repo.NewDatabaseRepo(f.db).ListByAccount(t.Context(), f.accountID)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestUninstallFailedInstallKeepsDatabaseInUseByAnotherApp(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	other := &models.InstalledApp{AccountID: f.accountID, DomainID: row.DomainID, DatabaseID: &own.ID,
		InstallPath: "/other", AppSlug: "other", AppVersion: "1", Status: "ready"}
	require.NoError(t, repo.NewInstalledAppRepo(f.db).Create(t.Context(), other))
	requireStatus(t, f.uninstall(t, row.ID, ""), http.StatusOK)
	require.False(t, f.droppedDatabase(own.Name))
	require.Equal(t, &own.ID, f.stored(t, other.ID).DatabaseID)
}

func TestFailedInstallKeepsReleasedDatabase(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	// Cleanup can race with a previous release of the database to the
	// account. A stale install reference no longer proves ownership.
	_, err := f.db.ExecContext(t.Context(), "UPDATE databases SET domain_id=NULL, install_path='' WHERE id=$1", own.ID)
	require.NoError(t, err)
	requireStatus(t, f.uninstall(t, row.ID, ""), http.StatusOK)
	require.False(t, f.droppedDatabase(own.Name))
	require.True(t, f.databaseExists(t, own.ID))
}

func TestFailedInstallConfirmsDatabaseGoneAfterDeleteError(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	f.stub.deleteDatabaseHook = func() { delete(f.stub.agentDatabases, own.Name) }
	f.stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Message: "database no longer exists"})
	requireStatus(t, doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String()), http.StatusOK)
	require.True(t, f.droppedDatabase(own.Name))
	require.False(t, f.databaseExists(t, own.ID))
}
