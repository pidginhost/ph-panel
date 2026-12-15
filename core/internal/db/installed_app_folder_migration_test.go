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
	folderMigrationUp   = "../../migrations/000196_installed_apps_document_root.up.sql"
	folderMigrationDown = "../../migrations/000196_installed_apps_document_root.down.sql"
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

// The migration fills the folder of an existing install only where the
// domain's audit trail makes it certain, and leaves it NULL otherwise.
// Temporary tables with the names the migration uses shadow the real ones,
// so both directions run on rows of every kind without touching other tests.
func TestInstalledAppsFolderMigrationFillsOnlyCertainFolders(t *testing.T) {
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
		CREATE TEMP TABLE domains (id uuid PRIMARY KEY, document_root varchar(500));
		CREATE TEMP TABLE subdomains (id uuid PRIMARY KEY, document_root varchar(500));
		CREATE TEMP TABLE audit_logs (id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			action varchar(50) NOT NULL, resource_type varchar(50) NOT NULL,
			resource_id varchar(255), details jsonb, created_at timestamptz NOT NULL);
		CREATE TEMP TABLE installed_apps (id uuid PRIMARY KEY, domain_id uuid NOT NULL,
			subdomain_id uuid, install_path text NOT NULL DEFAULT '', created_at timestamptz NOT NULL);`)
	t.Cleanup(func() {
		_, err := conn.ExecContext(context.Background(),
			`DROP TABLE pg_temp.domains, pg_temp.subdomains, pg_temp.audit_logs, pg_temp.installed_apps`)
		require.NoError(t, err)
	})

	installed := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	domain := func(root any) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO domains (id, document_root) VALUES ($1, $2)`, id, root)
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

	// No change of the root was ever recorded: the current root is right.
	d := domain("/home/u/public_html")
	add("never changed, root install", install(d, ""), "/home/u/public_html", true)
	add("never changed, path install", install(d, "/blog"), "/home/u/public_html/blog", true)
	add("never changed, empty root, root install", install(domain(""), ""), "", true)
	add("never changed, empty root, path install", install(domain(nil), "/shop"), "public_html/shop", true)

	// Changed only long before the install: the current root is right.
	d = domain("sites/now")
	change(d, installed.Add(-30*day), "sites/now")
	add("changed before only", install(d, "/app"), "sites/now/app", true)

	// Changed after the install: the root of the last change before it.
	d = domain("sites/c")
	change(d, installed.Add(-10*day), "sites/a")
	change(d, installed.Add(2*day), "sites/b")
	change(d, installed.Add(3*day), "sites/c")
	add("changed after, entry before", install(d, ""), "sites/a", true)
	add("changed after, entry before, path", install(d, "/wp"), "sites/a/wp", true)

	// Changed after the install with no entry before it: the root at the
	// install was the one the domain was created with, which the audit does
	// not show.
	d = domain("sites/later")
	change(d, installed.Add(day), "sites/later")
	add("changed after, no entry before", install(d, ""), "", false)

	// A change close to the install may have come before or after the
	// install read the root.
	d = domain("sites/close")
	change(d, installed.Add(-10*day), "sites/old")
	change(d, installed.Add(-10*time.Minute), "sites/close")
	add("changed just before", install(d, ""), "", false)
	d = domain("sites/close")
	change(d, installed.Add(-10*day), "sites/old")
	change(d, installed.Add(10*time.Minute), "sites/close")
	add("changed just after", install(d, ""), "", false)

	// The last recorded root is not the domain's root: an entry is missing.
	d = domain("sites/unrecorded")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("audit disagrees with the domain", install(d, ""), "", false)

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

	exec(readMigration(t, folderMigrationDown))
	var columns int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'installed_apps' AND column_name = 'document_root'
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
			WHERE table_schema = 'public' AND table_name = 'installed_apps' AND column_name = 'document_root'`).Scan(&n))
		return n
	}
	require.Equal(t, 1, column(), "the migrated database has the column")
	_, err = tx.ExecContext(t.Context(), readMigration(t, folderMigrationDown))
	require.NoError(t, err)
	require.Zero(t, column())
	_, err = tx.ExecContext(t.Context(), readMigration(t, folderMigrationUp))
	require.NoError(t, err)
	require.Equal(t, 1, column())
}
