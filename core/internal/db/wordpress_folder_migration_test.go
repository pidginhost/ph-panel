package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	wordPressFolderMigrationUp   = "../../migrations/000204_databases_wordpress_folder.up.sql"
	wordPressFolderMigrationDown = "../../migrations/000204_databases_wordpress_folder.down.sql"
)

// The migration fills the folder of an existing WordPress only where the
// domain's audit trail makes it certain, and leaves every other databases
// row NULL. Temporary tables shadow the real ones, so both directions run on
// rows of every kind without touching other tests.
func TestWordPressFolderMigrationFillsOnlyCertainFolders(t *testing.T) {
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
		CREATE TEMP TABLE accounts (id uuid PRIMARY KEY, home_dir varchar(500) NOT NULL);
		CREATE TEMP TABLE domains (id uuid PRIMARY KEY, account_id uuid NOT NULL,
			name varchar(255) NOT NULL DEFAULT 'Site.example.test', document_root varchar(500), status text NOT NULL DEFAULT 'active');
		CREATE TEMP TABLE audit_logs (id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			action varchar(50) NOT NULL, resource_type varchar(50) NOT NULL,
			resource_id varchar(255), details jsonb, created_at timestamptz NOT NULL);
		CREATE TEMP TABLE installed_apps (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), database_id uuid);
		CREATE TEMP TABLE databases (id uuid PRIMARY KEY, account_id uuid NOT NULL, domain_id uuid,
			install_path text NOT NULL DEFAULT '', name text NOT NULL, created_at timestamptz NOT NULL);`)
	t.Cleanup(func() {
		_, err := conn.ExecContext(context.Background(),
			`DROP TABLE pg_temp.accounts, pg_temp.domains, pg_temp.audit_logs, pg_temp.installed_apps, pg_temp.databases`)
		require.NoError(t, err)
	})
	accountID := uuid.New()
	exec(`INSERT INTO accounts (id, home_dir) VALUES ($1, '/home/u')`, accountID)

	installed := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	domain := func(root any) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO domains (id, account_id, document_root) VALUES ($1, $2, $3)`, id, accountID, root)
		return id
	}
	change := func(domainID uuid.UUID, at time.Time, root string) {
		exec(`INSERT INTO audit_logs (action, resource_type, resource_id, details, created_at)
			VALUES ('update', 'domain', $1, jsonb_build_object('field', 'document_root', 'document_root', $2::text), $3)`,
			domainID.String(), root, at)
	}
	row := func(domainID any, path, name string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO databases (id, account_id, domain_id, install_path, name, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			id, accountID, domainID, path, name, installed)
		return id
	}
	wordpress := func(domainID uuid.UUID, path string) uuid.UUID {
		return row(domainID, path, "wp_"+uuid.NewString()[:13])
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

	// No change recorded and the root a new domain gets.
	d := domain("/home/u/public_html")
	add("default absolute root, root install", wordpress(d, ""), "/home/u/public_html", true)
	add("default absolute root, path install", wordpress(d, "/blog"), "/home/u/public_html/blog", true)
	add("default root", wordpress(domain("public_html"), ""), "public_html", true)
	add("folder suggested for the domain", wordpress(domain("public_html/site.example.test"), ""), "public_html/site.example.test", true)
	add("folder suggested for another domain", wordpress(domain("public_html/other.example.test"), ""), "", false)
	add("empty root, root install", wordpress(domain(""), ""), "", true)
	add("empty root, path install", wordpress(domain(nil), "/shop"), "public_html/shop", true)

	// The root endpoint never accepted an absolute root, so one inside the
	// home can only be the root the domain was created with.
	add("other absolute root inside the home", wordpress(domain("/home/u/sites/imported"), "/blog"), "/home/u/sites/imported/blog", true)
	add("absolute root outside the home", wordpress(domain("/home/user2/public_html"), ""), "", false)
	d = domain("/home/u/sites/edited")
	change(d, installed.Add(-30*day), "sites/edited")
	add("absolute root after a recorded change", wordpress(d, ""), "", false)

	// No change recorded, but not the root a new domain gets: the domain was
	// created with it, or an entry is missing.
	add("custom root without an entry", wordpress(domain("sites/custom"), ""), "", false)
	add("default root of another home", wordpress(domain("/home/other/public_html"), ""), "", false)

	// The last change is older than the install and set the current root.
	d = domain("sites/now")
	change(d, installed.Add(-30*day), "sites/before")
	change(d, installed.Add(-20*day), "sites/now")
	add("changed before only", wordpress(d, "/app"), "sites/now/app", true)
	d = domain("sites/now")
	change(d, installed.Add(-61*time.Minute), "sites/now")
	add("changed over an hour before", wordpress(d, ""), "sites/now", true)

	// A change after the install: never an older root from the history.
	d = domain("sites/c")
	change(d, installed.Add(-10*day), "sites/a")
	change(d, installed.Add(2*day), "sites/c")
	add("changed after, entry before", wordpress(d, ""), "", false)
	d = domain("sites/a")
	change(d, installed.Add(-10*day), "sites/a")
	change(d, installed.Add(2*day), "sites/b")
	change(d, installed.Add(3*day), "sites/a")
	add("changed after and back", wordpress(d, ""), "", false)
	d = domain("public_html")
	change(d, installed.Add(day), "public_html")
	add("changed after to the default root", wordpress(d, ""), "", false)

	// A change within the hour before the install may have come after the
	// install read the root.
	d = domain("sites/close")
	change(d, installed.Add(-10*time.Minute), "sites/close")
	add("changed just before", wordpress(d, ""), "", false)

	// The last recorded root is not the domain's root: an entry is missing.
	d = domain("sites/unrecorded")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("audit disagrees with the domain", wordpress(d, ""), "", false)
	d = domain("public_html")
	change(d, installed.Add(-10*day), "sites/recorded")
	add("audit disagrees with a default root", wordpress(d, ""), "", false)

	// A deleted domain.
	d = domain("public_html")
	exec(`UPDATE domains SET status = 'deleted' WHERE id = $1`, d)
	add("deleted domain", wordpress(d, ""), "", false)

	// Entries of other fields, actions or domains do not count.
	d = domain("public_html")
	exec(`INSERT INTO audit_logs (action, resource_type, resource_id, details, created_at)
		VALUES ('update', 'domain', $1, '{"field":"php_version","php_version":"8.3"}', $2),
		       ('create', 'domain', $1, '{"document_root":"elsewhere"}', $2)`,
		d.String(), installed.Add(day))
	change(domain("x"), installed.Add(day), "x")
	add("unrelated entries", wordpress(d, ""), "public_html", true)

	// Rows that are not WordPress installs keep NULL, also on a domain
	// whose root is certain.
	d = domain("public_html")
	app := row(d, "/shop", "app_"+uuid.NewString()[:13])
	exec(`INSERT INTO installed_apps (database_id) VALUES ($1)`, app)
	add("database of an app", app, "", false)
	orphanApp := row(d, "/old", "app_"+uuid.NewString()[:13])
	add("database of an app whose record is gone", orphanApp, "", false)
	appNamedWP := row(d, "/cat", "wp_"+uuid.NewString()[:13])
	exec(`INSERT INTO installed_apps (database_id) VALUES ($1)`, appNamedWP)
	add("app database with a WordPress name", appNamedWP, "", false)
	add("app on a subdomain keyed by its folder", row(d, "public_html/sub", "app_"+uuid.NewString()[:13]), "", false)
	add("WordPress name keyed by a folder", row(d, "public_html/sub2", "wp_"+uuid.NewString()[:13]), "", false)
	add("shared database", row(nil, "__shared__", "wp_"+uuid.NewString()[:13]), "", false)
	add("manual or imported database", row(nil, "", "wp_"+uuid.NewString()[:13]), "", false)
	add("other name on the domain", row(d, "/x", "shop_"+uuid.NewString()[:13]), "", false)

	exec(readMigration(t, wordPressFolderMigrationUp))
	for name, tc := range cases {
		var folder sql.NullString
		var state sql.NullString
		require.NoError(t, conn.QueryRowContext(t.Context(),
			`SELECT document_root, files_state FROM databases WHERE id = $1`, tc.id).Scan(&folder, &state), name)
		assert.Equal(t, tc.want.known, folder.Valid, name)
		if tc.want.known {
			assert.Equal(t, tc.want.folder, folder.String, name)
		}
		assert.False(t, state.Valid, "%s: no uninstall has answered yet", name)
	}

	exec(readMigration(t, wordPressFolderMigrationDown))
	var columns int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'databases' AND column_name IN ('document_root', 'files_state')
		  AND table_schema LIKE 'pg_temp%'`).Scan(&columns))
	assert.Zero(t, columns, "down drops the columns")
	var rows int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM databases`).Scan(&rows))
	assert.Equal(t, len(cases), rows, "down keeps every database")
}

// Both directions apply to the real schema, inside a transaction that is
// rolled back so the shared database keeps its state.
func TestWordPressFolderMigrationRunsOnTheRealSchema(t *testing.T) {
	db := openFolderMigrationDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	columns := func() int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'databases'
			  AND column_name IN ('document_root', 'files_state')`).Scan(&n))
		return n
	}
	require.Equal(t, 2, columns(), "the migrated database has the columns")
	_, err = tx.ExecContext(t.Context(), readMigration(t, wordPressFolderMigrationDown))
	require.NoError(t, err)
	require.Zero(t, columns())
	_, err = tx.ExecContext(t.Context(), readMigration(t, wordPressFolderMigrationUp))
	require.NoError(t, err)
	require.Equal(t, 2, columns())
}
