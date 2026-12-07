package core

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
)

// Nextcloud 32 refuses PHP 8.5, the only PHP Ubuntu 26.04 ships, so the seed
// moves to Nextcloud 33. Rolling back restores the 32.0.12 row exactly.
func TestNextcloud33PHP85Migration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openSchemaTestTx(t)
	schema := pq.QuoteIdentifier("nextcloud_33_" + uuid.NewString())
	mustMigrationExec(t, tx, `CREATE SCHEMA `+schema)
	mustMigrationExec(t, tx, `SET LOCAL search_path TO `+schema)
	runEmbeddedMigration(t, tx, "migrations/000123_app_catalog.up.sql")
	runEmbeddedMigration(t, tx, "migrations/000139_seed_nextcloud_app.up.sql")
	// The operator's enable switch is not part of the seed and must survive.
	mustMigrationExec(t, tx, `UPDATE app_catalog SET enabled = FALSE WHERE slug = 'nextcloud'`)
	seeded := nextcloudCatalogRow(t, tx)

	runEmbeddedMigration(t, tx, "migrations/000170_nextcloud_33_php85.up.sql")
	upgraded := nextcloudCatalogRow(t, tx)
	require.Equal(t, "33.0.9", upgraded.version)
	require.False(t, upgraded.enabled)
	m, err := appmanifest.Parse([]byte(upgraded.manifest))
	require.NoError(t, err)
	require.NoError(t, m.Validate())
	require.Equal(t, "33.0.9", m.Version)
	require.Equal(t, "https://download.nextcloud.com/server/releases/nextcloud-33.0.9.zip", m.Fetch.URL)
	require.Equal(t, "fa8ec03b2ccd3261c127b36fbf85d13b13b474051f7787b90239f0fcf2bf9e70", m.Fetch.SHA256)
	require.Equal(t, 1, m.Fetch.StripComponents)
	require.Contains(t, m.Setup, `/bin/sh "$DOCROOT/.phpanel-nextcloud-php" "$DOCROOT/occ" maintenance:install`)
	require.Len(t, m.Cron, 1)
	require.Equal(t, "/bin/sh {{ docroot }}/.phpanel-nextcloud-php -f {{ docroot }}/cron.php", m.Cron[0].Command)

	runEmbeddedMigration(t, tx, "migrations/000170_nextcloud_33_php85.down.sql")
	require.Equal(t, seeded, nextcloudCatalogRow(t, tx))
}

func TestNextcloud33MigrationPreservesOperatorChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, direction := range []string{"up", "down"} {
		for name, edit := range map[string]string{
			"setup":    `manifest = jsonb_set(manifest, '{setup}', '"operator setup"')`,
			"metadata": `name = 'Private cloud', manifest = jsonb_set(manifest, '{name}', '"Private cloud"')`,
			"version":  `version = '99.0.0', manifest = jsonb_set(manifest, '{version}', '"99.0.0"')`,
			"fetch":    `manifest = jsonb_set(manifest, '{fetch,url}', '"https://example.com/nextcloud.zip"')`,
			"cron":     `manifest = jsonb_set(manifest, '{cron,0,schedule}', '"0 * * * *"')`,
		} {
			t.Run(direction+"/"+name, func(t *testing.T) {
				tx := openSchemaTestTx(t)
				schema := pq.QuoteIdentifier("nextcloud_custom_" + uuid.NewString())
				mustMigrationExec(t, tx, `CREATE SCHEMA `+schema)
				mustMigrationExec(t, tx, `SET LOCAL search_path TO `+schema)
				runEmbeddedMigration(t, tx, "migrations/000123_app_catalog.up.sql")
				runEmbeddedMigration(t, tx, "migrations/000139_seed_nextcloud_app.up.sql")
				if direction == "down" {
					runEmbeddedMigration(t, tx, "migrations/000170_nextcloud_33_php85.up.sql")
				}
				mustMigrationExec(t, tx, `UPDATE app_catalog SET `+edit+` WHERE slug = 'nextcloud'`)
				before := nextcloudCatalogRow(t, tx)
				runEmbeddedMigration(t, tx, "migrations/000170_nextcloud_33_php85."+direction+".sql")
				require.Equal(t, before, nextcloudCatalogRow(t, tx))
			})
		}
	}
}

// Read the shipped SQL rather than a second copy of the manifest so these
// shell regressions also run in CI's short suite without PostgreSQL.
func nextcloud33Manifest(t *testing.T) appmanifest.Manifest {
	t.Helper()
	b, err := MigrationsFS.ReadFile("migrations/000170_nextcloud_33_php85.up.sql")
	require.NoError(t, err)
	for _, literal := range regexp.MustCompile(`'((?:''|[^'])*)'::jsonb`).FindAllSubmatch(b, -1) {
		m, err := appmanifest.Parse([]byte(strings.ReplaceAll(string(literal[1]), "''", "'")))
		require.NoError(t, err)
		if m.Slug == "nextcloud" && m.Version == "33.0.9" {
			require.NoError(t, m.Validate())
			return m
		}
	}
	t.Fatal("Nextcloud 33 manifest missing from migration")
	return appmanifest.Manifest{}
}

