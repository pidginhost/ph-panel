package account_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	return f.installOn(t, f.domainID, slug, path)
}

func (f *folderFixture) installOn(t *testing.T, domainID, slug, path string) (models.InstalledApp, *agentv1.InstallAppRequest) {
	t.Helper()
	before := len(f.stub.snapInstallReqs())
	rec := doInstall(t, f.router, f.token, domainID, slug,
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
	return f.uninstallOn(t, f.domainID, installID, query)
}

func (f *folderFixture) uninstallOn(t *testing.T, domainID string, installID uuid.UUID, query string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/domains/" + domainID + "/apps/installs/" + installID.String()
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

// domain adds a site of the account with its folder, beside the main domain.
func (f *folderFixture) domain(t *testing.T, domainType, root string) *models.Domain {
	t.Helper()
	d := &models.Domain{AccountID: f.accountID, Name: uuid.NewString()[:8] + ".example.test", Type: domainType,
		DocumentRoot: root, Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d
}

func (f *folderFixture) subdomain(t *testing.T, prefix, root string) *models.Subdomain {
	t.Helper()
	s := &models.Subdomain{DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, Prefix: prefix,
		DocumentRoot: root, Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), s))
	return s
}

func (f *folderFixture) installOnSubdomain(t *testing.T, sub *models.Subdomain, slug string) models.InstalledApp {
	t.Helper()
	rec := doSubdomainInstall(t, f.router, f.token, sub.ID.String(), slug,
		subdomainInstallBody(map[string]string{"site_title": "Sub"}, "small"))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)
	return row
}

// wordpress records a WordPress install the way its installer does: a
// database row linked to the domain and the install path, with the folder,
// or nil for one the panel does not know.
func (f *folderFixture) wordpress(t *testing.T, domainID uuid.UUID, path string, folder *string) {
	t.Helper()
	name := "wp_" + uuid.NewString()[:8]
	require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{AccountID: f.accountID,
		DomainID: &domainID, InstallPath: path, DocumentRoot: folder, Name: name, Engine: "mariadb", Username: name}))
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

