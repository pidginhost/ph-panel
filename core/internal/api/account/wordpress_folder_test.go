package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// wpNode is a node that knows which folders of the tenant's home hold a
// WordPress, with the database its wp-config.php names, and answers the way
// the server agent does.
type wpNode struct {
	installAgentStub

	wpMu         sync.Mutex
	home         string
	sites        map[string]string
	installs     []*agentv1.InstallWordPressRequest
	uninstalls   []*agentv1.UninstallWordPressRequest
	updates      []*agentv1.UpdateWordPressRequest
	inventories  []*agentv1.WordPressInventoryRequest
	uninstallErr error
	rejection    string
	onUninstall  func()
	onInstall    func(req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error)
	readErr      error
}

func (n *wpNode) folder(docroot string) string {
	if docroot == "" {
		return "public_html"
	}
	return strings.TrimPrefix(path.Clean(docroot), n.home+"/")
}

// put places a WordPress that uses another database.
func (n *wpNode) put(folder string) { n.putSite(folder, "other_db") }

func (n *wpNode) putSite(folder, db string) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	n.sites[folder] = db
}

func (n *wpNode) drop(folder string) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	delete(n.sites, folder)
}

func (n *wpNode) has(folder string) bool {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	return n.sites[folder] != ""
}

func (n *wpNode) asked() []*agentv1.UninstallWordPressRequest {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	return append([]*agentv1.UninstallWordPressRequest(nil), n.uninstalls...)
}

func (n *wpNode) answerUninstall(err error, rejection string) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	n.uninstallErr, n.rejection = err, rejection
}

func (n *wpNode) hasDatabase(name string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.agentDatabases[name] != nil
}

func (n *wpNode) InstallWordPress(_ context.Context, req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
	n.wpMu.Lock()
	n.installs = append(n.installs, req)
	hook := n.onInstall
	n.wpMu.Unlock()
	if hook != nil {
		return hook(req)
	}
	folder := n.folder(req.GetDocumentRoot())
	if n.has(folder) {
		return &agentv1.InstallWordPressResponse{Success: true, AlreadyInstalled: true}, nil
	}
	n.putSite(folder, req.GetDbName())
	return &agentv1.InstallWordPressResponse{Success: true}, nil
}

func (n *wpNode) UninstallWordPress(_ context.Context, req *agentv1.UninstallWordPressRequest) (*agentv1.UninstallWordPressResponse, error) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	n.uninstalls = append(n.uninstalls, req)
	if n.onUninstall != nil {
		n.onUninstall()
	}
	if n.uninstallErr != nil {
		return nil, n.uninstallErr
	}
	if n.rejection != "" {
		return &agentv1.UninstallWordPressResponse{Message: n.rejection}, nil
	}
	folder := n.folder(req.GetDocumentRoot())
	if n.sites[folder] == "" {
		return &agentv1.UninstallWordPressResponse{Success: true, AlreadyUninstalled: true}, nil
	}
	delete(n.sites, folder)
	return &agentv1.UninstallWordPressResponse{Success: true}, nil
}

func (n *wpNode) UpdateWordPress(_ context.Context, req *agentv1.UpdateWordPressRequest) (*agentv1.UpdateWordPressResponse, error) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	n.updates = append(n.updates, req)
	return &agentv1.UpdateWordPressResponse{Success: true}, nil
}

func (n *wpNode) WordPressInventory(_ context.Context, req *agentv1.WordPressInventoryRequest) (*agentv1.WordPressInventoryResponse, error) {
	n.wpMu.Lock()
	defer n.wpMu.Unlock()
	n.inventories = append(n.inventories, req)
	return &agentv1.WordPressInventoryResponse{Success: true}, nil
}

func (n *wpNode) BackupTenant(context.Context, *agentv1.BackupTenantRequest) (*agentv1.BackupTenantResult, error) {
	return &agentv1.BackupTenantResult{Success: true, SnapshotId: "snap-" + uuid.NewString()[:8]}, nil
}