func TestNextcloud33PHPLauncher(t *testing.T) {
	m := nextcloud33Manifest(t)
	require.Len(t, m.Files, 1)
	require.Equal(t, ".phpanel-nextcloud-php", m.Files[0].Path)
	candidates := []string{
		"/usr/bin/php8.5", "/opt/remi/php85/root/usr/bin/php",
		"/usr/bin/php8.4", "/opt/remi/php84/root/usr/bin/php",
		"/usr/bin/php8.3", "/opt/remi/php83/root/usr/bin/php",
	}
	for _, binary := range append(append([]string{}, candidates...), "") {
		t.Run(binary, func(t *testing.T) {
			root := t.TempDir()
			script := m.Files[0].Template
			for _, candidate := range candidates {
				mapped := filepath.Join(root, candidate)
				script = strings.ReplaceAll(script, candidate, mapped)
				if candidate == binary {
					require.NoError(t, os.MkdirAll(filepath.Dir(mapped), 0o700))
					// A failing PHP command must not be retried on another version.
					require.NoError(t, os.WriteFile(mapped, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 23\n"), 0o700))
				}
			}
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s", "--", "-f", "/home/example.com/with spaces/cron.php")
			cmd.Stdin = strings.NewReader(script)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr)
			if binary == "" {
				require.Equal(t, 1, exitErr.ExitCode())
				require.Contains(t, string(out), "No supported PHP CLI found")
			} else {
				require.Equal(t, 23, exitErr.ExitCode())
				require.Equal(t, "-f\n/home/example.com/with spaces/cron.php\n", string(out))
			}
		})
	}
}

func TestNextcloud33SetupAndCron(t *testing.T) {
	m := nextcloud33Manifest(t)
	require.Len(t, m.Files, 1)
	require.Len(t, m.Cron, 1)
	for _, failure := range []string{"", "maintenance:install", "overwritewebroot", "background:cron"} {
		t.Run("failure="+failure, func(t *testing.T) {
			docroot := filepath.Join(t.TempDir(), "site with spaces")
			require.NoError(t, os.Mkdir(docroot, 0o700))
			launcher := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCROOT/calls"
for arg do
    if [ -n "$FAIL_COMMAND" ] && [ "$arg" = "$FAIL_COMMAND" ]; then exit 23; fi
done
`
			require.NoError(t, os.WriteFile(filepath.Join(docroot, m.Files[0].Path), []byte(launcher), 0o600))
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s")
			cmd.Stdin = strings.NewReader(m.Setup)
			cmd.Env = append(os.Environ(), "DOCROOT="+docroot, "SITE_URL=https://example.com/cloud", "SITE_DOMAIN=example.com", "FAIL_COMMAND="+failure)
			out, err := cmd.CombinedOutput()
			if failure != "" {
				require.Error(t, err, "%s", out)
				require.NoFileExists(t, filepath.Join(docroot, m.Success.InstalledMarker))
				return
			}
			require.NoError(t, err, "%s", out)
			require.FileExists(t, filepath.Join(docroot, m.Success.InstalledMarker))
			calls, err := os.ReadFile(filepath.Join(docroot, "calls"))
			require.NoError(t, err)
			require.Contains(t, string(calls), "maintenance:install")
			require.Contains(t, string(calls), "overwritewebroot --value=/cloud")
			require.Contains(t, string(calls), "background:cron")

			cron := strings.ReplaceAll(m.Cron[0].Command, "{{ docroot }}", "'"+strings.ReplaceAll(docroot, "'", "'\\''")+"'")
			cmd = exec.CommandContext(t.Context(), "/bin/sh", "-c", cron)
			cmd.Env = append(os.Environ(), "DOCROOT="+docroot, "FAIL_COMMAND=")
			out, err = cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			calls, err = os.ReadFile(filepath.Join(docroot, "calls"))
			require.NoError(t, err)
			require.True(t, strings.HasSuffix(string(calls), "-f "+docroot+"/cron.php\n"))
		})
	}
}

type nextcloudRow struct {
	name, version, category, icon, description, manifest string
	enabled                                              bool
}

func nextcloudCatalogRow(t *testing.T, tx *sql.Tx) nextcloudRow {
	t.Helper()
	var r nextcloudRow
	require.NoError(t, tx.QueryRowContext(t.Context(),
		`SELECT name, version, category, icon, description, enabled, manifest::text
		   FROM app_catalog WHERE slug = 'nextcloud'`).
		Scan(&r.name, &r.version, &r.category, &r.icon, &r.description, &r.enabled, &r.manifest))
	return r
}
