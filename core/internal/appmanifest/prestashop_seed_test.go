package appmanifest

import (
	"encoding/json"
	"strings"
	"testing"
)

// prestashopManifestJSON is the canonical manifest for PrestaShop 8.2.0.
// It is identical (modulo SQL single-quote doubling) to the JSON stored in
// migration 000129_seed_prestashop_app.up.sql. If Validate() fails here,
// the migration JSON is wrong too.
const prestashopManifestJSON = `{"slug":"prestashop","name":"PrestaShop","version":"8.2.0","category":"ecommerce","icon":"prestashop","description":"A leading open-source e-commerce platform — installs PrestaShop with an auto-provisioned database.","requirements":{"database":{"engine":"mariadb","required":true,"shared":true}},"fetch":{"url":"https://github.com/PrestaShop/PrestaShop/releases/download/8.2.0/prestashop_8.2.0.zip","sha256":"d512d05ffa30dcde9819b6a867694fa24b447ae32acaded6cce9d19472bc9cd1","strip_components":0},"inputs":[{"key":"shop_name","label":"Shop name","type":"text","required":true},{"key":"admin_firstname","label":"Admin first name","type":"text","required":true,"default":"Shop"},{"key":"admin_lastname","label":"Admin last name","type":"text","required":true,"default":"Admin"},{"key":"admin_email","label":"Admin email","type":"email","required":true},{"key":"admin_password","label":"Admin password","type":"password","required":true,"secret":true}],"env":{"PATH":"/usr/local/bin:/usr/bin:/bin","DB_TABLE_PREFIX":"{{db.table_prefix}}"},"setup":"set -e\ncommand -v php8.3 >/dev/null 2>&1 || { echo 'php8.3 not found on node'; exit 1; }\ncd \"$DOCROOT\"\nphp8.3 -r '$z=new ZipArchive; if($z->open(\"prestashop.zip\")!==true){fwrite(STDERR,\"open prestashop.zip failed\\n\");exit(1);} $z->extractTo(\".\"); $z->close();'\nrm -f prestashop.zip index.php Install_PrestaShop.html\nphp8.3 install/index_cli.php \\\n  --domain=\"$SITE_DOMAIN\" --db_server=\"$DB_HOST\" --db_name=\"$DB_NAME\" \\\n  --db_user=\"$DB_USER\" --db_password=\"$DB_PASSWORD\" --prefix=\"$DB_TABLE_PREFIX\" \\\n  --name=\"$INPUT_SHOP_NAME\" --firstname=\"$INPUT_ADMIN_FIRSTNAME\" --lastname=\"$INPUT_ADMIN_LASTNAME\" \\\n  --email=\"$INPUT_ADMIN_EMAIL\" --password=\"$INPUT_ADMIN_PASSWORD\" \\\n  --language=en --country=us --ssl=1 --rewrite=1 --fixtures=0\nrm -rf install\nADMINDIR=\"admin_$(openssl rand -hex 4)\"\n[ -d admin ] && mv admin \"$ADMINDIR\"\ntouch \"$DOCROOT/.phpanel-prestashop-installed\"\n","cron":[],"success":{"installed_marker":".phpanel-prestashop-installed","url_template":"{{ site.url }}"}}`

func TestPrestaShopSeedManifest(t *testing.T) {
	m, err := Parse([]byte(prestashopManifestJSON))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if err := m.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	if m.Slug != "prestashop" {
		t.Errorf("slug: want %q, got %q", "prestashop", m.Slug)
	}

	if m.Version != "8.2.0" {
		t.Errorf("version: want %q, got %q", "8.2.0", m.Version)
	}

	if m.Category != "ecommerce" {
		t.Errorf("category: want %q, got %q", "ecommerce", m.Category)
	}

	if len(m.Inputs) != 5 {
		t.Errorf("inputs: want 5, got %d", len(m.Inputs))
	}

	if m.Requirements.Database == nil || !m.Requirements.Database.Required {
		t.Error("requirements.database.required must be true")
	}

	if m.Requirements.Database == nil || !m.Requirements.Database.Shared {
		t.Error("requirements.database.shared must be true")
	}

	if m.Requirements.Database == nil || m.Requirements.Database.Engine != "mariadb" {
		t.Errorf("requirements.database.engine: want mariadb, got %q", m.Requirements.Database.Engine)
	}

	if !strings.HasPrefix(m.Fetch.URL, "https://") {
		t.Errorf("fetch.url must start with https://, got %q", m.Fetch.URL)
	}

	const wantSHA256 = "d512d05ffa30dcde9819b6a867694fa24b447ae32acaded6cce9d19472bc9cd1"
	if m.Fetch.SHA256 != wantSHA256 {
		t.Errorf("fetch.sha256: want %q, got %q", wantSHA256, m.Fetch.SHA256)
	}
	if len(m.Fetch.SHA256) != 64 {
		t.Errorf("fetch.sha256 must be 64 hex chars, got %d", len(m.Fetch.SHA256))
	}

	if m.Fetch.StripComponents != 0 {
		t.Errorf("fetch.strip_components: want 0 (nested zip), got %d", m.Fetch.StripComponents)
	}

	// setup script must use php8.3 and ZipArchive for the nested zip
	if !strings.Contains(m.Setup, "php8.3") {
		t.Error("setup script must reference php8.3")
	}
	if !strings.Contains(m.Setup, "ZipArchive") {
		t.Error("setup script must use ZipArchive to extract the nested prestashop.zip")
	}

	// setup must contain the sentinel touch as the last setup line
	const wantMarker = ".phpanel-prestashop-installed"
	if m.Success.InstalledMarker != wantMarker {
		t.Errorf("success.installed_marker: want %q, got %q", wantMarker, m.Success.InstalledMarker)
	}
	const wantTouch = `touch "$DOCROOT/.phpanel-prestashop-installed"`
	if !strings.Contains(m.Setup, wantTouch) {
		t.Errorf("setup script must contain sentinel touch line %q", wantTouch)
	}

	// cron must be empty — PrestaShop has no clean CLI task runner in 8.2
	if len(m.Cron) != 0 {
		t.Errorf("cron: want [] (no clean CLI runner in PS 8.2), got %d entries", len(m.Cron))
	}

	// env must expose DB_TABLE_PREFIX via db.table_prefix template variable
	if v, ok := m.Env["DB_TABLE_PREFIX"]; !ok || !strings.Contains(v, "db.table_prefix") {
		t.Errorf("env[DB_TABLE_PREFIX] must reference {{db.table_prefix}}, got %q", v)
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