// wpFiles is the node's file service. Like the real one it reports a
// missing file without a typed code.
type wpFiles struct {
	agentv1.UnimplementedFileServiceServer
	node *wpNode
}

func (f *wpFiles) Stat(_ context.Context, req *agentv1.StatRequest) (*agentv1.StatResponse, error) {
	folder, ok := strings.CutSuffix(req.GetPath(), "/wp-config.php")
	if !ok || !f.node.has(folder) {
		return nil, errors.New("file worker stat failed: exit status 1")
	}
	return &agentv1.StatResponse{Entry: &agentv1.FileEntry{Name: "wp-config.php"}}, nil
}

func (f *wpFiles) Read(req *agentv1.FileReadRequest, stream agentv1.FileService_ReadServer) error {
	f.node.wpMu.Lock()
	defer f.node.wpMu.Unlock()
	if f.node.readErr != nil {
		return f.node.readErr
	}
	folder, ok := strings.CutSuffix(req.GetPath(), "/wp-config.php")
	if !ok || f.node.sites[folder] == "" {
		return errors.New("file worker read failed: exit status 1")
	}
	// Split, as a large file would be.
	config := []byte(`<?php define( 'DB_NAME', "` + f.node.sites[folder] + `" );`)
	for _, part := range [][]byte{config[:30], config[30:]} {
		if err := stream.Send(&agentv1.FileChunk{Data: part}); err != nil {
			return err
		}
	}
	return nil
}

type wpFixture struct {
	*folderFixture
	node *wpNode
}

func setupWPFixture(t *testing.T) *wpFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	node := &wpNode{sites: map[string]string{}}
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT home_dir FROM accounts WHERE id = $1`, accountID).Scan(&node.home))
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, node)
	agentv1.RegisterAppInstallerServiceServer(srv, node)
	agentv1.RegisterFileServiceServer(srv, &wpFiles{node: node})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-done
	})
	dialer := func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///wp-bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
	placeAccountOnAgentNode(t, db, accountID)
	f := &folderFixture{
		db: db, token: accountToken(t, userID), accountID: accountID,
		domainID: mainDomainID(t, db, accountID), stub: &node.installAgentStub, dialer: dialer,
	}
	f.router = accountRouterWithInstallDialer(t, db, dialer)
	return &wpFixture{folderFixture: f, node: node}
}

func (f *wpFixture) wpPath() string { return "/domains/" + f.domainID + "/install/wordpress" }

// installWP installs WordPress on the main domain and returns its database.
func (f *wpFixture) installWP(t *testing.T, installPath string) string {
	t.Helper()
	rec := f.requestInstall(t, installPath)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		DBName string `json:"db_name"`
	}
	decodeData(t, rec.Body.Bytes(), &out)
	require.True(t, f.node.hasDatabase(out.DBName))
	return out.DBName
}

func (f *wpFixture) requestInstall(t *testing.T, installPath string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, f.router, f.token, http.MethodPost, f.wpPath(),
		`{"path":"`+installPath+`","title":"Blog","admin_user":"admin","admin_email":"admin@example.com","admin_password":"correct-horse-battery"}`)
}

func (f *wpFixture) uninstallWP(t *testing.T, installPath, query string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, f.router, f.token, http.MethodDelete, f.wpPath()+query, `{"path":"`+installPath+`"}`)
}

func (f *wpFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func (f *wpFixture) recorded(t *testing.T, db string) bool {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM databases WHERE name = $1`, db).Scan(&n))
	return n == 1
}

func (f *wpFixture) requireKept(t *testing.T, db string) {
	t.Helper()
	assert.True(t, f.node.hasDatabase(db), "the node keeps the database")
	assert.True(t, f.recorded(t, db), "the panel keeps the record")
}

func (f *wpFixture) requireGone(t *testing.T, db string) {
	t.Helper()
	assert.False(t, f.node.hasDatabase(db), "the node dropped the database")
	assert.False(t, f.recorded(t, db), "the panel removed the record")
}

