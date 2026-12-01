package appmanifest

import (
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"

	_ "github.com/lib/pq"
)

// wordpressManifestJSON is the canonical manifest for WordPress 6.8.2 post-migration 000130.
// It reflects: DISABLE_WP_CRON in wp-config, Redis object-cache block in setup, and a real cron entry.
// If Validate() fails here, the migration JSON is wrong too.
const wordpressManifestJSON = `{"slug":"wordpress","name":"WordPress","version":"6.8.2","category":"cms","icon":"wordpress","description":"The world's most popular CMS — installs WordPress with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://wordpress.org/wordpress-6.8.2.tar.gz","sha256":"d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b","strip_components":1},"inputs":[{"key":"title","label":"Site title","type":"text","required":true},{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"sizing":{"default":"small","presets":[{"level":"small","note":"Up to ~10k visits/mo.","apply":{}},{"level":"medium","note":"~10-100k visits/mo.","apply":{}},{"level":"high","note":"100k+ visits/mo.","apply":{}}]},"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"files":[{"path":"wp-config.php","template":"<?php\ndefine( 'DB_NAME', '{{ db.name }}' );\ndefine( 'DB_USER', '{{ db.user }}' );\ndefine( 'DB_PASSWORD', '{{ db.password }}' );\ndefine( 'DB_HOST', '{{ db.host }}' );\ndefine( 'DB_CHARSET', 'utf8mb4' );\ndefine( 'DB_COLLATE', '' );\n$table_prefix = '{{ db.table_prefix }}';\ndefine( 'AUTH_KEY',         '%%AUTH_KEY%%' );\ndefine( 'SECURE_AUTH_KEY',  '%%SECURE_AUTH_KEY%%' );\ndefine( 'LOGGED_IN_KEY',    '%%LOGGED_IN_KEY%%' );\ndefine( 'NONCE_KEY',        '%%NONCE_KEY%%' );\ndefine( 'AUTH_SALT',        '%%AUTH_SALT%%' );\ndefine( 'SECURE_AUTH_SALT', '%%SECURE_AUTH_SALT%%' );\ndefine( 'LOGGED_IN_SALT',   '%%LOGGED_IN_SALT%%' );\ndefine( 'NONCE_SALT',       '%%NONCE_SALT%%' );\ndefine( 'WP_DEBUG', false );\ndefine( 'WPLANG', 'en_US' );\nif ( ! defined( 'ABSPATH' ) ) { define( 'ABSPATH', __DIR__ . '/' ); }\ndefine( 'DISABLE_WP_CRON', true );\nrequire_once ABSPATH . 'wp-settings.php';\n"}],"setup":"set -e\ncommand -v wp >/dev/null 2>&1 || { echo 'wp-cli not found on node'; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\nif [ \"$REDIS_AVAILABLE\" = \"true\" ]; then\n  wp plugin install redis-cache --activate --path=\"$DOCROOT\" || true\n  if [ -n \"$REDIS_SOCKET\" ]; then\n    wp config set WP_REDIS_PATH \"$REDIS_SOCKET\" --path=\"$DOCROOT\" || true\n  else\n    wp config set WP_REDIS_HOST \"$REDIS_HOST\" --path=\"$DOCROOT\" || true\n    wp config set WP_REDIS_PORT \"$REDIS_PORT\" --raw --path=\"$DOCROOT\" || true\n  fi\n  wp config set WP_REDIS_PREFIX \"$REDIS_PREFIX\" --path=\"$DOCROOT\" || true\n  wp redis enable --path=\"$DOCROOT\" || true\nfi\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n","cron":[{"schedule":"*/15 * * * *","command":"/usr/local/bin/wp cron event run --due-now --path={{ docroot }}","comment":"WordPress scheduled tasks (auto-created)"}],"success":{"installed_marker":".phpanel-wp-installed","url_template":"{{ site.url }}/wp-admin/"}}`

