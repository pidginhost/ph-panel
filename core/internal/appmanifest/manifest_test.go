package appmanifest

import (
	"encoding/json"
	"strings"
	"testing"
)

// minimalValidManifest returns a Manifest that passes Validate().
func minimalValidManifest() Manifest {
	return Manifest{
		Slug:    "my-app",
		Name:    "My App",
		Version: "1.0.0",
		Fetch: Fetch{
			URL:             "https://example.com/app.tar.gz",
			SHA256:          "a3f5c2d4e6b8091234567890abcdef1234567890abcdef1234567890abcdef12",
			StripComponents: 0,
		},
		Setup: "#!/bin/bash\necho hello",
	}
}

func TestValidateAcceptsGoodManifest(t *testing.T) {
	m := minimalValidManifest()
	if err := m.Validate(); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
}

func TestValidateRejectsNonHTTPSFetch(t *testing.T) {
	m := minimalValidManifest()
	m.Fetch.URL = "http://example.com/app.tar.gz"
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for non-https fetch URL, got nil")
	}
}

func TestValidateRejectsBadSHA256(t *testing.T) {
	cases := []struct {
		name   string
		sha256 string
	}{
		{"empty", ""},
		{"too short (63 chars)", "a3f5c2d4e6b8091234567890abcdef1234567890abcdef1234567890abcde1"},
		{"too long (65 chars)", "a3f5c2d4e6b8091234567890abcdef1234567890abcdef1234567890abcdef123"},
		{"uppercase", "A3F5C2D4E6B8091234567890ABCDEF1234567890ABCDEF1234567890ABCDEF12"},
		{"non-hex", "z3f5c2d4e6b8091234567890abcdef1234567890abcdef1234567890abcdef12"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := minimalValidManifest()
			m.Fetch.SHA256 = tc.sha256
			if err := m.Validate(); err == nil {
				t.Fatalf("expected error for sha256=%q, got nil", tc.sha256)
			}
		})
	}
}

func TestValidateRejectsBadSlug(t *testing.T) {
	cases := []string{
		"",
		" ",
		"My-App",   // uppercase
		"-bad",     // leading dash
		"bad slug", // space
		"bad!slug", // special char
	}
	for _, s := range cases {
		m := minimalValidManifest()
		m.Slug = s
		if err := m.Validate(); err == nil {
			t.Errorf("expected error for slug=%q, got nil", s)
		}
	}
}

func TestValidateRejectsNegativeStrip(t *testing.T) {
	m := minimalValidManifest()
	m.Fetch.StripComponents = -1
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for negative strip_components, got nil")
	}
}

func TestValidateRejectsSelectWithoutOptions(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "plan", Label: "Plan", Type: "select", Required: true},
	}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for select input without options, got nil")
	}

	// radio must also have options
	m2 := minimalValidManifest()
	m2.Inputs = []InputField{
		{Key: "tier", Label: "Tier", Type: "radio", Required: true},
	}
	if err := m2.Validate(); err == nil {
		t.Fatal("expected error for radio input without options, got nil")
	}
}

func TestValidateInputsRequired(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "admin_email", Label: "Admin Email", Type: "email", Required: true},
		{Key: "title", Label: "Title", Type: "text", Required: false},
	}

	// Missing required field → error on admin_email
	errs := m.ValidateInputs(map[string]string{})
	if !errs.HasErrors() {
		t.Fatal("expected validation errors for missing required field, got none")
	}
	if errs["admin_email"] == "" {
		t.Error("expected error for admin_email, got none")
	}

	// Provided required field → no error
	errs2 := m.ValidateInputs(map[string]string{"admin_email": "test@example.com"})
	if errs2.HasErrors() {
		t.Fatalf("expected no errors when required field provided, got: %v", errs2)
	}
}