// An uninstall empties or removes a whole folder, so it is refused when
// another site or app of the account is in that folder, or may be. Nothing
// reaches the node and nothing changes; the app can still leave the panel
// with its files kept.
func TestUninstallAppInAFolderOthersUse(t *testing.T) {
	type target struct {
		domainID string
		row      models.InstalledApp
	}
	onMain := func(f *folderFixture, row models.InstalledApp) target { return target{f.domainID, row} }
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, f *folderFixture, slug string) target
		shared  bool
	}{
		{"main site, another domain inside it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.domain(t, models.DomainTypeAddon, "public_html/addon.example.test")
			return onMain(f, row)
		}, true},
		{"main site, a subdomain inside it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.subdomain(t, "blog", "public_html/blog")
			return onMain(f, row)
		}, true},
		{"main site, another app on a path", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.install(t, slug, "/blog")
			return onMain(f, row)
		}, true},
		{"main site, WordPress on a path", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.wordpress(t, uuid.MustParse(f.domainID), "/wp", new("public_html/wp"))
			return onMain(f, row)
		}, true},
		{"path, a WordPress of a moved domain in that folder", func(t *testing.T, f *folderFixture, slug string) target {
			other := f.domain(t, models.DomainTypeAddon, "sites/moved")
			f.wordpress(t, other.ID, "", new("public_html/shop"))
			row, _ := f.install(t, slug, "/shop")
			return onMain(f, row)
		}, true},
		{"path, a WordPress whose folder is unknown", func(t *testing.T, f *folderFixture, slug string) target {
			other := f.domain(t, models.DomainTypeAddon, "sites/other")
			f.wordpress(t, other.ID, "", nil)
			row, _ := f.install(t, slug, "/shop")
			return onMain(f, row)
		}, true},
		{"main site, the app uses the database of a WordPress there", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.wordpress(t, uuid.MustParse(f.domainID), "/wp", new("public_html/wp"))
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET database_id =
				(SELECT id FROM databases WHERE domain_id = $2 AND install_path = '/wp') WHERE id = $1`, row.ID, f.domainID)
			require.NoError(t, err)
			return onMain(f, row)
		}, true},
		{"main site, another domain in the same folder", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.domain(t, models.DomainTypeAddon, "")
			return onMain(f, row)
		}, true},
		{"path, another domain in that folder", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "/shop")
			f.domain(t, models.DomainTypeAddon, "public_html/shop/")
			return onMain(f, row)
		}, true},
		{"path, the domain itself moved there", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "/shop")
			f.setRoot(t, "public_html/shop")
			return onMain(f, row)
		}, true},
		{"old folder of the domain, its new folder inside", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.setRoot(t, "public_html/new")
			return onMain(f, row)
		}, true},
		{"old folder of the domain, a parked domain still shows it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.domain(t, models.DomainTypeParked, "public_html")
			f.setRoot(t, "sites/new")
			return onMain(f, row)
		}, true},
		{"an app whose folder is unknown", func(t *testing.T, f *folderFixture, slug string) target {
			other := f.domain(t, models.DomainTypeAddon, "sites/other")
			unknown, _ := f.installOn(t, other.ID.String(), slug, "")
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, unknown.ID)
			require.NoError(t, err)
			row, _ := f.install(t, slug, "/shop")
			return onMain(f, row)
		}, true},
		{"deleted subdomain, created again", func(t *testing.T, f *folderFixture, slug string) target {
			sub := f.subdomain(t, "shop", "public_html/shop")
			row := f.installOnSubdomain(t, sub, slug)
			require.NoError(t, repo.NewSubdomainRepo(f.db).Delete(t.Context(), sub.ID))
			f.subdomain(t, "shop", "public_html/shop")
			return onMain(f, row)
		}, true},
		{"deleted domain, its folder in use again", func(t *testing.T, f *folderFixture, slug string) target {
			old := f.domain(t, models.DomainTypeAddon, "sites/old")
			row, _ := f.installOn(t, old.ID.String(), slug, "")
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), old.ID))
			f.domain(t, models.DomainTypeAddon, "sites/old")
			return target{old.ID.String(), row}
		}, true},

		{"main site, an app of a deleted domain inside it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			gone := f.domain(t, models.DomainTypeAddon, "public_html/gone")
			f.installOn(t, gone.ID.String(), slug, "")
			f.wordpress(t, gone.ID, "/wp", new("public_html/gone/wp"))
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone.ID))
			return onMain(f, row)
		}, false},
		{"an app of a deleted domain in an unknown folder", func(t *testing.T, f *folderFixture, slug string) target {
			gone := f.domain(t, models.DomainTypeAddon, "sites/gone")
			unknown, _ := f.installOn(t, gone.ID.String(), slug, "")
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, unknown.ID)
			require.NoError(t, err)
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone.ID))
			row, _ := f.install(t, slug, "/shop")
			return onMain(f, row)
		}, false},
		{"main site, an app of a deleted subdomain inside it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			sub := f.subdomain(t, "gone", "public_html/gone")
			f.installOnSubdomain(t, sub, slug)
			require.NoError(t, repo.NewSubdomainRepo(f.db).Delete(t.Context(), sub.ID))
			return onMain(f, row)
		}, true},
		{"main site, an install on a path that wrote nothing", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			nothing, _ := f.install(t, slug, "/blog")
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET wrote_nothing = true, status = 'failed' WHERE id = $1`, nothing.ID)
			require.NoError(t, err)
			return onMain(f, row)
		}, false},
		{"main site, a finished install on a path over files that were there", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			over, _ := f.install(t, slug, "/blog")
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET wrote_nothing = true, status = 'ready' WHERE id = $1`, over.ID)
			require.NoError(t, err)
			return onMain(f, row)
		}, true},
		{"main site, a failed install on a path", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			failed, _ := f.install(t, slug, "/blog")
			_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET status = 'failed' WHERE id = $1`, failed.ID)
			require.NoError(t, err)
			return onMain(f, row)
		}, true},
		{"path, other sites beside it", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "/blog")
			f.domain(t, models.DomainTypeAddon, "public_html/blog2")
			f.subdomain(t, "shop", "public_html/shop")
			f.install(t, slug, "/blog-old")
			f.wordpress(t, uuid.MustParse(f.domainID), "/wp", new("public_html/wp"))
			return onMain(f, row)
		}, false},
		{"another domain inside the main site", func(t *testing.T, f *folderFixture, slug string) target {
			d := f.domain(t, models.DomainTypeAddon, "public_html/addon.example.test")
			row, _ := f.installOn(t, d.ID.String(), slug, "")
			f.install(t, slug, "")
			return target{d.ID.String(), row}
		}, false},
		{"main site, a folder with a longer name", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.domain(t, models.DomainTypeAddon, "public_html2")
			return onMain(f, row)
		}, false},
		{"main site, a parked domain and a redirect of the same site", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			f.domain(t, models.DomainTypeParked, "public_html")
			require.NoError(t, repo.NewDomainRedirectRepo(f.db).Create(t.Context(), &models.DomainRedirect{
				DomainID: uuid.MustParse(f.domainID), AccountID: f.accountID, SourcePath: "/old",
				TargetURL: "https://example.test/new", StatusCode: 301}))
			return onMain(f, row)
		}, false},
		{"main site, the sites inside it are deleted", func(t *testing.T, f *folderFixture, slug string) target {
			row, _ := f.install(t, slug, "")
			d := f.domain(t, models.DomainTypeAddon, "public_html/gone")
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), d.ID))
			s := f.subdomain(t, "gone", "public_html/gone2")
			require.NoError(t, repo.NewSubdomainRepo(f.db).Delete(t.Context(), s.ID))
			return onMain(f, row)
		}, false},
		{"deleted subdomain, its folder free", func(t *testing.T, f *folderFixture, slug string) target {
			sub := f.subdomain(t, "shop", "public_html/shop")
			row := f.installOnSubdomain(t, sub, slug)
			require.NoError(t, repo.NewSubdomainRepo(f.db).Delete(t.Context(), sub.ID))
			return onMain(f, row)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			got := tc.arrange(t, f, f.seedApp(t, makeNoDBManifest(folderSlug("others"))))
			rec := f.uninstallOn(t, got.domainID, got.row.ID, "")
			if !tc.shared {
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Len(t, f.stub.snapUninstallReqs(), 1)
				assert.False(t, f.rowExists(t, got.row.ID))
				return
			}
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
			assert.Empty(t, f.stub.snapUninstallReqs(), "nothing may reach the node")
			assert.True(t, f.rowExists(t, got.row.ID))

			rec = f.uninstallOn(t, got.domainID, got.row.ID, "keep_files=true")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Empty(t, f.stub.snapUninstallReqs())
			assert.False(t, f.rowExists(t, got.row.ID))
		})
	}
}