// wordpressManifestJSON132 is the canonical manifest for WordPress 6.8.2 post-migration 000132.
// It adds WP_REDIS_USERNAME and WP_REDIS_PASSWORD inside the Redis block (after WP_REDIS_PREFIX,
// before wp redis enable) so that per-tenant ACL credentials are wired when provided by the agent.
const wordpressManifestJSON132 = `{"slug":"wordpress","name":"WordPress","version":"6.8.2","category":"cms","icon":"wordpress","description":"The world's most popular CMS — installs WordPress with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://wordpress.org/wordpress-6.8.2.tar.gz","sha256":"d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b","strip_components":1},"inputs":[{"key":"title","label":"Site title","type":"text","required":true},{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"sizing":{"default":"small","presets":[{"level":"small","note":"Up to ~10k visits/mo.","apply":{}},{"level":"medium","note":"~10-100k visits/mo.","apply":{}},{"level":"high","note":"100k+ visits/mo.","apply":{}}]},"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"files":[{"path":"wp-config.php","template":"<?php\ndefine( 'DB_NAME', '{{ db.name }}' );\ndefine( 'DB_USER', '{{ db.user }}' );\ndefine( 'DB_PASSWORD', '{{ db.password }}' );\ndefine( 'DB_HOST', '{{ db.host }}' );\ndefine( 'DB_CHARSET', 'utf8mb4' );\ndefine( 'DB_COLLATE', '' );\n$table_prefix = '{{ db.table_prefix }}';\ndefine( 'AUTH_KEY',         '%%AUTH_KEY%%' );\ndefine( 'SECURE_AUTH_KEY',  '%%SECURE_AUTH_KEY%%' );\ndefine( 'LOGGED_IN_KEY',    '%%LOGGED_IN_KEY%%' );\ndefine( 'NONCE_KEY',        '%%NONCE_KEY%%' );\ndefine( 'AUTH_SALT',        '%%AUTH_SALT%%' );\ndefine( 'SECURE_AUTH_SALT', '%%SECURE_AUTH_SALT%%' );\ndefine( 'LOGGED_IN_SALT',   '%%LOGGED_IN_SALT%%' );\ndefine( 'NONCE_SALT',       '%%NONCE_SALT%%' );\ndefine( 'WP_DEBUG', false );\ndefine( 'WPLANG', 'en_US' );\nif ( ! defined( 'ABSPATH' ) ) { define( 'ABSPATH', __DIR__ . '/' ); }\ndefine( 'DISABLE_WP_CRON', true );\nrequire_once ABSPATH . 'wp-settings.php';\n"}],"setup":"set -e\ncommand -v wp >/dev/null 2>&1 || { echo 'wp-cli not found on node'; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\nif [ \"$REDIS_AVAILABLE\" = \"true\" ]; then\n  wp plugin install redis-cache --activate --path=\"$DOCROOT\" || true\n  if [ -n \"$REDIS_SOCKET\" ]; then\n    wp config set WP_REDIS_PATH \"$REDIS_SOCKET\" --path=\"$DOCROOT\" || true\n  else\n    wp config set WP_REDIS_HOST \"$REDIS_HOST\" --path=\"$DOCROOT\" || true\n    wp config set WP_REDIS_PORT \"$REDIS_PORT\" --raw --path=\"$DOCROOT\" || true\n  fi\n  wp config set WP_REDIS_PREFIX \"$REDIS_PREFIX\" --path=\"$DOCROOT\" || true\n  [ -n \"$REDIS_USER\" ] && wp config set WP_REDIS_USERNAME \"$REDIS_USER\" --path=\"$DOCROOT\" || true\n  [ -n \"$REDIS_PASSWORD\" ] && wp config set WP_REDIS_PASSWORD \"$REDIS_PASSWORD\" --path=\"$DOCROOT\" || true\n  wp redis enable --path=\"$DOCROOT\" || true\nfi\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n","cron":[{"schedule":"*/15 * * * *","command":"/usr/local/bin/wp cron event run --due-now --path={{ docroot }}","comment":"WordPress scheduled tasks (auto-created)"}],"success":{"installed_marker":".phpanel-wp-installed","url_template":"{{ site.url }}/wp-admin/"}}`