func (f *wpFixture) addSubdomain(t *testing.T, prefix, root string) {
	t.Helper()
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), &models.Subdomain{
		DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, Prefix: prefix,
		DocumentRoot: root, Status: models.DomainStatusActive}))
}

func (f *wpFixture) addDomain(t *testing.T, root string) string {
	t.Helper()
	d := &models.Domain{AccountID: f.accountID, Name: "wp-" + uuid.NewString()[:8] + ".example.com",
		Type: models.DomainTypeAddon, DocumentRoot: root, Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d.ID.String()
}

// The folder of the domain was changed after the install. The uninstall
// removes the WordPress it installed, with its database, and leaves the new
// folder alone, whether it is empty or holds another WordPress.
func TestUninstallWordPressAfterTheDomainFolderChanged(t *testing.T) {
	for _, installPath := range []string{"", "/blog"} {
		for _, other := range []bool{false, true} {
			name := "path=" + installPath + " new folder empty"
			if other {
				name = "path=" + installPath + " another WordPress in the new folder"
			}
			t.Run(name, func(t *testing.T) {
				f := setupWPFixture(t)
				db := f.installWP(t, installPath)
				require.True(t, f.node.has("public_html"+installPath))
				f.setRoot(t, "sites/new")
				if other {
					f.node.put("sites/new" + installPath)
				}

				rec := f.uninstallWP(t, installPath, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Len(t, f.node.asked(), 1)
				assert.Equal(t, f.node.installs[0].GetDocumentRoot(), f.node.asked()[0].GetDocumentRoot(),
					"the node is sent the folder of the install")
				assert.Equal(t, installPath != "", f.node.asked()[0].GetRemoveRoot())
				assert.False(t, f.node.has("public_html"+installPath), "the installed WordPress is removed")
				assert.Equal(t, other, f.node.has("sites/new"+installPath), "the new folder is left alone")
				f.requireGone(t, db)
			})
		}
	}
}

func TestUninstallWordPressFolderChangedBeforeOrBack(t *testing.T) {
	t.Run("changed before the install", func(t *testing.T) {
		f := setupWPFixture(t)
		f.setRoot(t, "sites/before")
		db := f.installWP(t, "/blog")
		rec := f.uninstallWP(t, "/blog", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "sites/before/blog", f.node.asked()[0].GetDocumentRoot())
		f.requireGone(t, db)
	})
	t.Run("changed and changed back", func(t *testing.T) {
		f := setupWPFixture(t)
		f.setRoot(t, "sites/a")
		db := f.installWP(t, "")
		f.setRoot(t, "sites/b")
		f.setRoot(t, "sites/a")
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "sites/a", f.node.asked()[0].GetDocumentRoot())
		f.requireGone(t, db)
	})
}

func TestUninstallWordPressWithAnUnknownFolder(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	f.exec(t, `UPDATE databases SET document_root = NULL WHERE name = $1`, db)

	rec := f.uninstallWP(t, "", "")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_unknown")
	assert.Empty(t, f.node.asked())
	f.requireKept(t, db)

	rec = f.uninstallWP(t, "", "?keep_files=true")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, f.node.asked(), "no file is touched")
	assert.True(t, f.node.has("public_html"))
	f.requireGone(t, db)
}

// The node finds no WordPress in the folder of the install: the site may be
// somewhere else, so its database stays until the customer says otherwise.
func TestUninstallWordPressTheNodeCannotFind(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	f.node.drop("public_html")

	for range 2 {
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "wordpress_files_not_found")
		f.requireKept(t, db)
	}

	// The site is back: keeping the files is no longer the way out.
	f.node.putSite("public_html", db)
	rec := f.uninstallWP(t, "", "?keep_files=true")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	f.requireKept(t, db)
	f.node.drop("public_html")

	rec = f.uninstallWP(t, "", "?keep_files=true")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, f.node.asked(), "the node is asked to remove only this WordPress")
	f.requireGone(t, db)
}

