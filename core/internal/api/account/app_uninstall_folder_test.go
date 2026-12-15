package account_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// folderFixture is an account on a stub node, for the tests that check
// which folder an uninstall sends to the node.
type folderFixture struct {
	router    *chi.Mux
	db        *sql.DB
	token     string
	accountID uuid.UUID
	domainID  string
	stub      *installAgentStub
	dialer    func(uuid.UUID, string) (*agentclient.Client, error)
}

func setupFolderFixture(t *testing.T) *folderFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, accountID)
	return &folderFixture{
		router: router, db: db, token: accountToken(t, userID), accountID: accountID,
		domainID: mainDomainID(t, db, accountID), stub: stub, dialer: dialer,
	}
}

func (f *folderFixture) seedApp(t *testing.T, m appmanifest.Manifest) string {
	t.Helper()
	seedInstallCatalogEntry(t, f.db, m.Slug, m, true)
	return m.Slug
}

// install installs slug on the main domain at path and returns the row
// and the request the node received.
func (f *folderFixture) install(t *testing.T, slug, path string) (models.InstalledApp, *agentv1.InstallAppRequest) {
	t.Helper()
	before := len(f.stub.snapInstallReqs())
	rec := doInstall(t, f.router, f.token, f.domainID, slug,
		installBody(map[string]string{"site_title": "Folder"}, path, "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)
	reqs := f.stub.snapInstallReqs()
	require.Len(t, reqs, before+1)
	return row, reqs[len(reqs)-1]
}

func (f *folderFixture) setRoot(t *testing.T, root string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"document_root": root})
	require.NoError(t, err)
	rec := doJSON(t, f.router, f.token, http.MethodPatch, "/domains/"+f.domainID+"/document-root", string(body))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func (f *folderFixture) uninstall(t *testing.T, installID uuid.UUID, query string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/domains/" + f.domainID + "/apps/installs/" + installID.String()
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodDelete, target, nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *folderFixture) rowExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	row, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	return row != nil
}

func folderSlug(prefix string) string { return prefix + "-" + uuid.NewString()[:8] }

// An app on a subdomain lives in the subdomain's folder. Its uninstall
// sends that folder to the node, never the parent domain's root.
func TestUninstallAppOnASubdomainClearsItsFolder(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("sub-folder")))
	sub := &models.Subdomain{DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, Prefix: "shop",
		DocumentRoot: "public_html/shop", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))

	rec := doSubdomainInstall(t, f.router, f.token, sub.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Sub"}, "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)
	installs := f.stub.snapInstallReqs()
	require.Len(t, installs, 1)

	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	uninstalls := f.stub.snapUninstallReqs()
	require.Len(t, uninstalls, 1)
	assert.Equal(t, "public_html/shop", uninstalls[0].GetDocumentRoot())
	assert.Equal(t, installs[0].GetDocumentRoot(), uninstalls[0].GetDocumentRoot())
	assert.False(t, uninstalls[0].GetRemoveRoot(), "a subdomain's folder is cleared, not removed")
}

// A subdomain whose row cannot be read stops the uninstall before the node
// is asked anything.
func TestUninstallAppOnASubdomainThatCannotBeRead(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("sub-gone")))
	sub := &models.Subdomain{DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, Prefix: "gone",
		DocumentRoot: "public_html/gone", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	rec := doSubdomainInstall(t, f.router, f.token, sub.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Gone"}, "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)

	// The uninstall runs on a handler whose subdomain reads fail.
	closed, err := sql.Open("postgres", "postgres://invalid")
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	f.router = accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) { h.UseSubdomainReader(closed) })

	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "subdomain_lookup_failed")
	assert.Empty(t, f.stub.snapUninstallReqs(), "nothing may reach the node")
	assert.True(t, f.rowExists(t, row.ID))
}

// An app on a domain whose folder changed after the install is removed
// from the folder it was installed into, with and without an install path.
func TestUninstallAppAfterTheDomainFolderChanged(t *testing.T) {
	for _, path := range []string{"", "/blog"} {
		t.Run("path="+path, func(t *testing.T) {
			f := setupFolderFixture(t)
			slug := f.seedApp(t, makeNoDBManifest(folderSlug("moved")))
			row, installReq := f.install(t, slug, path)
			f.setRoot(t, "sites/new")

			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			uninstalls := f.stub.snapUninstallReqs()
			require.Len(t, uninstalls, 1)
			assert.Equal(t, installReq.GetDocumentRoot(), uninstalls[0].GetDocumentRoot(),
				"the node gets the folder of the install")
			assert.NotContains(t, uninstalls[0].GetDocumentRoot(), "sites/new")
			assert.Equal(t, path != "", uninstalls[0].GetRemoveRoot())
			assert.False(t, f.rowExists(t, row.ID))
		})
	}
}