// Keeping the files drops the app's database, so it is accepted only when
// the panel cannot remove the files itself.
func TestUninstallAppKeepFilesIsRefusedWhenTheFolderIsFree(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeDBManifest(folderSlug("keep-free")))
	row, _ := f.install(t, slug, "/app")
	require.NotNil(t, row.DatabaseID)
	applied := len(f.stub.snapApplyReqs())

	rec := f.uninstall(t, row.ID, "keep_files=true")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_keep_files_not_needed")
	assert.Empty(t, f.stub.snapUninstallReqs())
	assert.Len(t, f.stub.snapApplyReqs(), applied, "the database stays")
	assert.True(t, f.rowExists(t, row.ID))
	dbRow, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	assert.NotNil(t, dbRow)
}

// No site may take the folder between the check and the node's answer: the
// account lock that creates and folder changes take is held over both.
func TestUninstallAppHoldsTheAccountLockWhileTheNodeWorks(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("locked"))), "/app")
	var lockErr error
	f.stub.uninstallHook = func() {
		_, lockErr = f.db.ExecContext(t.Context(), `SELECT 1 FROM accounts WHERE id = $1 FOR NO KEY UPDATE NOWAIT`, f.accountID)
	}
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.ErrorContains(t, lockErr, "could not obtain lock")
}

// The audit entry says which folder was sent to the node, or that the files
// were kept.
func TestUninstallAppAuditRecordsTheFolder(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("audit")))
	removed, installReq := f.install(t, slug, "/gone")
	kept, _ := f.install(t, slug, "/kept")
	require.Equal(t, http.StatusOK, f.uninstall(t, removed.ID, "").Code)
	_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, kept.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, f.uninstall(t, kept.ID, "keep_files=true").Code)
	failed, _ := f.install(t, slug, "/failed")
	f.answer(nodeAnswer{state: agentv1.InstallJobState_FAILED, found: true})
	require.Equal(t, http.StatusOK, f.uninstall(t, failed.ID, "").Code)

	details := func(id uuid.UUID) map[string]string {
		var raw []byte
		require.Eventually(t, func() bool {
			return f.db.QueryRowContext(t.Context(), `SELECT details FROM audit_logs
				WHERE resource_type = 'app_install' AND action = 'delete' AND details->>'install_id' = $1`,
				id.String()).Scan(&raw) == nil
		}, 5*time.Second, 20*time.Millisecond)
		out := map[string]string{}
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	got := details(removed.ID)
	assert.Equal(t, installReq.GetDocumentRoot(), got["document_root"])
	assert.Equal(t, "false", got["keep_files"])
	got = details(kept.ID)
	assert.NotContains(t, got, "document_root", "no folder was sent")
	assert.Equal(t, "true", got["keep_files"])
	got = details(failed.ID)
	assert.NotContains(t, got, "document_root", "no folder was sent")
	assert.Equal(t, "true", got["keep_files"], "the files stayed")
	assert.Equal(t, "failed", got["status"])
}

// The folder is read before the install is marked ready: a failed read
// leaves the install for the next poll, which then adds its cron jobs.
func TestInstallStatusKeepsTheInstallWhenTheFolderCannotBeRead(t *testing.T) {
	f := setupFolderFixture(t)
	sub := f.subdomain(t, "cron", "public_html/cron")
	row := f.installOnSubdomain(t, sub, f.seedApp(t, makeCronManifest(folderSlug("cron-read"))))
	working := f.router
	closed, err := sql.Open("postgres", "postgres://invalid")
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	f.router = accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) { h.UseSubdomainReader(closed) })

	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "subdomain_lookup_failed")
	stored, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	require.Equal(t, "installing", stored.Status)

	rec = doInstallStatus(t, working, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	stored, err = repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Equal(t, "ready", stored.Status)
	jobs, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Len(t, jobs, 1)
}