// wordpressManifestJSON133 is the canonical manifest for WordPress 6.8.2 post-migration 000133.
// It replaces the WP_REDIS_USERNAME + plain WP_REDIS_PASSWORD lines with a single array-form
// WP_REDIS_PASSWORD line (with --raw) so PhpRedis receives both ACL credentials via auth(['user','pass']).
// PhpRedis v6.x ignores WP_REDIS_USERNAME — the array form is the only reliable path.
const wordpressManifestJSON133 = `{"slug":"wordpress","name":"WordPress","version":"6.8.2","category":"cms","icon":"wordpress","description":"The world's most popular CMS — installs WordPress with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://wordpress.org/wordpress-6.8.2.tar.gz","sha256":"d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b","strip_components":1},"inputs":[{"key":"title","label":"Site title","type":"text","required":true},{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"sizing":{"default":"small","presets":[{"level":"small","note":"Up to ~10k visits/mo.","apply":{}},{"level":"medium","note":"~10-100k visits/mo.","apply":{}},{"level":"high","note":"100k+ visits/mo.","apply":{}}]},"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"files":[{"path":"wp-config.php","template":"<?php\ndefine( 'DB_NAME', '{{ db.name }}' );\ndefine( 'DB_USER', '{{ db.user }}' );\ndefine( 'DB_PASSWORD', '{{ db.password }}' );\ndefine( 'DB_HOST', '{{ db.host }}' );\ndefine( 'DB_CHARSET', 'utf8mb4' );\ndefine( 'DB_COLLATE', '' );\n$table_prefix = '{{ db.table_prefix }}';\ndefine( 'AUTH_KEY',         '%%AUTH_KEY%%' );\ndefine( 'SECURE_AUTH_KEY',  '%%SECURE_AUTH_KEY%%' );\ndefine( 'LOGGED_IN_KEY',    '%%LOGGED_IN_KEY%%' );\ndefine( 'NONCE_KEY',        '%%NONCE_KEY%%' );\ndefine( 'AUTH_SALT',        '%%AUTH_SALT%%' );\ndefine( 'SECURE_AUTH_SALT', '%%SECURE_AUTH_SALT%%' );\ndefine( 'LOGGED_IN_SALT',   '%%LOGGED_IN_SALT%%' );\ndefine( 'NONCE_SALT',       '%%NONCE_SALT%%' );\ndefine( 'WP_DEBUG', false );\ndefine( 'WPLANG', 'en_US' );\nif ( ! defined( 'ABSPATH' ) ) { define( 'ABSPATH', __DIR__ . '/' ); }\ndefine( 'DISABLE_WP_CRON', true );\nrequire_once ABSPATH . 'wp-settings.php';\n"}],"setup":"set -e\ncommand -v wp >/dev/null 2>&1 || { echo 'wp-cli not found on node'; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\nif [ \"$REDIS_AVAILABLE\" = \"true\" ]; then\n  wp plugin install redis-cache --activate --path=\"$DOCROOT\" || true\n  if [ -n \"$REDIS_SOCKET\" ]; then\n    wp config set WP_REDIS_PATH \"$REDIS_SOCKET\" --path=\"$DOCROOT\" || true\n  else\n    wp config set WP_REDIS_HOST \"$REDIS_HOST\" --path=\"$DOCROOT\" || true\n    wp config set WP_REDIS_PORT \"$REDIS_PORT\" --raw --path=\"$DOCROOT\" || true\n  fi\n  wp config set WP_REDIS_PREFIX \"$REDIS_PREFIX\" --path=\"$DOCROOT\" || true\n  [ -n \"$REDIS_USER\" ] && wp config set WP_REDIS_PASSWORD \"['$REDIS_USER', '$REDIS_PASSWORD']\" --raw --path=\"$DOCROOT\" || true\n  wp redis enable --path=\"$DOCROOT\" || true\nfi\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n","cron":[{"schedule":"*/15 * * * *","command":"/usr/local/bin/wp cron event run --due-now --path={{ docroot }}","comment":"WordPress scheduled tasks (auto-created)"}],"success":{"installed_marker":".phpanel-wp-installed","url_template":"{{ site.url }}/wp-admin/"}}`

