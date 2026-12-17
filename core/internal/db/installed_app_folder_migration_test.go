package db

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	folderMigrationUp   = "../../migrations/000202_installed_apps_document_root.up.sql"
	folderMigrationDown = "../../migrations/000202_installed_apps_document_root.down.sql"
)

func openFolderMigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func readMigration(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name) // #nosec G304 -- fixed migration paths in this repository
	require.NoError(t, err)
	return string(b)
}

// The migration fills an existing domain install only with the domain's
// current root, and only when nothing suggests that the root was another one
// at the install: no recorded change since shortly before it, and a last
// recorded change, or else a creation default, equal to the current root.
// Everything else stays NULL.
// Temporary tables with the names the migration uses shadow the real ones,
// so both directions run on rows of every kind without touching other tests.
func TestInstalledAppsFolderMigrationFillsOnlyTheCurrentRoot(t *testing.T) {
	db := openFolderMigrationDB(t)
	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := conn.ExecContext(t.Context(), query, args...)
		require.NoError(t, err)
	}
	exec(`
		CREATE TEMP TABLE accounts (id uuid PRIMARY KEY, home_dir varchar(500));
		CREATE TEMP TABLE domains (id uuid PRIMARY KEY, account_id uuid NOT NULL, name varchar(255) NOT NULL,
			document_root varchar(500));
		CREATE TEMP TABLE subdomains (id uuid PRIMARY KEY, document_root varchar(500));
		CREATE TEMP TABLE audit_logs (id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			action varchar(50) NOT NULL, resource_type varchar(50) NOT NULL,
			resource_id varchar(255), details jsonb, created_at timestamptz NOT NULL);
		CREATE TEMP TABLE installed_apps (id uuid PRIMARY KEY, domain_id uuid NOT NULL,
			subdomain_id uuid, install_path text NOT NULL DEFAULT '', created_at timestamptz NOT NULL);`)
	t.Cleanup(func() {
		_, err := conn.ExecContext(context.Background(),
			`DROP TABLE pg_temp.accounts, pg_temp.domains, pg_temp.subdomains, pg_temp.audit_logs, pg_temp.installed_apps`)
		require.NoError(t, err)
	})

	installed := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	account := uuid.New()
	exec(`INSERT INTO accounts (id, home_dir) VALUES ($1, '/home/u')`, account)
	domain := func(root any) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, 'Site.example', $3)`, id, account, root)
		return id
	}
	change := func(domainID uuid.UUID, at time.Time, root string) {
		exec(`INSERT INTO audit_logs (action, resource_type, resource_id, details, created_at)
			VALUES ('update', 'domain', $1, jsonb_build_object('field', 'document_root', 'document_root', $2::text), $3)`,
			domainID.String(), root, at)
	}
	install := func(domainID uuid.UUID, path string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO installed_apps (id, domain_id, install_path, created_at) VALUES ($1, $2, $3, $4)`,
			id, domainID, path, installed)
		return id
	}

	type want struct {
		folder string
		known  bool
	}
	cases := map[string]struct {
		id   uuid.UUID
		want want
	}{}
	add := func(name string, id uuid.UUID, folder string, known bool) {
		cases[name] = struct {
			id   uuid.UUID
			want want
		}{id, want{folder, known}}
	}

	// No recorded change and a root the panel gives at creation: the main
	// domain's, the API's for a blank folder, the one the form suggests.
	d := domain("/home/u/public_html")
	add("main domain, root install", install(d, ""), "/home/u/public_html", true)
	add("main domain, path install", install(d, "/blog"), "/home/u/public_html/blog", true)
	add("blank folder", install(domain("public_html"), "/blog"), "public_html/blog", true)
	add("suggested folder", install(domain("public_html/site.example"), ""), "public_html/site.example", true)
	add("empty root, root install", install(domain(""), ""), "", true)
	add("empty root, path install", install(domain(nil), "/shop"), "public_html/shop", true)

	// No recorded change and any other root: an entry may have been lost, so
	// the root may be younger than the install.
	add("chosen folder, no entry", install(domain("sites/chosen"), ""), "", false)
	add("another site's suggested folder", install(domain("public_html/other.example"), ""), "", false)
	add("another home", install(domain("/home/v/public_html"), ""), "", false)

	// An absolute root inside the home comes from an import and was never
	// changed: a change stores a home-relative root.
	add("imported domain, root install", install(domain("/home/u/sites/addon"), ""), "/home/u/sites/addon", true)
	add("imported domain, path install", install(domain("/home/u/sites/addon"), "/wp"), "/home/u/sites/addon/wp", true)
	add("a home with a longer name", install(domain("/home/u2/public_html"), ""), "", false)
	add("the home itself", install(domain("/home/u"), ""), "", false)
	d = domain("/home/u/sites/addon")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("imported domain with a recorded change", install(d, ""), "", false)

	// The last change long before the install set the current root.
	d = domain("sites/now")
	change(d, installed.Add(-40*day), "sites/older")
	change(d, installed.Add(-30*day), "sites/now")
	add("changed before, root install", install(d, ""), "sites/now", true)
	add("changed before, path install", install(d, "/app"), "sites/now/app", true)

	// The last change before the install set another root: an entry is
	// missing, also when the current root is a default.
	d = domain("sites/unrecorded")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("last entry is another root", install(d, ""), "", false)
	d = domain("public_html")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("last entry is another root, default now", install(d, ""), "", false)

	// Any change since shortly before the install: an older root is never
	// taken from the history, and the current one is not certain even when
	// the change went back to it.
	d = domain("sites/c")
	change(d, installed.Add(-10*day), "sites/a")
	change(d, installed.Add(2*day), "sites/c")
	add("changed after, entry before", install(d, ""), "", false)
	add("changed after, entry before, path", install(d, "/wp"), "", false)
	d = domain("sites/a")
	change(d, installed.Add(-10*day), "sites/a")
	change(d, installed.Add(2*day), "sites/b")
	change(d, installed.Add(3*day), "sites/a")
	add("changed after and back", install(d, ""), "", false)
	d = domain("public_html")
	change(d, installed.Add(day), "public_html")
	add("changed after, default now", install(d, ""), "", false)
	d = domain("sites/close")
	change(d, installed.Add(-10*time.Minute), "sites/close")
	add("changed just before", install(d, ""), "", false)
	d = domain("sites/close")
	change(d, installed.Add(10*time.Minute), "sites/close")
	add("changed just after", install(d, ""), "", false)

	// Entries of other fields, actions or domains do not count.
	d = domain("public_html")
	other := domain("x")
	exec(`INSERT INTO audit_logs (action, resource_type, resource_id, details, created_at)
		VALUES ('update', 'domain', $1, '{"field":"php_version","php_version":"8.3"}', $2),
		       ('create', 'domain', $1, '{"document_root":"elsewhere"}', $2),
		       ('update', 'subdomain', $1, '{"field":"document_root","document_root":"elsewhere"}', $2)`,
		d.String(), installed.Add(day))
	change(other, installed.Add(day), "x")
	add("unrelated entries", install(d, ""), "public_html", true)

	// Subdomain rows take the subdomain's folder; an empty one is not used.
	sub := uuid.New()
	exec(`INSERT INTO subdomains (id, document_root) VALUES ($1, 'public_html/shop')`, sub)
	subRow := uuid.New()
	exec(`INSERT INTO installed_apps (id, domain_id, subdomain_id, created_at) VALUES ($1, $2, $3, $4)`,
		subRow, domain("sites/parent"), sub, installed)
	add("subdomain", subRow, "public_html/shop", true)
	emptySub := uuid.New()
	exec(`INSERT INTO subdomains (id, document_root) VALUES ($1, NULL)`, emptySub)
	emptySubRow := uuid.New()
	exec(`INSERT INTO installed_apps (id, domain_id, subdomain_id, created_at) VALUES ($1, $2, $3, $4)`,
		emptySubRow, domain("public_html"), emptySub, installed)
	add("subdomain without a folder", emptySubRow, "", false)

	exec(readMigration(t, folderMigrationUp))
	for name, tc := range cases {
		var folder sql.NullString
		require.NoError(t, conn.QueryRowContext(t.Context(),
			`SELECT document_root FROM installed_apps WHERE id = $1`, tc.id).Scan(&folder), name)
		assert.Equal(t, tc.want.known, folder.Valid, name)
		if tc.want.known {
			assert.Equal(t, tc.want.folder, folder.String, name)
		}
	}

	var wroteNothing int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM installed_apps WHERE wrote_nothing`).Scan(&wroteNothing))
	assert.Zero(t, wroteNothing, "existing installs count as having written files")

	exec(readMigration(t, folderMigrationDown))
	var columns int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'installed_apps' AND column_name IN ('document_root', 'wrote_nothing')
		  AND table_schema LIKE 'pg_temp%'`).Scan(&columns))
	assert.Zero(t, columns, "down drops the column")
	var rows int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM installed_apps`).Scan(&rows))
	assert.Equal(t, len(cases), rows, "down keeps every install")
}

// Both directions apply to the real schema, inside a transaction that is
// rolled back so the shared database keeps its state.
func TestInstalledAppsFolderMigrationRunsOnTheRealSchema(t *testing.T) {
	db := openFolderMigrationDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	column := func() int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'installed_apps' AND column_name IN ('document_root', 'wrote_nothing')`).Scan(&n))
		return n
	}
	require.Equal(t, 2, column(), "the migrated database has the columns")
	_, err = tx.ExecContext(t.Context(), readMigration(t, folderMigrationDown))
	require.NoError(t, err)
	require.Zero(t, column())
	_, err = tx.ExecContext(t.Context(), readMigration(t, folderMigrationUp))
	require.NoError(t, err)
	require.Equal(t, 2, column())
}