// The node writes nothing where it finds an earlier install of the app, as
// after an uninstall that kept the files. Those files do not use the
// database created for the new install, so that install has failed.
func TestInstallStatusOverKeptFiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manifest appmanifest.Manifest
		want     string
	}{
		{"own database", makeDBManifest(folderSlug("again-db")), "failed"},
		{"no database", makeNoDBManifest(folderSlug("again")), "ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, tc.manifest), "/app")
			f.stub.mu.Lock()
			f.stub.installStatusAlready = true
			f.stub.mu.Unlock()

			rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			stored, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, stored.Status)
			assert.True(t, stored.WroteNothing)
			assert.Nil(t, stored.DatabaseID, "the unused database is gone")
			assert.Empty(t, f.stub.snapUninstallReqs(), "the earlier files stay")
		})
	}
}

// An install over files of an earlier one wrote nothing. Removing its entry
// must not touch those files, whose site may still work, nor any database
// but the one created for it.
func TestUninstallAppThatWroteNothingRemovesOnlyTheEntry(t *testing.T) {
	for _, polled := range []bool{true, false} {
		t.Run(fmt.Sprintf("polled=%v", polled), func(t *testing.T) {
			f := setupFolderFixture(t)
			slug := f.seedApp(t, makeDBManifest(folderSlug("nothing")))
			name := "kept_" + uuid.NewString()[:8]
			kept := &models.Database{AccountID: f.accountID, Name: name, Engine: "mariadb", Username: name}
			require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), kept))
			row, _ := f.install(t, slug, "/app")
			f.stub.mu.Lock()
			f.stub.installStatusAlready = true
			f.stub.mu.Unlock()
			if polled {
				rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), `"wrote_nothing":true`)
			}

			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Empty(t, f.stub.snapUninstallReqs(), "the earlier files stay")
			assert.False(t, f.rowExists(t, row.ID))
			for _, req := range f.stub.snapApplyReqs() {
				if req.GetType() == agentv1.ChangeType_DELETE && req.GetDatabase() != nil {
					assert.NotEqual(t, name, req.GetDatabase().GetName())
				}
			}
			dbRow, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), kept.ID)
			require.NoError(t, err)
			assert.NotNil(t, dbRow)
		})
	}
}

// The node goes on deleting when the customer closes the page, so the lock
// stays until it has answered.
func TestUninstallAppKeepsTheLockWhenTheRequestIsCancelled(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("closed"))), "/app")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var lockErr error
	f.stub.uninstallHook = func() {
		cancel()
		time.Sleep(300 * time.Millisecond)
		_, lockErr = f.db.ExecContext(t.Context(), `SELECT 1 FROM accounts WHERE id = $1 FOR NO KEY UPDATE NOWAIT`, f.accountID)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/domains/"+f.domainID+"/apps/installs/"+row.ID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	f.router.ServeHTTP(httptest.NewRecorder(), req)
	require.Len(t, f.stub.snapUninstallReqs(), 1)
	require.ErrorContains(t, lockErr, "could not obtain lock")
}

// No query runs outside the transaction while it is open: a second pooled
// connection could wait for creates that wait for the account lock.
func TestUninstallAppNeedsOneConnection(t *testing.T) {
	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeDBManifest(folderSlug("one-conn")))
	removed, _ := f.install(t, slug, "/app")
	kept, _ := f.install(t, slug, "/kept")
	f.db.SetMaxOpenConns(1)
	rec := f.uninstall(t, removed.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, kept.ID)
	require.NoError(t, err)
	rec = f.uninstall(t, kept.ID, "keep_files=true")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// The refusal names the first site or app that is in the way.