// The folder holds a WordPress, but one that uses another database: it
// replaced the installed one, or the customer put it there.
func TestUninstallWordPressAnotherOneInTheFolder(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	f.node.put("public_html")
	rec := f.uninstallWP(t, "", "")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "wordpress_files_not_found")
	f.requireKept(t, db)

	rec = f.uninstallWP(t, "", "?keep_files=true")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, f.node.asked())
	assert.True(t, f.node.has("public_html"))
	f.requireGone(t, db)
}

// An install the node did not finish, or that found a WordPress already
// there: the entry and its new database go, whatever is in the folder stays.
func TestUninstallWordPressThatWroteNoFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(f *wpFixture)
		code    int
		after   func(f *wpFixture, db string)
		stays   bool
		status  string
	}{
		"already installed before": {func(f *wpFixture) { f.node.put("public_html") }, http.StatusOK, nil, true, "wrote_nothing"},
		"already installed before, now on the new database": {
			func(f *wpFixture) { f.node.put("public_html") }, http.StatusOK,
			func(f *wpFixture, db string) { f.node.putSite("public_html", db) }, true, "wrote_nothing",
		},
		"failed on the node": {func(f *wpFixture) {
			f.node.onInstall = func(*agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
				return &agentv1.InstallWordPressResponse{Message: "extract failed"}, nil
			}
		}, http.StatusBadGateway, nil, false, "failed"},
		"failed after its config was written": {func(f *wpFixture) {
			f.node.onInstall = func(req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
				f.node.putSite("public_html", req.GetDbName())
				return &agentv1.InstallWordPressResponse{Message: "wp core install failed"}, nil
			}
		}, http.StatusBadGateway, nil, true, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupWPFixture(t)
			tc.arrange(f)
			rec := f.requestInstall(t, "")
			require.Equal(t, tc.code, rec.Code, rec.Body.String())
			db := f.node.installs[0].GetDbName()
			if tc.after != nil {
				tc.after(f, db)
			}
			entries := f.status(t)
			require.Len(t, entries, 1)
			assert.Equal(t, tc.status == "wrote_nothing", entries[0].WroteNothing)
			assert.Equal(t, tc.status == "failed", entries[0].Status == "failed")

			// Another site in the folder does not matter when no file is deleted.
			f.addDomain(t, "public_html")
			rec = f.uninstallWP(t, "", "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"files":"kept"`)
			assert.Empty(t, f.node.asked(), "no file is touched")
			assert.Equal(t, tc.stays, f.node.has("public_html"))
			f.requireGone(t, db)
		})
	}
}

// The node's answer to the install was lost, or the install is from before
// answers were stored.
func TestUninstallWordPressWithoutAnAnswerToTheInstall(t *testing.T) {
	t.Run("may still be running", func(t *testing.T) {
		f := setupWPFixture(t)
		f.node.onInstall = func(req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
			f.node.putSite("public_html", req.GetDbName())
			return nil, errors.New("connection lost")
		}
		rec := f.requestInstall(t, "")
		require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		db := f.node.installs[0].GetDbName()
		for _, query := range []string{"", "?keep_files=true"} {
			rec = f.uninstallWP(t, "", query)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "app_install_in_progress")
			assert.Empty(t, f.node.asked())
			f.requireKept(t, db)
		}

		f.exec(t, `UPDATE databases SET created_at = now() - interval '11 minutes' WHERE name = $1`, db)
		rec = f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.False(t, f.node.has("public_html"))
		f.requireGone(t, db)
	})
	t.Run("old install over an earlier WordPress", func(t *testing.T) {
		f := setupWPFixture(t)
		f.node.put("public_html")
		db := f.installWP(t, "")
		f.exec(t, `UPDATE databases SET files_state = NULL, created_at = now() - interval '1 year' WHERE name = $1`, db)
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "wordpress_files_not_found")
		assert.Empty(t, f.node.asked())
		f.requireKept(t, db)
	})
}

