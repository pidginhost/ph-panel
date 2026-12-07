package appmanifest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
)

type Manifest struct {
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Icon         string            `json:"icon,omitempty"`
	Description  string            `json:"description,omitempty"`
	Category     string            `json:"category,omitempty"`
	Requirements Requirements      `json:"requirements"`
	Fetch        Fetch             `json:"fetch"`
	Inputs       []InputField      `json:"inputs"`
	Sizing       *Sizing           `json:"sizing,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Files        []FileTemplate    `json:"files,omitempty"`
	Setup        string            `json:"setup"`
	Cron         []CronEntry       `json:"cron,omitempty"`
	Success      Success           `json:"success"`
}

type CronEntry struct {
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Comment  string `json:"comment,omitempty"`
}

type Requirements struct {
	Database      *DatabaseReq `json:"database,omitempty"`
	Runtime       *RuntimeReq  `json:"runtime,omitempty"`
	PHPExtensions []string     `json:"php_extensions,omitempty"`
	MinDiskMB     int          `json:"min_disk_mb,omitempty"`
}
type DatabaseReq struct {
	Engine   string `json:"engine"`
	Required bool   `json:"required"`
	Shared   bool   `json:"shared,omitempty"`
}
type RuntimeReq struct {
	Name       string `json:"name"`
	MinVersion string `json:"min_version"`
}
type Fetch struct {
	URL             string `json:"url"`
	SHA256          string `json:"sha256"`
	StripComponents int    `json:"strip_components"`
}
type InputField struct {
	Key        string        `json:"key"`
	Label      string        `json:"label"`
	Type       string        `json:"type"`
	Required   bool          `json:"required"`
	Default    string        `json:"default,omitempty"`
	Options    []InputOption `json:"options,omitempty"`
	Validation string        `json:"validation,omitempty"`
	Secret     bool          `json:"secret,omitempty"`
}
type InputOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}
type Sizing struct {
	Default string         `json:"default"`
	Presets []SizingPreset `json:"presets"`
}
type SizingPreset struct {
	Level string            `json:"level"`
	Note  string            `json:"note"`
	Apply map[string]string `json:"apply"`
}
type FileTemplate struct {
	Path     string `json:"path"`
	Template string `json:"template"`
}
type Success struct {
	InstalledMarker string `json:"installed_marker,omitempty"`
	URLTemplate     string `json:"url_template,omitempty"`
}

// TenantApp is the tenant-facing projection returned by GET /account/apps —
// operator-internal fields (fetch, env, files, setup, success) are omitted.
type TenantApp struct {
	Slug        string       `json:"slug"`
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Icon        string       `json:"icon,omitempty"`
	Description string       `json:"description,omitempty"`
	Category    string       `json:"category,omitempty"`
	Inputs      []InputField `json:"inputs"`
	Sizing      *Sizing      `json:"sizing,omitempty"`
	NeedsDB     bool         `json:"needs_db"`
	DBEngine    string       `json:"db_engine,omitempty"`
	DBShareable bool         `json:"db_shareable"`
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var sha256Re = regexp.MustCompile(`^[a-f0-9]{64}$`)
var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

var validInputTypes = map[string]bool{
	"text": true, "password": true, "email": true, "number": true,
	"select": true, "radio": true, "checkbox": true,
}

func Parse(b []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest: %w", err)
	}
	return m, nil
}

func (m Manifest) Validate() error {
	if strings.TrimSpace(m.Slug) == "" || strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("manifest: slug, name and version are required")
	}
	if !slugRe.MatchString(m.Slug) {
		return fmt.Errorf("manifest: slug %q must match %s", m.Slug, slugRe.String())
	}
	if strings.TrimSpace(m.Setup) == "" {
		return fmt.Errorf("manifest %s: setup script is required", m.Slug)
	}
	if !strings.HasPrefix(m.Fetch.URL, "https://") {
		return fmt.Errorf("manifest %s: fetch.url must be https", m.Slug)
	}
	if !sha256Re.MatchString(m.Fetch.SHA256) {
		return fmt.Errorf("manifest %s: fetch.sha256 must be 64 lowercase hex chars", m.Slug)
	}
	if m.Fetch.StripComponents < 0 {
		return fmt.Errorf("manifest %s: fetch.strip_components must be >= 0", m.Slug)
	}
	if m.Requirements.Database != nil && m.Requirements.Database.Shared {
		if !m.Requirements.Database.Required {
			return fmt.Errorf("manifest %s: shared database requires database.required=true", m.Slug)
		}
		if !manifestContainsTablePrefix(m) {
			return fmt.Errorf("manifest %s: shared database requires the app to template {{ db.table_prefix }} (else installs collide)", m.Slug)
		}
	}
	for i, c := range m.Cron {
		if strings.TrimSpace(c.Schedule) == "" {
			return fmt.Errorf("manifest %s: cron[%d].schedule is required", m.Slug, i)
		}
		if strings.TrimSpace(c.Command) == "" {
			return fmt.Errorf("manifest %s: cron[%d].command is required", m.Slug, i)
		}
	}
	seen := map[string]bool{}
	for _, in := range m.Inputs {
		if in.Key == "" || in.Label == "" {
			return fmt.Errorf("manifest %s: input key and label are required", m.Slug)
		}
		if seen[in.Key] {
			return fmt.Errorf("manifest %s: duplicate input key %q", m.Slug, in.Key)
		}
		seen[in.Key] = true
		if !validInputTypes[in.Type] {
			return fmt.Errorf("manifest %s: invalid input type %q for %q", m.Slug, in.Type, in.Key)
		}
		if (in.Type == "select" || in.Type == "radio") && len(in.Options) == 0 {
			return fmt.Errorf("manifest %s: input %q of type %s requires options", m.Slug, in.Key, in.Type)
		}
	}
	return nil
}

// ValidateInputs checks a tenant's submitted values against the input schema.
// Returns an empty FieldErrors when everything is valid.
func (m Manifest) ValidateInputs(in map[string]string) httputil.FieldErrors {
	errs := make(httputil.FieldErrors)
	for _, f := range m.Inputs {
		v, ok := in[f.Key]
		v = strings.TrimSpace(v)
		if f.Required && (!ok || v == "") {
			errs[f.Key] = "required"
			continue
		}
		if v == "" {
			continue
		}
		switch f.Type {
		case "email":
			if !emailRe.MatchString(v) {
				errs[f.Key] = "must be a valid email"
			}
		case "number":
			if !isNumeric(v) {
				errs[f.Key] = "must be a number"
			}
		case "select", "radio":
			if !optionAllowed(f.Options, v) {
				errs[f.Key] = "not an allowed option"
			}
		}
		if f.Validation != "" && errs[f.Key] == "" {
			re, err := regexp.Compile(f.Validation)
			if err == nil && !re.MatchString(v) {
				errs[f.Key] = "invalid format"
			}
		}
	}
	return errs
}

// CleanInputs returns a map containing exactly the declared input keys,
// using the submitted value when present, else the field Default. Undeclared
// submitted keys are dropped so a tenant cannot inject extra INPUT_* env vars.
func (m Manifest) CleanInputs(submitted map[string]string) map[string]string {
	out := make(map[string]string, len(m.Inputs))
	for _, f := range m.Inputs {
		if v, ok := submitted[f.Key]; ok {
			out[f.Key] = v
		} else if f.Default != "" {
			out[f.Key] = f.Default
		}
	}
	return out
}

// ResolveSizing returns the apply-map for the requested level (falling back to
// Sizing.Default, then the first preset). Returns nil when the manifest has no sizing.
func (m Manifest) ResolveSizing(level string) map[string]string {
	if m.Sizing == nil || len(m.Sizing.Presets) == 0 {
		return nil
	}
	want := strings.TrimSpace(level)
	if want == "" {
		want = m.Sizing.Default
	}
	for _, p := range m.Sizing.Presets {
		if p.Level == want {
			return p.Apply
		}
	}
	return m.Sizing.Presets[0].Apply
}

func (m Manifest) TenantView() TenantApp {
	needsDB := m.Requirements.Database != nil && m.Requirements.Database.Required
	dbEngine := ""
	dbShareable := false
	if needsDB {
		dbEngine = m.Requirements.Database.Engine
		if dbEngine == "" {
			dbEngine = "mariadb"
		}
		dbShareable = m.Requirements.Database.Shared
	}
	return TenantApp{
		Slug: m.Slug, Name: m.Name, Version: m.Version, Icon: m.Icon,
		Description: m.Description, Category: m.Category, Inputs: m.Inputs,
		Sizing: m.Sizing, NeedsDB: needsDB,
		DBEngine: dbEngine, DBShareable: dbShareable,
	}
}

// manifestContainsTablePrefix reports whether any file template or env value in
// m references the db.table_prefix variable (allowing optional inner whitespace).
func manifestContainsTablePrefix(m Manifest) bool {
	const marker = "db.table_prefix"
	contains := func(s string) bool {
		// Strip all spaces from the string and check for the compacted form.
		return strings.Contains(strings.ReplaceAll(s, " ", ""), "{{"+marker+"}}")
	}
	for _, f := range m.Files {
		if contains(f.Template) {
			return true
		}
	}
	for _, v := range m.Env {
		if contains(v) {
			return true
		}
	}
	return false
}

func isNumeric(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && r != '.' && r != '-' {
			return false
		}
	}
	return s != "" && s != "-" && s != "."
}
func optionAllowed(opts []InputOption, v string) bool {
	for _, o := range opts {
		if o.Value == v {
			return true
		}
	}
	return false
}