func TestUninstallAppRefusalNamesWhatIsInTheWay(t *testing.T) {
	blockedBy := func(t *testing.T, f *folderFixture, row models.InstalledApp) map[string]string {
		t.Helper()
		rec := f.uninstall(t, row.ID, "")
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		var body struct {
			Error string `json:"error"`
			Data  struct {
				BlockedBy map[string]string `json:"blocked_by"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, "app_folder_shared", body.Error)
		return body.Data.BlockedBy
	}
	t.Run("not certain", func(t *testing.T) {
		f := setupFolderFixture(t)
		row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("unnamed"))), "")
		linked := func(name, path string) {
			t.Helper()
			domainID := uuid.MustParse(f.domainID)
			db := &models.Database{AccountID: f.accountID, DomainID: &domainID, InstallPath: path, Name: name, Engine: "mariadb", Username: name}
			require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), db))
			assert.Nil(t, blockedBy(t, f, row), path)
			require.NoError(t, repo.NewDatabaseRepo(f.db).Delete(t.Context(), db.ID))
		}
		linked("app_"+uuid.NewString()[:8], "/left")               // not WordPress
		linked("app_"+uuid.NewString()[:8], "public_html/shop")    // a subdomain's folder
		f.domain(t, models.DomainTypeAddon, "/srv/elsewhere/site") // not in the home
		assert.Nil(t, blockedBy(t, f, row))
	})

	t.Run("WordPress", func(t *testing.T) {
		f := setupFolderFixture(t)
		main, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), uuid.MustParse(f.domainID))
		require.NoError(t, err)
		row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("wp-name"))), "")
		f.wordpress(t, main.ID, "/wp", new("public_html/wp"))
		assert.Equal(t, map[string]string{"kind": "app", "name": main.Name + "/wp", "app": "wordpress"}, blockedBy(t, f, row))
	})

	f := setupFolderFixture(t)
	slug := f.seedApp(t, makeNoDBManifest(folderSlug("names")))
	main, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), uuid.MustParse(f.domainID))
	require.NoError(t, err)
	row, _ := f.install(t, slug, "")

	other, _ := f.install(t, slug, "/blog")
	assert.Equal(t, map[string]string{"kind": "app", "name": main.Name + "/blog", "app": slug}, blockedBy(t, f, row))
	_, err = f.db.ExecContext(t.Context(), `UPDATE installed_apps SET document_root = NULL WHERE id = $1`, other.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"kind": "app_unknown_folder", "name": main.Name + "/blog", "app": slug}, blockedBy(t, f, row))

	_, err = f.db.ExecContext(t.Context(), `DELETE FROM installed_apps WHERE id = $1`, other.ID)
	require.NoError(t, err)
	f.wordpress(t, main.ID, "/wp", nil)
	assert.Equal(t, map[string]string{"kind": "app_unknown_folder", "name": main.Name + "/wp", "app": "wordpress"}, blockedBy(t, f, row))
	_, err = f.db.ExecContext(t.Context(), `DELETE FROM databases WHERE domain_id = $1`, main.ID)
	require.NoError(t, err)

	f.subdomain(t, "shop", "public_html/shop")
	assert.Equal(t, map[string]string{"kind": "site", "name": "shop." + main.Name}, blockedBy(t, f, row))
	addon := f.domain(t, models.DomainTypeAddon, "public_html/addon")
	got := blockedBy(t, f, row)
	assert.Equal(t, "site", got["kind"])
	assert.Contains(t, []string{addon.Name, "shop." + main.Name}, got["name"])
}

// nodeAnswer is what the node says about an install.
type nodeAnswer struct {
	state   agentv1.InstallJobState
	found   bool
	already bool
	err     error
}

// nodeForgot is the answer after a restart of the node: jobs live in memory.
var nodeForgot = nodeAnswer{}

func (f *folderFixture) answer(a nodeAnswer) {
	f.stub.mu.Lock()
	defer f.stub.mu.Unlock()
	f.stub.installStatusState, f.stub.installStatusFound = a.state, a.found
	f.stub.installStatusAlready, f.stub.installStatusErr = a.already, a.err
}

func (f *folderFixture) stored(t *testing.T, id uuid.UUID) *models.InstalledApp {
	t.Helper()
	row, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	return row
}

func (f *folderFixture) droppedDatabase(name string) bool {
	for _, req := range f.stub.snapApplyReqs() {
		if req.GetType() == agentv1.ChangeType_DELETE && req.GetDatabase().GetName() == name {
			return true
		}
	}
	return false
}

// The node is asked to delete files only for an install it has confirmed as
// finished and as having written its files. Any other uninstall removes the
// record and the install's own database and keeps the files.
func TestUninstallAppDeletesFilesOnlyOfAConfirmedInstall(t *testing.T) {
	succeeded := nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true}
	already := nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true, already: true}
	failed := nodeAnswer{state: agentv1.InstallJobState_FAILED, found: true}
	running := nodeAnswer{state: agentv1.InstallJobState_RUNNING, found: true}
	unreachable := nodeAnswer{err: errors.New("node unreachable")}
	for _, tc := range []struct {
		name   string
		set    string // SQL assignments for the stored row
		answer nodeAnswer
		query  string
		code   string // error code; empty for a done uninstall
		status int
		files  string
	}{
		{"ready", "status = 'ready'", nodeForgot, "", "", 200, "wiped"},
		{"ready over files that were there", "status = 'ready', wrote_nothing = true", succeeded, "", "", 200, "kept"},
		{"failed", "status = 'failed'", succeeded, "", "", 200, "kept"},
		{"failed, keep_files", "status = 'failed'", succeeded, "keep_files=true", "", 200, "kept"},
		{"failed, folder unknown", "status = 'failed', document_root = NULL", succeeded, "", "", 200, "kept"},
		{"never confirmed", "status = 'installed'", succeeded, "", "", 200, "kept"},
		{"unconfirmed", "status = 'unconfirmed'", succeeded, "", "", 200, "kept"},
		{"installing, finished", "", succeeded, "", "", 200, "wiped"},
		{"installing, files were there", "", already, "", "", 200, "kept"},
		{"installing, failed", "", failed, "", "", 200, "kept"},
		{"installing, node forgot", "", nodeForgot, "", "", 200, "kept"},
		{"installing, without a job", "agent_job_id = NULL", succeeded, "", "install_in_progress", 409, ""},
		{"installing, without a job, past the limit", "agent_job_id = NULL, created_at = NOW() - interval '1 day'", succeeded, "", "", 200, "kept"},
		{"installing, running", "", running, "", "app_install_in_progress", 409, ""},
		{"installing, running, keep_files", "", running, "keep_files=true", "app_install_in_progress", 409, ""},
		{"installing, node unreachable", "", unreachable, "", "app_install_state_unknown", 502, ""},
		{"installing, node unreachable, keep_files", "", unreachable, "keep_files=true", "app_install_state_unknown", 502, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("state"))), "")
			require.NotNil(t, row.DatabaseID)
			own, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
			require.NoError(t, err)
			if tc.set != "" {
				_, err = f.db.ExecContext(t.Context(), "UPDATE installed_apps SET "+tc.set+" WHERE id = $1", row.ID)
				require.NoError(t, err)
			}
			f.answer(tc.answer)

			rec := f.uninstall(t, row.ID, tc.query)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.code != "" {
				requireErrorCode(t, rec.Body.Bytes(), tc.code)
				assert.Empty(t, f.stub.snapUninstallReqs())
				assert.False(t, f.droppedDatabase(own.Name))
				require.NotNil(t, f.stored(t, row.ID))
				assert.Equal(t, "installing", f.stored(t, row.ID).Status)
				return
			}
			var body map[string]string
			decodeData(t, rec.Body.Bytes(), &body)
			assert.Equal(t, tc.files, body["files"])
			if tc.files == "wiped" {
				assert.Len(t, f.stub.snapUninstallReqs(), 1)
			} else {
				assert.Empty(t, f.stub.snapUninstallReqs(), "the files stay")
			}
			assert.Nil(t, f.stored(t, row.ID))
			assert.True(t, f.droppedDatabase(own.Name), "its own database goes")
			gone, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), own.ID)
			require.NoError(t, err)
			assert.Nil(t, gone)
		})
	}
}

// What the uninstall learned from the node is stored before the next step:
// tried again after a failed database step, with a node that has restarted
// in between, it decides the same.
func TestUninstallAppRetriedAfterTheNodeRestarted(t *testing.T) {
	for _, tc := range []struct {
		name         string
		answer       nodeAnswer
		status       string
		wroteNothing bool
		removals     int // after both tries
	}{
		{"finished", nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true}, "ready", false, 2},
		{"files were there", nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true, already: true}, "failed", true, 0},
		{"failed", nodeAnswer{state: agentv1.InstallJobState_FAILED, found: true}, "failed", false, 0},
		{"forgotten", nodeForgot, "unconfirmed", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("again"))), "/app")
			f.answer(tc.answer)
			f.stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Success: false, Message: "database delete rejected"})
			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "uninstall_incomplete_retry")
			stored := f.stored(t, row.ID)
			require.NotNil(t, stored)
			assert.Equal(t, tc.status, stored.Status)
			assert.Equal(t, tc.wroteNothing, stored.WroteNothing)

			f.answer(nodeForgot)
			f.stub.setDeleteDatabaseResult(nil)
			rec = f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Len(t, f.stub.snapUninstallReqs(), tc.removals)
			assert.Nil(t, f.stored(t, row.ID))
		})
	}
}

// An app without a database, installed over files the panel does not know,
// is ready but wrote nothing: its uninstall keeps those files, whoever asked
// the node first.
func TestUninstallAppOverFilesThePanelDoesNotKnow(t *testing.T) {
	for _, polled := range []bool{true, false} {
		t.Run(fmt.Sprintf("polled=%v", polled), func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeCronManifest(folderSlug("over"))), "")
			f.answer(nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, found: true, already: true})
			if polled {
				rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				stored := f.stored(t, row.ID)
				assert.Equal(t, "ready", stored.Status)
				assert.True(t, stored.WroteNothing)
			}
			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Empty(t, f.stub.snapUninstallReqs())
			assert.Nil(t, f.stored(t, row.ID))
			jobs, err := repo.NewCronJobRepo(f.db).ListByAccount(t.Context(), f.accountID)
			require.NoError(t, err)
			assert.Empty(t, jobs)
		})
	}
}

// An uninstall that finds the install finished and is then refused leaves
// it as the poll would have: ready, with its address and cron jobs.
func TestUninstallAppRefusedAfterItFoundTheInstallFinished(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeCronManifest(folderSlug("finished"))), "")
	f.subdomain(t, "shop", "public_html/shop")
	rec := f.uninstall(t, row.ID, "")
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
	stored := f.stored(t, row.ID)
	assert.Equal(t, "ready", stored.Status)
	assert.NotEmpty(t, stored.URL)
	jobs, err := repo.NewCronJobRepo(f.db).ListByInstalledApp(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Len(t, jobs, 1)
}

// When the outcome cannot be stored, a retry could decide differently, so
// nothing is removed.
func TestUninstallAppStopsWhenTheOutcomeCannotBeStored(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("unstored"))), "/app")
	own, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), fmt.Sprintf(`ALTER TABLE installed_apps ADD CONSTRAINT test_unstored
		CHECK (id <> '%s' OR status = 'installing')`, row.ID))
	require.NoError(t, err)
	defer func() { _, _ = f.db.Exec(`ALTER TABLE installed_apps DROP CONSTRAINT test_unstored`) }()

	for _, a := range []nodeAnswer{{state: agentv1.InstallJobState_FAILED, found: true}, {state: agentv1.InstallJobState_SUCCEEDED, found: true}} {
		f.answer(a)
		rec := f.uninstall(t, row.ID, "")
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		requireErrorCode(t, rec.Body.Bytes(), "app_install_state_unknown")
		assert.Empty(t, f.stub.snapUninstallReqs())
		assert.False(t, f.droppedDatabase(own.Name))
	}
}

// An outcome the node cannot tell never deletes data: the install may have
// succeeded while nobody asked. The poll marks it unconfirmed and leaves its
// database; only the uninstall removes it.
func TestInstallStatusKeepsTheDatabaseOfAnUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer nodeAnswer
		set    string // SQL run with the install id
	}{
		{"node restarted", nodeForgot, ""},
		{"node does not know the job it calls failed", nodeAnswer{state: agentv1.InstallJobState_FAILED}, ""},
		{"node does not know the job it calls finished", nodeAnswer{state: agentv1.InstallJobState_SUCCEEDED, already: true}, ""},
		{"job without a state", nodeAnswer{found: true}, ""},
		{"no job id", nodeForgot, "UPDATE installed_apps SET agent_job_id = NULL, created_at = NOW() - interval '1 day' WHERE id = $1"},
		{"account without a node", nodeForgot, "UPDATE accounts SET node_id = NULL WHERE id = (SELECT account_id FROM installed_apps WHERE id = $1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("unknown"))), "/app")
			require.NotNil(t, row.DatabaseID)
			own, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
			require.NoError(t, err)
			if tc.set != "" {
				_, err = f.db.ExecContext(t.Context(), tc.set, row.ID)
				require.NoError(t, err)
			}
			f.answer(tc.answer)

			for range 2 {
				rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				var polled models.InstalledApp
				decodeData(t, rec.Body.Bytes(), &polled)
				assert.Equal(t, "unconfirmed", polled.Status)
				require.NotNil(t, polled.DatabaseID)
				assert.False(t, polled.WroteNothing)
			}
			assert.False(t, f.droppedDatabase(own.Name))
			kept, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), own.ID)
			require.NoError(t, err)
			require.NotNil(t, kept)

			placeAccountOnAgentNode(t, f.db, f.accountID)
			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Empty(t, f.stub.snapUninstallReqs(), "the files stay")
			assert.True(t, f.droppedDatabase(own.Name))
			assert.Nil(t, f.stored(t, row.ID))
		})
	}
}

// A poll whose answer comes after another request stored the outcome does
// not change it.
func TestInstallStatusUnknownDoesNotReplaceAStoredOutcome(t *testing.T) {
	f := setupFolderFixture(t)
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("late"))), "/app")
	f.answer(nodeForgot)
	f.stub.installStatusHook = func() {
		_, _ = f.db.Exec(`UPDATE installed_apps SET status = 'ready' WHERE id = $1`, row.ID)
	}
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"status":"ready"`)
	assert.Equal(t, "ready", f.stored(t, row.ID).Status)
}

// When another request stores the outcome while the uninstall asks the node,
// the stored one stands and the uninstall decides from it.
func TestUninstallAppDecidesFromAnOutcomeStoredMeanwhile(t *testing.T) {
	for _, a := range []nodeAnswer{nodeForgot, {state: agentv1.InstallJobState_FAILED, found: true}} {
		t.Run(fmt.Sprintf("found=%v", a.found), func(t *testing.T) {
			f := setupFolderFixture(t)
			row, _ := f.install(t, f.seedApp(t, makeNoDBManifest(folderSlug("meanwhile"))), "")
			f.subdomain(t, "shop", "public_html/shop")
			f.answer(a)
			f.stub.installStatusHook = func() {
				_, _ = f.db.Exec(`UPDATE installed_apps SET status = 'ready' WHERE id = $1`, row.ID)
			}
			rec := f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			requireErrorCode(t, rec.Body.Bytes(), "app_folder_shared")
			assert.Equal(t, "ready", f.stored(t, row.ID).Status)
		})
	}
}

// failedInstall installs an app with its own database and has the node say
// that the install failed.
func (f *folderFixture) failedInstall(t *testing.T) (models.InstalledApp, *models.Database) {
	t.Helper()
	row, _ := f.install(t, f.seedApp(t, makeDBManifest(folderSlug("rollback"))), "/app")
	require.NotNil(t, row.DatabaseID)
	own, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), *row.DatabaseID)
	require.NoError(t, err)
	f.answer(nodeAnswer{state: agentv1.InstallJobState_FAILED, found: true})
	return row, own
}