// A node that cannot be asked says nothing about the folder.
func TestUninstallWordPressWhenTheFolderCannotBeRead(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	f.node.readErr = status.Error(codes.Unavailable, "node is restarting")
	for _, code := range []string{"wordpress_uninstall_failed", "app_install_state_unknown"} {
		for _, query := range []string{"", "?keep_files=true"} {
			rec := f.uninstallWP(t, "", query)
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), code)
			assert.Empty(t, f.node.asked())
			f.requireKept(t, db)
		}
		// An install from before the node's answers were stored.
		f.exec(t, `UPDATE databases SET files_state = NULL, created_at = now() - interval '1 year' WHERE name = $1`, db)
	}
}

// Keeping the files is refused while the normal uninstall would work.
func TestUninstallWordPressKeepFilesIsOnlyAWayOut(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	rec := f.uninstallWP(t, "", "?keep_files=true")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Empty(t, f.node.asked())
	assert.True(t, f.node.has("public_html"))
	f.requireKept(t, db)
}

// The files were removed and the drop of the database failed. The customer
// tries again: the node now finds nothing, and the uninstall still ends clean.
func TestUninstallWordPressRepeatedAfterAFailedDatabaseDrop(t *testing.T) {
	for name, between := range map[string]func(t *testing.T, f *wpFixture, db string){
		"drop works the second time": func(*testing.T, *wpFixture, string) {},
		"domain folder changed in between": func(t *testing.T, f *wpFixture, _ string) {
			f.setRoot(t, "sites/new")
			f.node.put("sites/new")
		},
		"another WordPress put there in between": func(_ *testing.T, f *wpFixture, _ string) {
			f.node.put("public_html")
		},
		"database already gone from the node": func(_ *testing.T, f *wpFixture, db string) {
			f.stub.mu.Lock()
			defer f.stub.mu.Unlock()
			delete(f.stub.agentDatabases, db)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupWPFixture(t)
			db := f.installWP(t, "")
			f.stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Success: false, Message: "mariadb is down"})

			rec := f.uninstallWP(t, "", "")
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "uninstall_incomplete_retry")
			f.requireKept(t, db)

			f.stub.setDeleteDatabaseResult(nil)
			between(t, f, db)
			rec = f.uninstallWP(t, "", "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			f.requireGone(t, db)
			assert.Equal(t, strings.Contains(name, "folder changed"), f.node.has("sites/new"))
			assert.Equal(t, strings.Contains(name, "another WordPress"), f.node.has("public_html"))
		})
	}
}

func TestUninstallWordPressTheNodeDidNotConfirm(t *testing.T) {
	for name, tc := range map[string]struct {
		err       error
		rejection string
		code      string
	}{
		"failed call":        {err: errors.New("connection lost"), code: "wordpress_uninstall_failed"},
		"reported a failure": {rejection: "remove docroot: directory not empty", code: "wordpress_uninstall_failed_on_agent: remove docroot: directory not empty"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupWPFixture(t)
			db := f.installWP(t, "/blog")
			f.node.answerUninstall(tc.err, tc.rejection)
			rec := f.uninstallWP(t, "/blog", "")
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), tc.code)
			f.requireKept(t, db)

			// The removal may have happened all the same. The panel cannot
			// tell, so the repeat asks instead of dropping the database.
			f.node.answerUninstall(nil, "")
			f.node.drop("public_html/blog")
			rec = f.uninstallWP(t, "/blog", "")
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "wordpress_files_not_found")
			f.requireKept(t, db)
		})
	}
}

// Records that cannot be read stop the uninstall; they are not taken for a
// WordPress the panel does not know.
func TestUninstallWordPressRecordsThatCannotBeRead(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	closed, err := sql.Open("postgres", "postgres://invalid")
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	f.router = accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) { h.UseDatabaseReader(closed) })

	rec := f.uninstallWP(t, "", "")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Empty(t, f.node.asked())
	f.requireKept(t, db)
}