func TestValidateInputsEmailAndOption(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "email", Label: "Email", Type: "email", Required: false},
		{Key: "plan", Label: "Plan", Type: "select", Required: false, Options: []InputOption{
			{Value: "basic", Label: "Basic"},
			{Value: "pro", Label: "Pro"},
		}},
	}

	// Bad email format
	errs := m.ValidateInputs(map[string]string{"email": "not-an-email"})
	if errs["email"] == "" {
		t.Error("expected error for bad email, got none")
	}

	// Value not in options
	errs2 := m.ValidateInputs(map[string]string{"plan": "enterprise"})
	if errs2["plan"] == "" {
		t.Error("expected error for value not in options, got none")
	}

	// Valid values → no errors
	errs3 := m.ValidateInputs(map[string]string{
		"email": "user@example.com",
		"plan":  "basic",
	})
	if errs3.HasErrors() {
		t.Fatalf("expected no errors for valid inputs, got: %v", errs3)
	}
}

func TestCleanInputsDropsUndeclaredKeys(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "site_title", Label: "Site Title", Type: "text", Required: true},
		{Key: "lang", Label: "Language", Type: "text", Required: false, Default: "en"},
	}

	submitted := map[string]string{
		"site_title":    "My Blog",
		"lang":          "fr",
		"__evil_inject": "bad", // undeclared — must be dropped
	}

	out := m.CleanInputs(submitted)

	// declared keys present with submitted values
	if out["site_title"] != "My Blog" {
		t.Errorf("CleanInputs: site_title want %q, got %q", "My Blog", out["site_title"])
	}
	if out["lang"] != "fr" {
		t.Errorf("CleanInputs: lang want %q, got %q", "fr", out["lang"])
	}

	// undeclared key must not appear
	if _, exists := out["__evil_inject"]; exists {
		t.Error("CleanInputs: undeclared key __evil_inject must be dropped")
	}

	// length must equal number of declared inputs
	if len(out) != 2 {
		t.Errorf("CleanInputs: want 2 entries, got %d: %v", len(out), out)
	}
}

func TestCleanInputsMissingOptionalUsesDefault(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "site_title", Label: "Site Title", Type: "text", Required: true},
		{Key: "lang", Label: "Language", Type: "text", Required: false, Default: "en"},
		{Key: "no_default", Label: "No Default", Type: "text", Required: false},
	}

	// Only provide the required field; optional fields absent.
	out := m.CleanInputs(map[string]string{"site_title": "Hello"})

	if out["site_title"] != "Hello" {
		t.Errorf("CleanInputs: site_title want %q, got %q", "Hello", out["site_title"])
	}
	// lang has a default — must be set to "en"
	if out["lang"] != "en" {
		t.Errorf("CleanInputs: lang want default %q, got %q", "en", out["lang"])
	}
	// no_default has no default — must not appear in output
	if _, exists := out["no_default"]; exists {
		t.Error("CleanInputs: key with no default and no submitted value must not appear in output")
	}
}

func TestCleanInputsSubmittedValueWinsOverDefault(t *testing.T) {
	m := minimalValidManifest()
	m.Inputs = []InputField{
		{Key: "lang", Label: "Language", Type: "text", Required: false, Default: "en"},
	}

	out := m.CleanInputs(map[string]string{"lang": "de"})

	if out["lang"] != "de" {
		t.Errorf("CleanInputs: submitted value should win over default; want %q, got %q", "de", out["lang"])
	}
}

func TestResolveSizingFallsBackToDefault(t *testing.T) {
	m := minimalValidManifest()
	m.Sizing = &Sizing{
		Default: "medium",
		Presets: []SizingPreset{
			{Level: "small", Note: "Small", Apply: map[string]string{"memory": "256m"}},
			{Level: "medium", Note: "Medium", Apply: map[string]string{"memory": "512m"}},
			{Level: "large", Note: "Large", Apply: map[string]string{"memory": "1g"}},
		},
	}

	// Exact match
	apply := m.ResolveSizing("large")
	if apply["memory"] != "1g" {
		t.Errorf("expected 1g for large, got %v", apply["memory"])
	}

	// Empty level → falls back to default ("medium")
	apply2 := m.ResolveSizing("")
	if apply2["memory"] != "512m" {
		t.Errorf("expected 512m for default (medium), got %v", apply2["memory"])
	}

	// Unknown level → falls back to first preset
	apply3 := m.ResolveSizing("xlarge")
	if apply3["memory"] != "256m" {
		t.Errorf("expected 256m (first preset fallback) for unknown level, got %v", apply3["memory"])
	}

	// No sizing → nil
	m2 := minimalValidManifest()
	if m2.ResolveSizing("small") != nil {
		t.Error("expected nil for manifest without sizing")
	}
}