// A failed uninstall tried again after the domain's folder changed still
// goes to the folder of the install.
func TestUninstallAppRetriedAfterTheDomainFolderChanged(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("retry")))
	row, installReq := f.install(t, slug, "/shop")

	f.stub.setUninstallErr(errors.New("node unreachable"))
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.True(t, f.rowExists(t, row.ID))

	f.setRoot(t, "sites/elsewhere")
	f.stub.setUninstallErr(nil)
	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	uninstalls := f.stub.snapUninstallReqs()
	require.Len(t, uninstalls, 2)
	for _, req := range uninstalls {
		assert.Equal(t, installReq.GetDocumentRoot(), req.GetDocumentRoot())
	}
}

// When the panel does not know the folder of an install, uninstall refuses:
// nothing reaches the node and nothing changes. Uninstalling with
// keep_files=true then removes the app from the panel, its database and its
// cron jobs included, without touching any folder.
func TestUninstallAppWithAnUnknownFolder(t *testing.T) {
	f := setupFolderFixture(t)
	m := makeCronManifest(folderSlug("unknown"))
	m.Requirements = makeDBManifest(m.Slug).Requirements
	slug := f.seedApp(t, m)
	row, _ := f.install(t, slug, "/app")
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	stored, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.DatabaseID)
	dbID := *stored.DatabaseID
	crons, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	require.NotEmpty(t, crons)

	_, err = f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, row.ID)
	require.NoError(t, err)
	applied := len(f.stub.snapApplyReqs())

	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_unknown")
	assert.Empty(t, f.stub.snapUninstallReqs())
	assert.Len(t, f.stub.snapApplyReqs(), applied, "no database delete either")
	assert.True(t, f.rowExists(t, row.ID))
	dbRow, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), dbID)
	require.NoError(t, err)
	assert.NotNil(t, dbRow)
	kept, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Len(t, kept, len(crons))

	rec = f.uninstall(t, row.ID, "keep_files=true")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, f.stub.snapUninstallReqs(), "keep_files never asks the node to remove files")
	assert.False(t, f.rowExists(t, row.ID))
	dbRow, err = repo.NewDatabaseRepo(f.db).FindByID(t.Context(), dbID)
	require.NoError(t, err)
	assert.Nil(t, dbRow, "the app's own database goes with it")
	var dropped bool
	for _, req := range f.stub.snapApplyReqs()[applied:] {
		if req.GetType() == agentv1.ChangeType_DELETE && req.GetDatabase() != nil {
			dropped = true
		}
	}
	assert.True(t, dropped)
	gone, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Empty(t, gone)
}

// A subdomain's folder cannot change, so a subdomain row without a recorded
// folder uses it. A recorded folder that disagrees with the subdomain's is
// not certain, and the uninstall refuses.
func TestUninstallAppOnASubdomainWithoutARecordedFolder(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("sub-null")))
	sub := &models.Subdomain{DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, Prefix: "blog",
		DocumentRoot: "public_html/blog", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	rec := doSubdomainInstall(t, f.router, f.token, sub.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Blog"}, "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)

	_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = 'public_html/other' WHERE id = $1`, row.ID)
	require.NoError(t, err)
	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_unknown")
	assert.Empty(t, f.stub.snapUninstallReqs())

	_, err = f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, row.ID)
	require.NoError(t, err)
	rec = f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	uninstalls := f.stub.snapUninstallReqs()
	require.Len(t, uninstalls, 1)
	assert.Equal(t, "public_html/blog", uninstalls[0].GetDocumentRoot())
}

// The cron commands rendered when the install ends use the folder of the
// install, also when the domain's folder changed while the node worked.
func TestInstallStatusRendersCronInTheFolderOfTheInstall(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeCronManifest(folderSlug("cron-moved")))
	row, installReq := f.install(t, slug, "/wp")
	f.setRoot(t, "sites/new")

	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	jobs, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, "wp cron event run --due-now --path='"+installReq.GetDocumentRoot()+"'", jobs[0].Command)
	assert.NotContains(t, jobs[0].Command, "sites/new")
}

// An install whose folder is unknown gets no cron jobs: a command in the
// wrong folder could change another site.
func TestInstallStatusSkipsCronWhenTheFolderIsUnknown(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeCronManifest(folderSlug("cron-null")))
	row, _ := f.install(t, slug, "")
	_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, row.ID)
	require.NoError(t, err)

	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var polled models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &polled)
	assert.Equal(t, "ready", polled.Status)
	jobs, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

// The recorded folder stays inside the panel: install, poll and list
// answers do not carry it.
func TestInstalledAppAnswersDoNotShowTheFolder(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("hidden")))
	rec := doInstall(t, f.router, f.token, f.domainID, slug,
		installBody(map[string]string{"site_title": "Hidden"}, "/hidden", "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "document_root")
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)
	var folder sql.NullString
	require.NoError(t, f.db.QueryRowContext(t.Context(),
		`SELECT document_root FROM installed_apps WHERE id = $1`, row.ID).Scan(&folder))
	require.True(t, folder.Valid, "the folder is recorded")
	assert.True(t, strings.HasSuffix(folder.String, "/hidden"), folder.String)

	rec = doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "document_root")
	rec = doJSON(t, f.router, f.token, http.MethodGet, "/domains/"+f.domainID+"/apps", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "document_root")
}