func TestWordPressSeedManifest(t *testing.T) {
	m, err := Parse([]byte(wordpressManifestJSON))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if err := m.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	if m.Slug != "wordpress" {
		t.Errorf("slug: want %q, got %q", "wordpress", m.Slug)
	}

	if len(m.Inputs) != 4 {
		t.Errorf("inputs: want 4, got %d", len(m.Inputs))
	}

	if m.Requirements.Database == nil || !m.Requirements.Database.Required {
		t.Error("requirements.database.required must be true")
	}

	if m.Requirements.Database == nil || !m.Requirements.Database.Shared {
		t.Error("requirements.database.shared must be true")
	}

	if !strings.HasPrefix(m.Fetch.URL, "https://") {
		t.Errorf("fetch.url must start with https://, got %q", m.Fetch.URL)
	}

	const wantSHA256 = "d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b"
	if m.Fetch.SHA256 != wantSHA256 {
		t.Errorf("fetch.sha256: want %q, got %q", wantSHA256, m.Fetch.SHA256)
	}
	if len(m.Fetch.SHA256) != 64 {
		t.Errorf("fetch.sha256 must be 64 hex chars, got %d", len(m.Fetch.SHA256))
	}

	// installed_marker must be the sentinel file written AFTER wp core install
	const wantMarker = ".phpanel-wp-installed"
	if m.Success.InstalledMarker != wantMarker {
		t.Errorf("success.installed_marker: want %q, got %q", wantMarker, m.Success.InstalledMarker)
	}

	// setup script must contain the wp core install command and the sentinel touch
	const wantTouch = `touch "$DOCROOT/.phpanel-wp-installed"`
	if !strings.Contains(m.Setup, "wp core install") {
		t.Error("setup script must contain 'wp core install'")
	}
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup script must contain sentinel touch line %q", wantTouch)
	}

	// migration 000130: DISABLE_WP_CRON must be in wp-config template (files[0])
	if len(m.Files) == 0 {
		t.Fatal("files must be non-empty (wp-config.php)")
	}
	if !strings.Contains(m.Files[0].Template, "DISABLE_WP_CRON") {
		t.Error("wp-config template must contain DISABLE_WP_CRON")
	}
	// DISABLE_WP_CRON must appear before require_once wp-settings.php
	disableIdx := strings.Index(m.Files[0].Template, "DISABLE_WP_CRON")
	requireIdx := strings.Index(m.Files[0].Template, "require_once ABSPATH")
	if disableIdx < 0 || requireIdx < 0 || disableIdx >= requireIdx {
		t.Error("DISABLE_WP_CRON must appear before require_once ABSPATH in wp-config template")
	}

	// migration 000130: Redis block must be in setup, before sentinel touch
	if !strings.Contains(m.Setup, "REDIS_AVAILABLE") {
		t.Error("setup must contain REDIS_AVAILABLE guard for Redis object cache")
	}
	redisIdx := strings.Index(m.Setup, "REDIS_AVAILABLE")
	touchIdx := strings.Index(m.Setup, wantTouch)
	if redisIdx < 0 || touchIdx < 0 || redisIdx >= touchIdx {
		t.Error("REDIS_AVAILABLE block must appear before sentinel touch in setup")
	}

	// sentinel must be the LAST non-empty line of setup
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}

	// migration 000130: cron must have exactly 1 entry for wp-cli
	if len(m.Cron) != 1 {
		t.Errorf("cron: want 1 entry, got %d", len(m.Cron))
	} else {
		c := m.Cron[0]
		if c.Schedule != "*/15 * * * *" {
			t.Errorf("cron[0].schedule: want %q, got %q", "*/15 * * * *", c.Schedule)
		}
		if !strings.Contains(c.Command, "wp cron event run") {
			t.Errorf("cron[0].command must contain 'wp cron event run', got: %q", c.Command)
		}
		if !strings.Contains(c.Command, "{{ docroot }}") {
			t.Errorf("cron[0].command must contain '{{ docroot }}' placeholder, got: %q", c.Command)
		}
	}

	// TenantView must not expose setup or files
	tv := m.TenantView()
	b, err := json.Marshal(tv)
	if err != nil {
		t.Fatalf("json.Marshal(TenantView) failed: %v", err)
	}
	js := string(b)
	for _, forbidden := range []string{"setup", "files"} {
		if strings.Contains(js, `"`+forbidden+`"`) {
			t.Errorf("TenantView JSON must not contain %q key; got: %s", forbidden, js)
		}
	}
}