func TestValidateSharedRequiresPrefix(t *testing.T) {
	// With table_prefix in a file template → valid
	m := minimalValidManifest()
	m.Requirements.Database = &DatabaseReq{Engine: "mysql", Required: true, Shared: true}
	m.Files = []FileTemplate{
		{Path: "wp-config.php", Template: "CREATE TABLE {{ db.table_prefix }}posts (id INT);"},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("expected no error with table_prefix in template, got: %v", err)
	}

	// Without table_prefix → error mentioning table_prefix
	m2 := minimalValidManifest()
	m2.Requirements.Database = &DatabaseReq{Engine: "mysql", Required: true, Shared: true}
	m2.Files = []FileTemplate{
		{Path: "wp-config.php", Template: "CREATE TABLE posts (id INT);"},
	}
	err := m2.Validate()
	if err == nil {
		t.Fatal("expected error when table_prefix missing from templates, got nil")
	}
	if !strings.Contains(err.Error(), "table_prefix") {
		t.Errorf("error should mention table_prefix, got: %v", err)
	}

	// With table_prefix in env value → valid
	m3 := minimalValidManifest()
	m3.Requirements.Database = &DatabaseReq{Engine: "mysql", Required: true, Shared: true}
	m3.Env = map[string]string{"TABLE_PREFIX": "{{db.table_prefix}}"}
	if err := m3.Validate(); err != nil {
		t.Fatalf("expected no error with table_prefix in env, got: %v", err)
	}
}

func TestValidateSharedRequiresRequired(t *testing.T) {
	m := minimalValidManifest()
	m.Requirements.Database = &DatabaseReq{Engine: "mysql", Required: false, Shared: true}
	err := m.Validate()
	if err == nil {
		t.Fatal("expected error when shared=true but required=false, got nil")
	}
	if !strings.Contains(err.Error(), "database.required=true") {
		t.Errorf("error should mention database.required=true, got: %v", err)
	}
}

func TestTenantViewExposesDBEngineAndShareable(t *testing.T) {
	m := Manifest{
		Slug: "wordpress", Name: "WordPress", Version: "6.5",
		Requirements: Requirements{
			Database: &DatabaseReq{Engine: "mariadb", Required: true, Shared: true},
		},
	}
	v := m.TenantView()
	if !v.NeedsDB {
		t.Error("expected NeedsDB=true for wordpress manifest")
	}
	if v.DBEngine != "mariadb" {
		t.Errorf("expected DBEngine=%q, got %q", "mariadb", v.DBEngine)
	}
	if !v.DBShareable {
		t.Error("expected DBShareable=true when database.shared=true")
	}

	// Engine defaults to mariadb when blank but DB is required.
	m2 := Manifest{
		Slug: "wordpress2", Name: "WP2", Version: "6.5",
		Requirements: Requirements{
			Database: &DatabaseReq{Engine: "", Required: true, Shared: false},
		},
	}
	v2 := m2.TenantView()
	if v2.DBEngine != "mariadb" {
		t.Errorf("expected DBEngine to default to %q when blank, got %q", "mariadb", v2.DBEngine)
	}
	if v2.DBShareable {
		t.Error("expected DBShareable=false when database.shared=false")
	}

	// No-DB app: engine empty, not shareable.
	m3 := Manifest{Slug: "static", Name: "Static", Version: "1"}
	v3 := m3.TenantView()
	if v3.NeedsDB {
		t.Error("expected NeedsDB=false for no-DB app")
	}
	if v3.DBEngine != "" {
		t.Errorf("expected DBEngine=%q for no-DB app, got %q", "", v3.DBEngine)
	}
	if v3.DBShareable {
		t.Error("expected DBShareable=false for no-DB app")
	}
}