func (f *folderFixture) databaseExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	row, err := repo.NewDatabaseRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	return row != nil
}

// While failed is not stored, the rollback has not begun: an entry that
// later becomes unconfirmed still has its database.
func TestInstallStatusRollbackWaitsForTheStoredFailure(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	_, err := f.db.ExecContext(t.Context(), fmt.Sprintf(`ALTER TABLE installed_apps ADD CONSTRAINT test_rollback
		CHECK (id <> '%s' OR status = 'installing')`, row.ID))
	require.NoError(t, err)
	drop := func() { _, _ = f.db.Exec(`ALTER TABLE installed_apps DROP CONSTRAINT IF EXISTS test_rollback`) }
	defer drop()
	rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	requireErrorCode(t, rec.Body.Bytes(), "app_install_state_unknown")
	assert.False(t, f.droppedDatabase(own.Name))
	assert.True(t, f.databaseExists(t, own.ID))
	assert.Equal(t, "installing", f.stored(t, row.ID).Status)

	drop()
	rec = doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "failed", f.stored(t, row.ID).Status)
	assert.True(t, f.droppedDatabase(own.Name))
	assert.False(t, f.databaseExists(t, own.ID))
}

// A customer who leaves the page does not interrupt the rollback, and failed
// is stored before the node is asked to drop the database.
func TestInstallStatusRollbackOutlivesTheRequest(t *testing.T) {
	f := setupFolderFixture(t)
	row, own := f.failedInstall(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var status string
	f.stub.deleteDatabaseHook = func() {
		cancel()
		_ = f.db.QueryRow(`SELECT status FROM installed_apps WHERE id = $1`, row.ID).Scan(&status)
		time.Sleep(200 * time.Millisecond)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/domains/"+f.domainID+"/apps/installs/"+row.ID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	f.router.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "failed", status, "stored before the drop")
	assert.Equal(t, "failed", f.stored(t, row.ID).Status)
	assert.False(t, f.databaseExists(t, own.ID))
	f.stub.mu.Lock()
	assert.NotContains(t, f.stub.agentDatabases, own.Name)
	f.stub.mu.Unlock()
}

// A rollback that stops after failed is stored leaves the database linked to
// the failed entry, and its uninstall removes it.
func TestInstallStatusInterruptedRollbackIsFinishedByTheUninstall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt func(t *testing.T, f *folderFixture, own *models.Database) (resume func())
		dropped   bool // by the node, before the interruption
	}{
		{"the node does not drop the database", func(_ *testing.T, f *folderFixture, _ *models.Database) func() {
			f.stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Success: false, Message: "database delete rejected"})
			return func() { f.stub.setDeleteDatabaseResult(nil) }
		}, false},
		{"the panel does not delete its record", func(t *testing.T, f *folderFixture, own *models.Database) func() {
			_, err := f.db.ExecContext(t.Context(), `CREATE TABLE test_rollback_blocker (database_id uuid REFERENCES databases(id))`)
			require.NoError(t, err)
			resume := func() { _, _ = f.db.Exec(`DROP TABLE IF EXISTS test_rollback_blocker`) }
			t.Cleanup(resume)
			_, err = f.db.ExecContext(t.Context(), `INSERT INTO test_rollback_blocker VALUES ($1)`, own.ID)
			require.NoError(t, err)
			return resume
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, own := f.failedInstall(t)
			resume := tc.interrupt(t, f, own)
			rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			stored := f.stored(t, row.ID)
			assert.Equal(t, "failed", stored.Status)
			require.NotNil(t, stored.DatabaseID, "the entry still has its database")
			assert.True(t, f.databaseExists(t, own.ID))
			f.stub.mu.Lock()
			_, onNode := f.stub.agentDatabases[own.Name]
			f.stub.mu.Unlock()
			assert.Equal(t, !tc.dropped, onNode)

			resume()
			rec = f.uninstall(t, row.ID, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Nil(t, f.stored(t, row.ID))
			assert.False(t, f.databaseExists(t, own.ID))
			f.stub.mu.Lock()
			assert.NotContains(t, f.stub.agentDatabases, own.Name)
			f.stub.mu.Unlock()
			assert.Empty(t, f.stub.snapUninstallReqs(), "the files stay")
		})
	}
}

// A confirmed failure that comes after another request stored an outcome
// replaces only unconfirmed, and drops the database only then.
func TestInstallStatusFailureAgainstAnOutcomeStoredMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		stored, want string
		dropped      bool
	}{
		{"installing", "failed", true},
		{"unconfirmed", "failed", true},
		{"failed", "failed", false},
		{"ready", "ready", false},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			f := setupFolderFixture(t)
			row, own := f.failedInstall(t)
			f.stub.installStatusHook = func() {
				_, _ = f.db.Exec(`UPDATE installed_apps SET status = $2 WHERE id = $1`, row.ID, tc.stored)
			}
			rec := doInstallStatus(t, f.router, f.token, f.domainID, row.ID.String())
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"status":"`+tc.want+`"`)
			assert.Equal(t, tc.want, f.stored(t, row.ID).Status)
			assert.Equal(t, tc.dropped, f.droppedDatabase(own.Name))
			assert.Equal(t, !tc.dropped, f.databaseExists(t, own.ID))
		})
	}
}
