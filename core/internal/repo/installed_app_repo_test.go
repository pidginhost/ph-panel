package repo_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedInstalledAppAccount creates the minimum row set that installed_apps
// FKs to accounts (and accounts' FK to users) require. It also creates a
// domain row for the domain_id FK. Returns accountID, domainID, and a
// cleanup that removes all rows in reverse FK order.
func seedInstalledAppAccount(t *testing.T, db *sql.DB) (uuid.UUID, uuid.UUID, func()) {
	t.Helper()
	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()
	domainID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@app.test")
	if err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@app.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "app-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, type, document_root, status)
		VALUES ($1, $2, $3, 'addon', 'public_html', 'active')`,
		domainID, accountID, "app-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed domain: %v", err)
	}

	cleanup := func() {
		_, _ = db.Exec("DELETE FROM installed_apps WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM domains WHERE id = $1", domainID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}
	return accountID, domainID, cleanup
}

func TestInstalledAppCreateAndListByDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()

	r := repo.NewInstalledAppRepo(db)
	app := &models.InstalledApp{
		AccountID:   accountID,
		DomainID:    domainID,
		AppSlug:     "wordpress",
		AppVersion:  "6.5.0",
		InstallPath: "/blog",
		Status:      "installed",
		URL:         "https://example.com/blog",
	}
	if err := r.Create(t.Context(), app); err != nil {
		t.Fatalf("create: %v", err)
	}
	if app.ID == uuid.Nil {
		t.Fatal("Create did not populate ID")
	}
	if app.CreatedAt.IsZero() {
		t.Error("Create did not populate CreatedAt")
	}

	list, err := r.ListByDomain(t.Context(), domainID)
	if err != nil {
		t.Fatalf("list by domain: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 row, got %d", len(list))
	}
	got := list[0]
	if got.ID != app.ID {
		t.Errorf("id mismatch: got %s, want %s", got.ID, app.ID)
	}
	if got.AppSlug != "wordpress" {
		t.Errorf("app_slug mismatch: %s", got.AppSlug)
	}
	if got.InstallPath != "/blog" {
		t.Errorf("install_path mismatch: %s", got.InstallPath)
	}
	if got.DatabaseID != nil {
		t.Errorf("database_id should be nil, got %v", got.DatabaseID)
	}
}

func TestInstalledAppUniqueDomainPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()

	r := repo.NewInstalledAppRepo(db)
	first := &models.InstalledApp{
		AccountID:   accountID,
		DomainID:    domainID,
		AppSlug:     "wordpress",
		AppVersion:  "6.5.0",
		InstallPath: "/wp",
		Status:      "installed",
	}
	if err := r.Create(t.Context(), first); err != nil {
		t.Fatalf("first create: %v", err)
	}

	second := &models.InstalledApp{
		AccountID:   accountID,
		DomainID:    domainID,
		AppSlug:     "joomla",
		AppVersion:  "5.0.0",
		InstallPath: "/wp", // same domain + path → must violate UNIQUE index
		Status:      "installed",
	}
	if err := r.Create(t.Context(), second); err == nil {
		t.Fatal("expected unique-violation error on duplicate (domain_id, install_path)")
	}
}

func TestInstalledAppFindByDomainPathMissingReturnsNil(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewInstalledAppRepo(db)
	got, err := r.FindByDomainPath(t.Context(), uuid.New(), "/no-such-path")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got != nil {
		t.Errorf("unknown domain+path must return nil, got %+v", got)
	}
}

func TestDeleteInstalledApp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()

	r := repo.NewInstalledAppRepo(db)
	app := &models.InstalledApp{
		AccountID:   accountID,
		DomainID:    domainID,
		AppSlug:     "wordpress",
		AppVersion:  "6.5.0",
		InstallPath: "/delete-test",
		Status:      "installed",
	}
	if err := r.Create(t.Context(), app); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := r.Delete(t.Context(), app.ID); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	// Second delete on same id must be a no-op.
	if err := r.Delete(t.Context(), app.ID); err != nil {
		t.Errorf("second delete must be no-op, got %v", err)
	}

	got, err := r.FindByDomainPath(t.Context(), domainID, "/delete-test")
	if err != nil {
		t.Fatalf("find after delete: %v", err)
	}
	if got != nil {
		t.Errorf("expected row gone, got %+v", got)
	}
}

// The folder of an install is stored as given, read back by every finder,
// and kept when the outcome is stored. A row without one reads back as nil.
func TestInstalledAppDocumentRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()

	r := repo.NewInstalledAppRepo(db)
	folder := "public_html/blog"
	app := &models.InstalledApp{
		AccountID: accountID, DomainID: domainID, AppSlug: "wordpress", AppVersion: "6.5.0",
		InstallPath: "/blog", DocumentRoot: &folder, Status: "installing",
	}
	if err := r.Create(t.Context(), app); err != nil {
		t.Fatalf("create: %v", err)
	}
	if ok, err := r.MarkEnded(t.Context(), app.ID, "failed", true); err != nil || !ok {
		t.Fatalf("mark ended: %v %v", ok, err)
	}
	byID, err := r.FindByID(t.Context(), app.ID)
	if err != nil || byID == nil {
		t.Fatalf("find by id: %v %v", byID, err)
	}
	byPath, err := r.FindByDomainPath(t.Context(), domainID, "/blog")
	if err != nil || byPath == nil {
		t.Fatalf("find by path: %v %v", byPath, err)
	}
	listed, err := r.ListByDomain(t.Context(), domainID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v %v", listed, err)
	}
	for name, got := range map[string]*models.InstalledApp{"FindByID": byID, "FindByDomainPath": byPath, "ListByDomain": &listed[0]} {
		if got.DocumentRoot == nil || *got.DocumentRoot != folder {
			t.Errorf("%s: document root = %v, want %q", name, got.DocumentRoot, folder)
		}
		if !got.WroteNothing {
			t.Errorf("%s: wrote_nothing was not stored", name)
		}
	}

	unknown := &models.InstalledApp{
		AccountID: accountID, DomainID: domainID, AppSlug: "wordpress", AppVersion: "6.5.0",
		InstallPath: "/old", Status: "ready",
	}
	if err := r.Create(t.Context(), unknown); err != nil {
		t.Fatalf("create without folder: %v", err)
	}
	got, err := r.FindByID(t.Context(), unknown.ID)
	if err != nil || got == nil {
		t.Fatalf("find without folder: %v %v", got, err)
	}
	if got.DocumentRoot != nil || got.WroteNothing {
		t.Errorf("document root = %v, wrote_nothing = %v, want nil and false", got.DocumentRoot, got.WroteNothing)
	}
}

// MarkEnded stores an outcome once: a row that is no longer installing keeps
// the one it has. Only a failure replaces unconfirmed, as it is certain.
func TestInstalledAppRepoMarkEnded(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()
	r := repo.NewInstalledAppRepo(db)
	app := &models.InstalledApp{
		AccountID: accountID, DomainID: domainID, AppSlug: "wordpress", AppVersion: "6.5.0",
		InstallPath: "/ended", Status: "installing",
	}
	if err := r.Create(t.Context(), app); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, step := range []struct {
		from, status, want string
	}{
		{"installing", "failed", "failed"},
		{"installing", "unconfirmed", "unconfirmed"},
		{"unconfirmed", "failed", "failed"},
		{"unconfirmed", "unconfirmed", "unconfirmed"},
		{"failed", "failed", "failed"},
		{"failed", "unconfirmed", "failed"},
		{"ready", "failed", "ready"},
		{"ready", "unconfirmed", "ready"},
	} {
		if _, err := db.ExecContext(t.Context(), `UPDATE installed_apps SET status = $2, wrote_nothing = false WHERE id = $1`, app.ID, step.from); err != nil {
			t.Fatalf("set %s: %v", step.from, err)
		}
		stored := step.from == "installing" || (step.from == "unconfirmed" && step.status == "failed")
		ok, err := r.MarkEnded(t.Context(), app.ID, step.status, true)
		if err != nil || ok != stored {
			t.Fatalf("%s to %s: %v %v, want %v", step.from, step.status, ok, err, stored)
		}
		got, err := r.FindByID(t.Context(), app.ID)
		if err != nil || got == nil || got.Status != step.want || got.WroteNothing != stored {
			t.Fatalf("%s to %s: %+v %v", step.from, step.status, got, err)
		}
	}
}

// An install row without a job id ends as unconfirmed only once the node's own
// limit on an install has passed. A row with a job id, or a younger one,
// is left as it is; only the row asked for is ended.
func TestInstalledAppEndAbandoned(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()
	r := repo.NewInstalledAppRepo(db)

	create := func(path, job string, age time.Duration) *models.InstalledApp {
		a := &models.InstalledApp{AccountID: accountID, DomainID: domainID, AppSlug: "blog", AppVersion: "1",
			InstallPath: path, Status: "installing", AgentJobID: job}
		require.NoError(t, r.Create(t.Context(), a))
		_, err := db.Exec(`UPDATE installed_apps SET created_at = NOW() - make_interval(secs => $2) WHERE id = $1`,
			a.ID, age.Seconds())
		require.NoError(t, err)
		return a
	}
	abandoned := create("/a", "", models.InstallStartTimeout+time.Minute)
	other := create("/b", "", models.InstallStartTimeout+time.Minute)
	// Inside the node's own limit on an install, which is 15 minutes.
	starting := create("/c", "", 14*time.Minute)
	running := create("/d", "job-1", 24*time.Hour)
	empty := create("/empty", "", models.InstallStartTimeout+time.Minute)
	_, err := db.ExecContext(t.Context(), "UPDATE installed_apps SET agent_job_id = '' WHERE id = $1", empty.ID)
	require.NoError(t, err)

	ended, err := r.EndAbandoned(t.Context(), empty.ID)
	require.NoError(t, err)
	require.True(t, ended, "an empty job id is also missing")
	require.ErrorIs(t, r.SetJobID(t.Context(), empty.ID, "late-job"), sql.ErrNoRows)
	ended, err = r.EndAbandoned(t.Context(), abandoned.ID)
	require.NoError(t, err)
	require.True(t, ended)
	ended, err = r.EndAbandoned(t.Context(), abandoned.ID)
	require.NoError(t, err)
	require.False(t, ended, "already ended")
	for _, a := range []*models.InstalledApp{starting, running} {
		ended, err := r.EndAbandoned(t.Context(), a.ID)
		require.NoError(t, err)
		require.False(t, ended, a.InstallPath)
	}

	for id, want := range map[uuid.UUID]string{
		abandoned.ID: "unconfirmed", empty.ID: "unconfirmed",
		other.ID: "installing", starting.ID: "installing", running.ID: "installing",
	} {
		got, err := r.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, want, got.Status)
	}
}

// The job id is stored only on a row still installing.
func TestInstalledAppSetJobID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	accountID, domainID, cleanup := seedInstalledAppAccount(t, db)
	defer cleanup()
	r := repo.NewInstalledAppRepo(db)
	a := &models.InstalledApp{AccountID: accountID, DomainID: domainID, AppSlug: "blog", AppVersion: "1", Status: "installing"}
	require.NoError(t, r.Create(t.Context(), a))

	require.NoError(t, r.SetJobID(t.Context(), a.ID, ""))
	var missing bool
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT agent_job_id IS NULL FROM installed_apps WHERE id = $1", a.ID).Scan(&missing))
	require.True(t, missing, "SetJobID should store a missing id the same way as Create")

	require.NoError(t, r.SetJobID(t.Context(), a.ID, "job-7"))
	got, err := r.FindByID(t.Context(), a.ID)
	require.NoError(t, err)
	require.Equal(t, "job-7", got.AgentJobID)

	ended, err := r.MarkEnded(t.Context(), a.ID, "failed", false)
	require.NoError(t, err)
	require.True(t, ended)
	require.ErrorIs(t, r.SetJobID(t.Context(), a.ID, "job-8"), sql.ErrNoRows)
}