func TestValidateCron(t *testing.T) {
	// Valid cron entry — should pass.
	m := minimalValidManifest()
	m.Cron = []CronEntry{
		{Schedule: "*/15 * * * *", Command: "/usr/local/bin/wp cron event run --due-now --path={{ docroot }}", Comment: "WP cron"},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("expected no error for valid cron entry, got: %v", err)
	}

	// Empty schedule — should error mentioning "cron".
	m2 := minimalValidManifest()
	m2.Cron = []CronEntry{
		{Schedule: "", Command: "wp cron event run"},
	}
	err2 := m2.Validate()
	if err2 == nil {
		t.Fatal("expected error for cron entry with empty schedule, got nil")
	}
	if !strings.Contains(err2.Error(), "cron") {
		t.Errorf("error for empty schedule should mention 'cron', got: %v", err2)
	}

	// Whitespace-only schedule — should error.
	m3 := minimalValidManifest()
	m3.Cron = []CronEntry{
		{Schedule: "   ", Command: "wp cron event run"},
	}
	err3 := m3.Validate()
	if err3 == nil {
		t.Fatal("expected error for cron entry with whitespace-only schedule, got nil")
	}
	if !strings.Contains(err3.Error(), "cron") {
		t.Errorf("error for whitespace schedule should mention 'cron', got: %v", err3)
	}

	// Empty command — should error mentioning "cron".
	m4 := minimalValidManifest()
	m4.Cron = []CronEntry{
		{Schedule: "* * * * *", Command: ""},
	}
	err4 := m4.Validate()
	if err4 == nil {
		t.Fatal("expected error for cron entry with empty command, got nil")
	}
	if !strings.Contains(err4.Error(), "cron") {
		t.Errorf("error for empty command should mention 'cron', got: %v", err4)
	}

	// Multiple entries — second one invalid (empty command).
	m5 := minimalValidManifest()
	m5.Cron = []CronEntry{
		{Schedule: "*/15 * * * *", Command: "wp cron event run"},
		{Schedule: "*/30 * * * *", Command: ""},
	}
	err5 := m5.Validate()
	if err5 == nil {
		t.Fatal("expected error when second cron entry has empty command, got nil")
	}
	if !strings.Contains(err5.Error(), "cron[1]") {
		t.Errorf("error should mention cron[1], got: %v", err5)
	}

	// No cron entries — should pass (field is optional).
	m6 := minimalValidManifest()
	m6.Cron = nil
	if err := m6.Validate(); err != nil {
		t.Fatalf("expected no error for manifest with no cron entries, got: %v", err)
	}
}

func TestTenantViewOmitsSecretsAndSetup(t *testing.T) {
	m := minimalValidManifest()
	m.Description = "A great app"
	m.Category = "cms"
	m.Icon = "wordpress.png"
	m.Env = map[string]string{"DB_PASS": "secret"}
	m.Inputs = []InputField{
		{Key: "site_name", Label: "Site Name", Type: "text", Required: true},
	}
	m.Sizing = &Sizing{
		Default: "small",
		Presets: []SizingPreset{
			{Level: "small", Apply: map[string]string{"memory": "256m"}},
		},
	}
	m.Requirements.Database = &DatabaseReq{Engine: "mysql", Required: true}

	tv := m.TenantView()

	// Marshal to JSON and check presence/absence of keys
	b, err := json.Marshal(tv)
	if err != nil {
		t.Fatalf("failed to marshal TenantView: %v", err)
	}
	js := string(b)

	// Must contain tenant-visible fields
	for _, want := range []string{`"inputs"`, `"sizing"`, `"slug"`, `"name"`, `"version"`} {
		if !strings.Contains(js, want) {
			t.Errorf("TenantView JSON missing key %s; json: %s", want, js)
		}
	}

	// Must NOT contain operator-internal fields
	for _, bad := range []string{`"setup"`, `"fetch"`, `"env"`} {
		if strings.Contains(js, bad) {
			t.Errorf("TenantView JSON should not contain key %s; json: %s", bad, js)
		}
	}

	// NeedsDB should be true
	if !tv.NeedsDB {
		t.Error("expected NeedsDB=true when database required")
	}

	// TenantView for manifest without DB requirement
	m2 := minimalValidManifest()
	tv2 := m2.TenantView()
	if tv2.NeedsDB {
		t.Error("expected NeedsDB=false when no database requirement")
	}
}