// TestWordPressMigration130_DB reads the live wordpress manifest from the
// migrated test DB (migration 000130) and verifies all post-130 assertions.
// Skips when DATABASE_URL is not set or the DB is unreachable.
func TestWordPressMigration130_DB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5433/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping DB test: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping DB test: postgres unreachable: %v", err)
	}

	var manifestJSON string
	err = db.QueryRow(`SELECT manifest::text FROM app_catalog WHERE slug = 'wordpress'`).Scan(&manifestJSON)
	if err != nil {
		t.Fatalf("query app_catalog for wordpress: %v", err)
	}

	m, err := Parse([]byte(manifestJSON))
	if err != nil {
		t.Fatalf("Parse manifest from DB failed: %v", err)
	}

	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	// cron: exactly 1 entry, command contains wp cron event run
	if len(m.Cron) != 1 {
		t.Errorf("cron: want 1 entry, got %d", len(m.Cron))
	} else if !strings.Contains(m.Cron[0].Command, "wp cron event run") {
		t.Errorf("cron[0].command must contain 'wp cron event run', got: %q", m.Cron[0].Command)
	}

	// wp-config template must contain DISABLE_WP_CRON
	if len(m.Files) == 0 || !strings.Contains(m.Files[0].Template, "DISABLE_WP_CRON") {
		t.Error("wp-config template must contain DISABLE_WP_CRON")
	}

	// setup must contain REDIS_AVAILABLE
	if !strings.Contains(m.Setup, "REDIS_AVAILABLE") {
		t.Error("setup must contain REDIS_AVAILABLE")
	}

	// sentinel must be the LAST non-empty line of setup
	const wantTouch = `touch "$DOCROOT/.phpanel-wp-installed"`
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup must contain sentinel touch %q", wantTouch)
	}
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// TestWordPressMigration132_Seed validates the post-132 manifest constant directly
// (without a DB connection) — Parse+Validate must pass and the setup script must
// contain WP_REDIS_USERNAME/PASSWORD before wp redis enable and the sentinel last.
func TestWordPressMigration132_Seed(t *testing.T) {
	m, err := Parse([]byte(wordpressManifestJSON132))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantUsername = `WP_REDIS_USERNAME`
		wantPassword = `WP_REDIS_PASSWORD`
		wantEnable   = `wp redis enable`
		wantTouch    = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000132: both ACL constants must be present
	if !strings.Contains(m.Setup, wantUsername) {
		t.Error("setup must contain WP_REDIS_USERNAME")
	}
	if !strings.Contains(m.Setup, wantPassword) {
		t.Error("setup must contain WP_REDIS_PASSWORD")
	}

	// WP_REDIS_USERNAME must appear BEFORE wp redis enable
	usernameIdx := strings.Index(m.Setup, wantUsername)
	enableIdx := strings.Index(m.Setup, wantEnable)
	if usernameIdx < 0 || enableIdx < 0 || usernameIdx >= enableIdx {
		t.Errorf("WP_REDIS_USERNAME (%d) must appear before wp redis enable (%d)", usernameIdx, enableIdx)
	}

	// sentinel must be LAST non-empty line
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// TestWordPressMigration132_DB reads the live wordpress manifest from the migrated
// test DB (migration 000132) and verifies all post-132 assertions.
// Skips when DATABASE_URL is not set, the DB is unreachable, or the DB is beyond migration 132.
func TestWordPressMigration132_DB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5433/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping DB test: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping DB test: postgres unreachable: %v", err)
	}

	// Skip if the DB has been migrated beyond 132 — the WP_REDIS_USERNAME assertion
	// only holds at exactly migration 132; migration 133 removes that line.
	var dbVersion int
	if scanErr := db.QueryRow(`SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&dbVersion); scanErr == nil {
		if dbVersion > 132 {
			t.Skipf("DB beyond migration 132 (at %d) — WP_REDIS_USERNAME assertion moved to TestWordPressMigration133_DB", dbVersion)
		}
	}

	var manifestJSON string
	err = db.QueryRow(`SELECT manifest::text FROM app_catalog WHERE slug = 'wordpress'`).Scan(&manifestJSON)
	if err != nil {
		t.Fatalf("query app_catalog for wordpress: %v", err)
	}

	m, err := Parse([]byte(manifestJSON))
	if err != nil {
		t.Fatalf("Parse manifest from DB failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantUsername = `WP_REDIS_USERNAME`
		wantPassword = `WP_REDIS_PASSWORD`
		wantEnable   = `wp redis enable`
		wantTouch    = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000132: both ACL constants must be present
	if !strings.Contains(m.Setup, wantUsername) {
		t.Error("setup must contain WP_REDIS_USERNAME")
	}
	if !strings.Contains(m.Setup, wantPassword) {
		t.Error("setup must contain WP_REDIS_PASSWORD")
	}

	// WP_REDIS_USERNAME must appear BEFORE wp redis enable
	usernameIdx := strings.Index(m.Setup, wantUsername)
	enableIdx := strings.Index(m.Setup, wantEnable)
	if usernameIdx < 0 || enableIdx < 0 || usernameIdx >= enableIdx {
		t.Errorf("WP_REDIS_USERNAME (%d) must appear before wp redis enable (%d)", usernameIdx, enableIdx)
	}

	// sentinel must be LAST non-empty line
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup must contain sentinel touch %q", wantTouch)
	}
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// TestWordPressMigration133_Seed validates the post-133 manifest constant directly
// (without a DB connection) — Parse+Validate must pass and the setup script must
// use array-form WP_REDIS_PASSWORD (no WP_REDIS_USERNAME) with --raw, before wp redis enable,
// and the sentinel must be the last line.
func TestWordPressMigration133_Seed(t *testing.T) {
	m, err := Parse([]byte(wordpressManifestJSON133))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantPassword  = `WP_REDIS_PASSWORD`
		wantArrayForm = `['$REDIS_USER', '$REDIS_PASSWORD']`
		wantEnable    = `wp redis enable`
		wantTouch     = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000133: WP_REDIS_USERNAME must be GONE
	if strings.Contains(m.Setup, "WP_REDIS_USERNAME") {
		t.Error("setup must NOT contain WP_REDIS_USERNAME (removed in migration 133)")
	}

	// WP_REDIS_PASSWORD must still be present
	if !strings.Contains(m.Setup, wantPassword) {
		t.Error("setup must contain WP_REDIS_PASSWORD")
	}

	// array form of credentials must be present
	if !strings.Contains(m.Setup, wantArrayForm) {
		t.Errorf("setup must contain array-form credential %q", wantArrayForm)
	}

	// --raw flag must be present (writes PHP array literal, not a quoted string)
	if !strings.Contains(m.Setup, "--raw") {
		t.Error("setup must contain --raw flag for array-form WP_REDIS_PASSWORD")
	}

	// WP_REDIS_PASSWORD must appear BEFORE wp redis enable
	passwordIdx := strings.Index(m.Setup, wantPassword)
	enableIdx := strings.Index(m.Setup, wantEnable)
	if passwordIdx < 0 || enableIdx < 0 || passwordIdx >= enableIdx {
		t.Errorf("WP_REDIS_PASSWORD (%d) must appear before wp redis enable (%d)", passwordIdx, enableIdx)
	}

	// sentinel must be LAST non-empty line
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// wordpressManifestJSON134 is the canonical manifest for WordPress 6.8.2 post-migration 000134.
// It replaces `wp redis enable` with a direct drop-in copy of object-cache.php, and adds
// WP_REDIS_SELECTIVE_FLUSH=true so only prefixed keys are invalidated on flush.
const wordpressManifestJSON134 = `{"slug":"wordpress","name":"WordPress","version":"6.8.2","category":"cms","icon":"wordpress","description":"The world's most popular CMS — installs WordPress with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://wordpress.org/wordpress-6.8.2.tar.gz","sha256":"d85a72e392bfe866816b3c2ebc6a44699072aa50cc3a620f1c4ed2f13b645e2b","strip_components":1},"inputs":[{"key":"title","label":"Site title","type":"text","required":true},{"key":"admin_user","label":"Admin username","type":"text","required":true,"default":"admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"sizing":{"default":"small","presets":[{"level":"small","note":"Up to ~10k visits/mo.","apply":{}},{"level":"medium","note":"~10-100k visits/mo.","apply":{}},{"level":"high","note":"100k+ visits/mo.","apply":{}}]},"env":{"PATH":"/usr/local/bin:/usr/bin:/bin"},"files":[{"path":"wp-config.php","template":"<?php\ndefine( 'DB_NAME', '{{ db.name }}' );\ndefine( 'DB_USER', '{{ db.user }}' );\ndefine( 'DB_PASSWORD', '{{ db.password }}' );\ndefine( 'DB_HOST', '{{ db.host }}' );\ndefine( 'DB_CHARSET', 'utf8mb4' );\ndefine( 'DB_COLLATE', '' );\n$table_prefix = '{{ db.table_prefix }}';\ndefine( 'AUTH_KEY',         '%%AUTH_KEY%%' );\ndefine( 'SECURE_AUTH_KEY',  '%%SECURE_AUTH_KEY%%' );\ndefine( 'LOGGED_IN_KEY',    '%%LOGGED_IN_KEY%%' );\ndefine( 'NONCE_KEY',        '%%NONCE_KEY%%' );\ndefine( 'AUTH_SALT',        '%%AUTH_SALT%%' );\ndefine( 'SECURE_AUTH_SALT', '%%SECURE_AUTH_SALT%%' );\ndefine( 'LOGGED_IN_SALT',   '%%LOGGED_IN_SALT%%' );\ndefine( 'NONCE_SALT',       '%%NONCE_SALT%%' );\ndefine( 'WP_DEBUG', false );\ndefine( 'WPLANG', 'en_US' );\nif ( ! defined( 'ABSPATH' ) ) { define( 'ABSPATH', __DIR__ . '/' ); }\ndefine( 'DISABLE_WP_CRON', true );\nrequire_once ABSPATH . 'wp-settings.php';\n"}],"setup":"set -e\ncommand -v wp >/dev/null 2>&1 || { echo 'wp-cli not found on node'; exit 1; }\nfor name in AUTH_KEY SECURE_AUTH_KEY LOGGED_IN_KEY NONCE_KEY AUTH_SALT SECURE_AUTH_SALT LOGGED_IN_SALT NONCE_SALT; do\n  val=$(openssl rand -hex 32)\n  sed -i \"s|%%${name}%%|${val}|\" \"$DOCROOT/wp-config.php\"\ndone\nchmod 640 \"$DOCROOT/wp-config.php\"\nwp core install --path=\"$DOCROOT\" --url=\"$SITE_URL\" --title=\"$INPUT_TITLE\" --admin_user=\"$INPUT_ADMIN_USER\" --admin_email=\"$INPUT_ADMIN_EMAIL\" --admin_password=\"$INPUT_ADMIN_PASSWORD\" --skip-email\nif [ \"$REDIS_AVAILABLE\" = \"true\" ]; then\n  wp plugin install redis-cache --activate --path=\"$DOCROOT\" || true\n  if [ -n \"$REDIS_SOCKET\" ]; then\n    wp config set WP_REDIS_PATH \"$REDIS_SOCKET\" --path=\"$DOCROOT\" || true\n  else\n    wp config set WP_REDIS_HOST \"$REDIS_HOST\" --path=\"$DOCROOT\" || true\n    wp config set WP_REDIS_PORT \"$REDIS_PORT\" --raw --path=\"$DOCROOT\" || true\n  fi\n  wp config set WP_REDIS_PREFIX \"$REDIS_PREFIX\" --path=\"$DOCROOT\" || true\n  [ -n \"$REDIS_USER\" ] && wp config set WP_REDIS_PASSWORD \"['$REDIS_USER', '$REDIS_PASSWORD']\" --raw --path=\"$DOCROOT\" || true\n  wp config set WP_REDIS_SELECTIVE_FLUSH true --raw --path=\"$DOCROOT\" || true\n  cp \"$DOCROOT/wp-content/plugins/redis-cache/includes/object-cache.php\" \"$DOCROOT/wp-content/object-cache.php\" 2>/dev/null || true\nfi\ntouch \"$DOCROOT/.phpanel-wp-installed\"\n","cron":[{"schedule":"*/15 * * * *","command":"/usr/local/bin/wp cron event run --due-now --path={{ docroot }}","comment":"WordPress scheduled tasks (auto-created)"}],"success":{"installed_marker":".phpanel-wp-installed","url_template":"{{ site.url }}/wp-admin/"}}`

// TestWordPressMigration134_Seed validates the post-134 manifest constant directly
// (without a DB connection) — Parse+Validate must pass and the setup script must
// use drop-in copy instead of wp redis enable, include WP_REDIS_SELECTIVE_FLUSH,
// and the sentinel must be the last line.
func TestWordPressMigration134_Seed(t *testing.T) {
	m, err := Parse([]byte(wordpressManifestJSON134))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantSelectiveFlush = `WP_REDIS_SELECTIVE_FLUSH`
		wantDropIn         = `wp-content/object-cache.php`
		wantTouch          = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000134: WP_REDIS_SELECTIVE_FLUSH must be present
	if !strings.Contains(m.Setup, wantSelectiveFlush) {
		t.Error("setup must contain WP_REDIS_SELECTIVE_FLUSH")
	}

	// migration 000134: drop-in copy must be present
	if !strings.Contains(m.Setup, wantDropIn) {
		t.Errorf("setup must contain drop-in copy to %q", wantDropIn)
	}

	// migration 000134: wp redis enable must be GONE
	if strings.Contains(m.Setup, "wp redis enable") {
		t.Error("setup must NOT contain 'wp redis enable' (replaced by drop-in copy in migration 134)")
	}

	// sentinel must be LAST non-empty line
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// TestWordPressMigration133_DB reads the live wordpress manifest from the migrated
// test DB (migration 000133) and verifies all post-133 assertions:
// WP_REDIS_USERNAME removed, array-form WP_REDIS_PASSWORD present before wp redis enable,
// and sentinel is the last non-empty line.
// Skips when DATABASE_URL is not set, the DB is unreachable, or the DB is beyond migration 133.
func TestWordPressMigration133_DB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5433/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping DB test: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping DB test: postgres unreachable: %v", err)
	}

	// Skip if the DB has been migrated beyond 133 — the wp redis enable assertion
	// only holds at exactly migration 133; migration 134 removes that line.
	var dbVersion int
	if scanErr := db.QueryRow(`SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&dbVersion); scanErr == nil {
		if dbVersion > 133 {
			t.Skipf("DB beyond migration 133 (at %d) — wp redis enable assertion moved to TestWordPressMigration134_DB", dbVersion)
		}
	}

	var manifestJSON string
	err = db.QueryRow(`SELECT manifest::text FROM app_catalog WHERE slug = 'wordpress'`).Scan(&manifestJSON)
	if err != nil {
		t.Fatalf("query app_catalog for wordpress: %v", err)
	}

	m, err := Parse([]byte(manifestJSON))
	if err != nil {
		t.Fatalf("Parse manifest from DB failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantArrayForm = `['$REDIS_USER', '$REDIS_PASSWORD']`
		wantEnable    = `wp redis enable`
		wantTouch     = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000133: WP_REDIS_USERNAME must be GONE
	if strings.Contains(m.Setup, "WP_REDIS_USERNAME") {
		t.Error("setup must NOT contain WP_REDIS_USERNAME (removed in migration 133)")
	}

	// array form of credentials must be present
	if !strings.Contains(m.Setup, wantArrayForm) {
		t.Errorf("setup must contain array-form credential %q", wantArrayForm)
	}

	// array form must appear BEFORE wp redis enable
	arrayIdx := strings.Index(m.Setup, wantArrayForm)
	enableIdx := strings.Index(m.Setup, wantEnable)
	if arrayIdx < 0 || enableIdx < 0 || arrayIdx >= enableIdx {
		t.Errorf("array-form WP_REDIS_PASSWORD (%d) must appear before wp redis enable (%d)", arrayIdx, enableIdx)
	}

	// sentinel must be LAST non-empty line
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup must contain sentinel touch %q", wantTouch)
	}
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}

// TestWordPressMigration134_DB reads the live wordpress manifest from the migrated
// test DB (migration 000134) and verifies all post-134 assertions:
// drop-in copy of object-cache.php replaces wp redis enable, WP_REDIS_SELECTIVE_FLUSH added,
// and sentinel is the last non-empty line.
// Skips when DATABASE_URL is not set or the DB is unreachable.
func TestWordPressMigration134_DB(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5433/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping DB test: %v", err)
	}
	defer db.Close() //nolint:errcheck
	if err := db.Ping(); err != nil {
		t.Skipf("skipping DB test: postgres unreachable: %v", err)
	}

	var manifestJSON string
	err = db.QueryRow(`SELECT manifest::text FROM app_catalog WHERE slug = 'wordpress'`).Scan(&manifestJSON)
	if err != nil {
		t.Fatalf("query app_catalog for wordpress: %v", err)
	}

	m, err := Parse([]byte(manifestJSON))
	if err != nil {
		t.Fatalf("Parse manifest from DB failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	const (
		wantSelectiveFlush = `WP_REDIS_SELECTIVE_FLUSH`
		wantDropIn         = `wp-content/object-cache.php`
		wantTouch          = `touch "$DOCROOT/.phpanel-wp-installed"`
	)

	// migration 000134: WP_REDIS_SELECTIVE_FLUSH must be present
	if !strings.Contains(m.Setup, wantSelectiveFlush) {
		t.Error("setup must contain WP_REDIS_SELECTIVE_FLUSH")
	}

	// migration 000134: drop-in copy must be present
	if !strings.Contains(m.Setup, wantDropIn) {
		t.Errorf("setup must contain drop-in copy to %q", wantDropIn)
	}

	// migration 000134: wp redis enable must be GONE
	if strings.Contains(m.Setup, "wp redis enable") {
		t.Error("setup must NOT contain 'wp redis enable' (replaced by drop-in copy in migration 134)")
	}

	// sentinel must be LAST non-empty line
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup must contain sentinel touch %q", wantTouch)
	}
	setupLines := strings.Split(strings.TrimRight(m.Setup, "\n"), "\n")
	lastLine := setupLines[len(setupLines)-1]
	if lastLine != wantTouch {
		t.Errorf("sentinel touch must be the last line of setup, got: %q", lastLine)
	}
}