// The node removes WordPress's own files, wp-admin, wp-content and
// wp-includes from the folder. Another live site in that folder, or inside
// one of those three, would lose its files; one beside them would not.
func TestUninstallWordPressInAFolderAnotherSiteUses(t *testing.T) {
	for name, tc := range map[string]struct {
		share   func(t *testing.T, f *wpFixture)
		refused bool
	}{
		"domain on the same folder":         {func(t *testing.T, f *wpFixture) { f.addDomain(t, "public_html") }, true},
		"domain on the same absolute path":  {func(t *testing.T, f *wpFixture) { f.addDomain(t, f.node.home+"/public_html/") }, true},
		"subdomain on the same folder":      {func(t *testing.T, f *wpFixture) { f.addSubdomain(t, "same", "public_html") }, true},
		"subdomain inside wp-content":       {func(t *testing.T, f *wpFixture) { f.addSubdomain(t, "cdn", "public_html/wp-content/uploads") }, true},
		"subdomain in a folder beside them": {func(t *testing.T, f *wpFixture) { f.addSubdomain(t, "shop", "public_html/shop") }, false},
		"installs of a deleted domain": {func(t *testing.T, f *wpFixture) {
			gone := uuid.MustParse(f.addDomain(t, "sites/gone"))
			same, name := "public_html", "wp_"+uuid.NewString()[:8]
			require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{AccountID: f.accountID,
				DomainID: &gone, DocumentRoot: &same, Name: name, Engine: "mariadb", Username: name}))
			f.wordpress(t, gone, "/unknown", nil)
			f.installOn(t, gone.String(), f.seedApp(t, makeNoDBManifest(folderSlug("gone"))), "/app")
			f.exec(t, `UPDATE installed_apps SET document_root = NULL WHERE domain_id = $1`, gone)
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone))
		}, false},
		"folder that only starts the same": {func(t *testing.T, f *wpFixture) { f.addDomain(t, "public_html2") }, false},
		"another install on a path":        {func(t *testing.T, f *wpFixture) { f.installWP(t, "/blog") }, false},
		"another install in an unknown folder": {func(t *testing.T, f *wpFixture) {
			other := f.installWP(t, "/blog")
			f.exec(t, `UPDATE databases SET document_root = NULL WHERE name = $1`, other)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupWPFixture(t)
			db := f.installWP(t, "")
			tc.share(t, f)
			rec := f.uninstallWP(t, "", "")
			if !tc.refused {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				f.requireGone(t, db)
				return
			}
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
			assert.Contains(t, rec.Body.String(), `"blocked_by":{"kind":"`)
			assert.Empty(t, f.node.asked())
			f.requireKept(t, db)

			rec = f.uninstallWP(t, "", "?keep_files=true")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.True(t, f.node.has("public_html"))
			f.requireGone(t, db)
		})
	}
}

// No site may take the folder between the check and the node's answer: the
// account lock that creates and folder changes take is held over both.
func TestUninstallWordPressHoldsTheAccountLockWhileTheNodeWorks(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	// With one connection, a query outside the transaction would wait for it.
	f.db.SetMaxOpenConns(2)
	var lockErr error
	f.node.onUninstall = func() {
		_, lockErr = f.db.ExecContext(t.Context(), `SELECT 1 FROM accounts WHERE id = $1 FOR NO KEY UPDATE NOWAIT`, f.accountID)
	}
	rec := f.uninstallWP(t, "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.ErrorContains(t, lockErr, "could not obtain lock")
	f.requireGone(t, db)
}

// Nothing is queried beside the open transaction: an uninstall gets by with
// a single connection, whatever the node answers.
func TestUninstallWordPressUsesOneConnectionAtATime(t *testing.T) {
	f := setupWPFixture(t)
	f.installWP(t, "/removed")
	missing := f.installWP(t, "/missing")
	f.node.drop("public_html/missing")
	f.db.SetMaxOpenConns(1)
	assert.Equal(t, http.StatusOK, f.uninstallWP(t, "/removed", "").Code)
	assert.Equal(t, http.StatusConflict, f.uninstallWP(t, "/missing", "").Code)
	f.requireKept(t, missing)
	assert.Equal(t, http.StatusOK, f.uninstallWP(t, "/missing", "?keep_files=true").Code)
	f.requireGone(t, missing)
}

// A caller that leaves while the node works does not stop the uninstall.
func TestUninstallWordPressFinishesWithoutItsCaller(t *testing.T) {
	f := setupWPFixture(t)
	db := f.installWP(t, "")
	ctx, leave := context.WithCancel(t.Context())
	f.node.onUninstall = leave
	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, f.wpPath(), strings.NewReader(`{"path":""}`))
	req.Header.Set("Authorization", "Bearer "+f.token)
	f.router.ServeHTTP(httptest.NewRecorder(), req)
	require.Error(t, ctx.Err(), "the node was asked")
	f.requireGone(t, db)
}

