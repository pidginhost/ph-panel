package repo_test

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Going back past the migration and forward again, as the panel does it,
// leaves the choices to be confirmed by the nodes. An account that got its
// site under the earlier panel has nothing saved and gets its first choice.
func TestStaticRevisionsAfterGoingBack(t *testing.T) {
	admin := tsigDB(t)
	name := "phpanel_revmig_" + uuid.NewString()[:8]
	_, err := admin.Exec(`CREATE DATABASE ` + name)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`) })
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		base = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	dir, err := filepath.Abs(filepath.Join("..", "..", "migrations"))
	require.NoError(t, err)
	require.NoError(t, coredb.RunMigrations(u.String(), os.DirFS(dir)))
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	choices := repo.NewStaticRevisionsRepo(db)
	account := func() *staticFixture {
		f := &staticFixture{db: db}
		f.accountID, _ = seedDomainRepoAccount(t, db)
		require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
			NodeID: placeOnNode(t, f), ReceivedAt: time.Now(), Capabilities: []string{models.StaticRevisionsCapability}}))
		return f
	}
	on, off, later := account(), account(), account()
	for f, enabled := range map[*staticFixture]bool{on: true, off: false} {
		_, err := choices.Set(t.Context(), f.accountID, enabled)
		require.NoError(t, err)
	}
	claims, err := choices.Due(t.Context(), 10, 10, time.Hour)
	require.NoError(t, err)
	require.Len(t, claims, 2)
	for _, c := range claims {
		confirmed, err := choices.Confirm(t.Context(), c)
		require.NoError(t, err)
		require.True(t, confirmed)
	}

	m, err := migrate.New("file://"+dir, u.String())
	require.NoError(t, err)
	require.NoError(t, m.Migrate(213))
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
	live := uuid.New()
	for _, f := range []*staticFixture{off, later} {
		require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{
			DomainID: f.domain(t, models.DomainTypeAddon, "public_html/s").ID, SPAMode: models.StaticSPAModeAuto, ActiveRelease: &live}))
	}
	require.NoError(t, coredb.RunMigrations(u.String(), os.DirFS(dir)))

	require.NoError(t, choices.DecideMissing(t.Context(), time.Now().Add(-time.Minute)))
	claims, err = choices.Due(t.Context(), 10, 10, time.Hour)
	require.NoError(t, err)
	got := map[uuid.UUID]bool{}
	for _, c := range claims {
		got[c.AccountID] = c.Enabled
	}
	assert.Equal(t, map[uuid.UUID]bool{on.accountID: true, off.accountID: false, later.accountID: true}, got)
}
