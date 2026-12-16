package account_test

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// removeFiles removes the domain and returns what the panel says of its
// files.
func (f *staticSiteFixture) removeFiles(t *testing.T, id uuid.UUID, query string) string {
	t.Helper()
	rec := f.do(t, http.MethodDelete, "/domains/"+id.String()+query, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var data struct {
		Files string `json:"files"`
	}
	decodeData(t, rec.Body.Bytes(), &data)
	return data.Files
}

func (f *staticSiteFixture) folderQueued(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var one int
	err := f.db.QueryRowContext(t.Context(), `SELECT 1 FROM static_site_removals WHERE domain_id=$1`, id).Scan(&one)
	if err == sql.ErrNoRows {
		return false
	}
	require.NoError(t, err)
	return true
}

// liveSite is a site with a live version that used to serve folder.
func (f *staticSiteFixture) liveSite(t *testing.T, folder string, parked ...models.Domain) models.Domain {
	t.Helper()
	site := f.addDomain(t, models.DomainTypeAddon, folder, nil)
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{DomainID: site.ID, SPAMode: "auto"}))
	f.makeLive(t, site, parked...)
	return site
}

func TestRemoveDomainWithALiveStaticSite(t *testing.T) {
	f := setupStaticSite(t)
	site := f.liveSite(t, "public_html/before")
	name := "kept_" + uuid.NewString()[:8]
	require.NoError(t, repo.NewDatabaseRepo(f.db).Create(t.Context(), &models.Database{
		AccountID: f.accountID, DomainID: &site.ID, Name: name, Engine: models.DbClusterEngineMariaDB,
	}))

	require.Equal(t, "scheduled", f.removeFiles(t, site.ID, ""))
	assert.Nil(t, f.staticRow(t, site.ID))
	assert.True(t, f.folderQueued(t, site.ID))
	assert.Equal(t, []string{"DELETE " + site.Name + " root="}, f.agent.takeCalls())
	assert.Empty(t, f.agent.takeDeleted(), "the folder from before stays, and the versions wait for the node")
	var left int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE name=$1`, name).Scan(&left))
	assert.Equal(t, 1, left, "the database belongs to the folder that stays")
}

func TestRemoveDomainSendsItsParkedDomainsFirst(t *testing.T) {
	f := setupStaticSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, "public_html/before", nil)
	site := f.liveSite(t, "public_html/before", parked)
	require.Equal(t, "shared", f.removeFiles(t, site.ID, ""))
	static := models.StaticDocumentRoot(site.Name)
	assert.Equal(t, []string{
		"UPDATE " + parked.Name + " root=" + static,
		"DELETE " + site.Name + " root=",
	}, f.agent.takeCalls(), "the parked domain keeps the folder and stops naming the site")
	assert.False(t, f.folderQueued(t, site.ID), "a parked domain serves the folder")
	assert.Empty(t, f.agent.takeDeleted())
	assert.Equal(t, static, f.domain(t, parked.ID).DocumentRoot)
}

func TestRemoveDomainKeepsStaticFilesWhenAsked(t *testing.T) {
	f := setupStaticSite(t)
	site := f.liveSite(t, "public_html/before")
	require.Equal(t, "kept", f.removeFiles(t, site.ID, "?keep_files=true"))
	assert.False(t, f.folderQueued(t, site.ID))
	assert.Empty(t, f.agent.takeDeleted())
}

// A domain whose static site never had a version is removed like any other.
func TestRemoveDomainWhoseStaticSiteNeverHadAVersion(t *testing.T) {
	f := setupStaticSite(t)
	site := f.addDomain(t, models.DomainTypeAddon, "public_html/never", nil)
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{DomainID: site.ID, SPAMode: "auto"}))
	require.Equal(t, "wiped", f.removeFiles(t, site.ID, ""))
	assert.False(t, f.folderQueued(t, site.ID))
	assert.Equal(t, []string{"public_html/never"}, f.agent.takeDeleted())
	assert.Equal(t, []string{"DELETE " + site.Name + " root="}, f.agent.takeCalls())
}

// Removing a domain must not take the files of a static site with it: not
// its versions, and not the folder it goes back to when it is turned off.
func TestRemoveDomainSparesTheFoldersOfStaticSites(t *testing.T) {
	f := setupStaticSite(t)
	site := f.liveSite(t, "public_html/before")
	same := f.addDomain(t, models.DomainTypeAddon, "public_html/before", nil)
	require.Equal(t, "shared", f.removeFiles(t, same.ID, ""))
	around := f.addDomain(t, models.DomainTypeAddon, "sites", nil)
	require.Equal(t, "shared", f.removeFiles(t, around.ID, ""))

	// Turned off with its versions kept: nothing serves them now.
	require.Equal(t, http.StatusOK, f.do(t, http.MethodDelete, staticSitePath(site.ID), "").Code)
	dep := f.keptDeploy(t, site)
	within := f.addDomain(t, models.DomainTypeAddon, "sites/"+site.Name, nil)
	require.Equal(t, "shared", f.removeFiles(t, within.ID, ""))
	assert.Empty(t, f.agent.takeDeleted())

	_, err := f.db.Exec(`UPDATE static_deploys SET state='removed' WHERE id=$1`, dep)
	require.NoError(t, err)
	again := f.addDomain(t, models.DomainTypeAddon, "sites/"+site.Name, nil)
	require.Equal(t, "wiped", f.removeFiles(t, again.ID, ""))
}

// keptDeploy stores a deploy whose version the node still has.
func (f *staticSiteFixture) keptDeploy(t *testing.T, site models.Domain) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, f.db.QueryRow(`INSERT INTO static_deploys
		(domain_id, account_id, state, ticket_hash, ticket_expires_at, status_expires_at, source, finish_seq, finished_at)
		VALUES ($1, $2, 'kept', sha256($3), NOW(), NOW(), 'session', nextval('static_deploys_finish_seq'), NOW()) RETURNING id`,
		site.ID, f.accountID, []byte(uuid.NewString())).Scan(&id))
	return id
}

func TestRemoveDomainAfterTurningOffStaticHosting(t *testing.T) {
	f := setupStaticSite(t)
	site := f.liveSite(t, "public_html/before")
	require.Equal(t, http.StatusOK, f.do(t, http.MethodDelete, staticSitePath(site.ID), "").Code)
	f.keptDeploy(t, site)
	assert.Equal(t, "scheduled", f.removeFiles(t, site.ID, ""))
	assert.True(t, f.folderQueued(t, site.ID))
	assert.Empty(t, f.agent.takeDeleted(), "the original folder stays even after turning off static hosting")
}