// The audit entry says which folder was sent to the node, or that the files
// were kept.
func TestUninstallWordPressAuditRecordsTheFolder(t *testing.T) {
	f := setupWPFixture(t)
	f.installWP(t, "/gone")
	want := f.node.installs[0].GetDocumentRoot()
	kept := f.installWP(t, "/kept")
	require.Equal(t, http.StatusOK, f.uninstallWP(t, "/gone", "").Code)
	f.exec(t, `UPDATE databases SET document_root = NULL WHERE name = $1`, kept)
	require.Equal(t, http.StatusOK, f.uninstallWP(t, "/kept", "?keep_files=true").Code)

	details := func(installPath string) map[string]string {
		var raw []byte
		require.Eventually(t, func() bool {
			return f.db.QueryRowContext(t.Context(), `SELECT details FROM audit_logs
				WHERE resource_type = 'wordpress_install' AND action = 'delete' AND resource_id = $1 AND details->>'path' = $2`,
				f.domainID, installPath).Scan(&raw) == nil
		}, 5*time.Second, 20*time.Millisecond)
		out := map[string]string{}
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	got := details("/gone")
	assert.Equal(t, want, got["document_root"])
	assert.Equal(t, "false", got["keep_files"])
	got = details("/kept")
	assert.NotContains(t, got, "document_root", "no folder was sent")
	assert.Equal(t, "true", got["keep_files"])
}

// A database of an app belongs to the app: the WordPress uninstall refuses
// it, keep_files included, and the page is told not to offer it.
func TestUninstallWordPressRefusesTheDatabaseOfAnApp(t *testing.T) {
	f := setupWPFixture(t)
	slug := f.seedApp(t, makeDBManifest(folderSlug("wp-app")))
	app, installed := f.install(t, slug, "/blog")
	require.NotNil(t, app.DatabaseID)
	var db string
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT name FROM databases WHERE id = $1`, *app.DatabaseID).Scan(&db))
	f.node.put("public_html/blog")
	f.setRoot(t, "sites/new")

	for _, query := range []string{"", "?keep_files=true"} {
		rec := f.uninstallWP(t, "/blog", query)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "wordpress_managed_as_app")
		assert.Empty(t, f.node.asked())
		f.requireKept(t, db)
		assert.True(t, f.rowExists(t, app.ID))
	}

	entries := f.status(t)
	require.Len(t, entries, 1)
	assert.True(t, entries[0].ManagedAsApp)
	assert.True(t, entries[0].Installed, "the app's own folder is read")
	assert.Equal(t, installed.GetDocumentRoot(), f.node.inventories[0].GetDocumentRoot())
}

type wpStatusEntry struct {
	Path         string `json:"path"`
	Installed    bool   `json:"installed"`
	ManagedAsApp bool   `json:"managed_as_app"`
	WroteNothing bool   `json:"wrote_nothing"`
	Status       string `json:"status"`
}

func (f *wpFixture) status(t *testing.T) []wpStatusEntry {
	t.Helper()
	rec := doJSON(t, f.router, f.token, http.MethodGet, f.wpPath(), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "document_root")
	var out struct {
		Installs []wpStatusEntry `json:"installs"`
	}
	decodeData(t, rec.Body.Bytes(), &out)
	return out.Installs
}

// The page shows and updates the WordPress that uninstall would remove. A
// row without a recorded folder keeps using the domain's current one.
func TestWordPressStatusAndUpdateAfterTheDomainFolderChanged(t *testing.T) {
	for _, installPath := range []string{"", "/blog"} {
		t.Run("path="+installPath, func(t *testing.T) {
			f := setupWPFixture(t)
			nodeID := accountNodeID(t, f.db, f.accountID)
			f.exec(t, `INSERT INTO backup_configs (node_id, enabled, repo_url) VALUES ($1, true, 's3:test/' || gen_random_uuid())`, nodeID)
			// Other tests list backups and their events fleet-wide.
			t.Cleanup(func() {
				for _, table := range []string{"backups", "node_events", "backup_configs"} {
					_, err := f.db.ExecContext(context.Background(), `DELETE FROM `+table+` WHERE node_id = $1`, nodeID)
					assert.NoError(t, err)
				}
			})
			keyring, err := crypto.NewKeyring(strings.Repeat("0123456789abcdef", 4), "")
			require.NoError(t, err)
			backups := service.NewBackupService(f.db, nil, nil, repo.NewBackupConfigRepo(f.db, keyring))
			backups.WithDialer(f.dialer)
			f.router = accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) {
				h.WithBackups(repo.NewBackupRepo(f.db), backups)
			})
			db := f.installWP(t, installPath)
			want := f.node.installs[0].GetDocumentRoot()
			f.setRoot(t, "sites/new")

			rec := doJSON(t, f.router, f.token, http.MethodPost, f.wpPath()+"/update", `{"path":"`+installPath+`"}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, f.node.updates, 1)
			assert.Equal(t, want, f.node.updates[0].GetDocumentRoot())

			entries := f.status(t)
			require.Len(t, entries, 1)
			assert.True(t, entries[0].Installed)
			assert.False(t, entries[0].ManagedAsApp)
			require.Len(t, f.node.inventories, 1)
			assert.Equal(t, want, f.node.inventories[0].GetDocumentRoot())

			f.exec(t, `UPDATE databases SET document_root = NULL WHERE name = $1`, db)
			entries = f.status(t)
			assert.False(t, entries[0].Installed, "nothing is in the current folder")
			rec = doJSON(t, f.router, f.token, http.MethodPost, f.wpPath()+"/update", `{"path":"`+installPath+`"}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, "sites/new"+installPath, f.node.updates[1].GetDocumentRoot())
		})
	}
}

// A WordPress without a record, uploaded by hand, is removed from the
// domain's current folder, unless that folder may be another install's.
func TestUninstallWordPressWithoutARecord(t *testing.T) {
	t.Run("current folder", func(t *testing.T) {
		f := setupWPFixture(t)
		f.node.put("public_html/old")
		f.node.put("sites/new/old")
		f.setRoot(t, "sites/new")
		rec := f.uninstallWP(t, "/old", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, f.node.has("public_html/old"), "the one in the earlier folder stays")
		assert.False(t, f.node.has("sites/new/old"))
	})
	t.Run("nothing there", func(t *testing.T) {
		f := setupWPFixture(t)
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"already_uninstalled":true`)
	})
	t.Run("folder of a recorded install", func(t *testing.T) {
		f := setupWPFixture(t)
		db := f.installWP(t, "/blog")
		f.setRoot(t, "public_html/blog")
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Empty(t, f.node.asked())
		assert.True(t, f.node.has("public_html/blog"))
		f.requireKept(t, db)
	})
	t.Run("an install with an unknown folder", func(t *testing.T) {
		f := setupWPFixture(t)
		db := f.installWP(t, "/blog")
		f.exec(t, `UPDATE databases SET document_root = NULL WHERE name = $1`, db)
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
		assert.Empty(t, f.node.asked())
	})
	t.Run("deleted domain", func(t *testing.T) {
		f := setupWPFixture(t)
		f.node.put("public_html")
		f.exec(t, `UPDATE domains SET status = 'deleted' WHERE id = $1`, f.domainID)
		rec := f.uninstallWP(t, "", "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Empty(t, f.node.asked())
	})
}
