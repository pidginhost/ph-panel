// Package theme loads operator-provided webmail theme manifests from a
// directory of JSON files.
//
// A manifest overrides the Phase 8-A semantic CSS custom properties at
// runtime: the SPA injects the chosen manifest's light values onto
// `:root` and its dark values onto `:root.dark`, on top of the built-in
// token blocks in frontend/src/styles/index.css. Only the closed
// allowlist of token names in AllowedVars may be set, and each value is
// shape-checked, so a manifest can recolour the UI but cannot smuggle
// arbitrary CSS (extra declarations, selectors, url() loads, or markup)
// into the injected <style> block.
//
// The catalogue is read once at boot. Operators add or edit a *.json
// file and restart the webmail process; no rebuild is required.
package theme

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AllowedVars is the closed set of CSS custom property names a manifest
// may override. It mirrors the semantic aliases declared in
// frontend/src/styles/index.css (Phase 8-A); those alias names are the
// stable theming contract. Anything outside this set is rejected at load
// so a hostile or buggy manifest cannot set an unexpected property.
var AllowedVars = map[string]struct{}{
	"--color-background":             {},
	"--color-foreground":             {},
	"--color-muted":                  {},
	"--color-muted-foreground":       {},
	"--color-card":                   {},
	"--color-card-foreground":        {},
	"--color-border":                 {},
	"--color-input":                  {},
	"--color-ring":                   {},
	"--color-primary":                {},
	"--color-primary-foreground":     {},
	"--color-secondary":              {},
	"--color-secondary-foreground":   {},
	"--color-accent":                 {},
	"--color-accent-foreground":      {},
	"--color-destructive":            {},
	"--color-destructive-foreground": {},
	"--color-success":                {},
	"--color-warning":                {},
	"--radius-sm":                    {},
	"--radius":                       {},
	"--radius-md":                    {},
	"--radius-lg":                    {},
	"--font-sans":                    {},
	"--font-mono":                    {},
}

// Limits keep a single manifest small and bounded so a directory of
// hostile files cannot exhaust memory or bloat the Theme/list response.
const (
	maxManifestBytes = 64 * 1024
	maxIDLen         = 63
	maxLabelLen      = 64
	maxLogoURLLen    = 512
	maxValueLen      = 256
)

// maxVars caps the entries per light/dark map. There are only len(AllowedVars)
// legal names; the cap is that count so a manifest cannot repeat-bloat.
var maxVars = len(AllowedVars)

// Manifest is one operator theme. Light values are injected on `:root`
// and Dark values on `:root.dark`; a key absent from a side falls back to
// the built-in Phase 8-A token for that mode. Either side may be empty.
type Manifest struct {
	ID      string            `json:"id"`
	Label   string            `json:"label"`
	LogoURL string            `json:"logo_url,omitempty"`
	Light   map[string]string `json:"light,omitempty"`
	Dark    map[string]string `json:"dark,omitempty"`
}

// Load reads every *.json file in dir and returns the valid manifests
// plus a per-file error for each file that failed to parse or validate.
// A missing directory yields an empty catalogue and no error: operators
// who ship no themes simply keep the built-in palette. Manifests are
// returned sorted by ID for a stable Theme/list order; duplicate IDs are
// rejected (the later file wins nothing - it is reported as an error so
// the operator notices the clash rather than getting a silent pick).
func Load(dir string) ([]Manifest, []error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	dir = filepath.Clean(dir)
	if dir == string(filepath.Separator) {
		return nil, []error{fmt.Errorf("theme: refusing to load filesystem root %q", dir)}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []error{fmt.Errorf("theme: read dir %q: %w", dir, err)}
	}

	var (
		out      []Manifest
		problems []error
		seen     = map[string]string{} // id -> first file that declared it
	)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.EqualFold(filepath.Ext(e.Name()), ".json") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		path := filepath.Join(dir, name)
		m, err := loadFile(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if first, dup := seen[m.ID]; dup {
			problems = append(problems, fmt.Errorf("theme: %q declares id %q already used by %q", name, m.ID, first))
			continue
		}
		seen[m.ID] = name
		out = append(out, m)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, problems
}

func loadFile(path string) (Manifest, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-controlled theme dir; paths come from os.ReadDir of a configured directory.
	if err != nil {
		return Manifest{}, fmt.Errorf("theme: read %q: %w", path, err)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		_ = f.Close()
		return Manifest{}, fmt.Errorf("theme: read %q: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return Manifest{}, fmt.Errorf("theme: close %q: %w", path, err)
	}
	if len(raw) > maxManifestBytes {
		return Manifest{}, fmt.Errorf("theme: invalid %q: manifest exceeds %d bytes", path, maxManifestBytes)
	}

	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("theme: parse %q: %w", path, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Manifest{}, fmt.Errorf("theme: parse %q: trailing JSON data", path)
	}
	if err := m.validate(); err != nil {
		return Manifest{}, fmt.Errorf("theme: invalid %q: %w", path, err)
	}
	return m, nil
}

// validate enforces the manifest contract: a slug-shaped id, a printable
// label, an optional safe logo url, and var maps restricted to the
// allowlist with shape-checked values.
func (m *Manifest) validate() error {
	if !validID(m.ID) {
		return fmt.Errorf("id %q: must be 1-%d chars of [a-z0-9-], starting alphanumeric", m.ID, maxIDLen)
	}
	label := strings.TrimSpace(m.Label)
	if label == "" || len(label) > maxLabelLen || hasControl(label) {
		return fmt.Errorf("label: must be 1-%d printable chars", maxLabelLen)
	}
	m.Label = label
	if m.LogoURL != "" {
		if err := validLogoURL(m.LogoURL); err != nil {
			return err
		}
	}
	if len(m.Light) == 0 && len(m.Dark) == 0 {
		return fmt.Errorf("must declare at least one of light or dark")
	}
	if err := validVars("light", m.Light); err != nil {
		return err
	}
	if err := validVars("dark", m.Dark); err != nil {
		return err
	}
	return nil
}

func validID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for i, r := range id {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && r != '-' {
			return false
		}
	}
	return true
}

func validVars(side string, vars map[string]string) error {
	if len(vars) > maxVars {
		return fmt.Errorf("%s: too many vars (%d > %d)", side, len(vars), maxVars)
	}
	for name, value := range vars {
		if _, ok := AllowedVars[name]; !ok {
			return fmt.Errorf("%s: var %q is not in the allowlist", side, name)
		}
		if err := validValue(value); err != nil {
			return fmt.Errorf("%s: var %q: %w", side, name, err)
		}
	}
	return nil
}

// validValue accepts the shapes a colour / radius / font-stack token can
// take (#hex, rgb()/hsl() functions, length units, quoted font family
// names) while rejecting anything that could break out of a single CSS
// declaration value: no semicolons, braces, angle brackets, at-rules,
// colons, commas, or backslashes, and no url() loads.
func validValue(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return fmt.Errorf("empty value")
	}
	if len(v) > maxValueLen {
		return fmt.Errorf("value too long (%d > %d)", len(v), maxValueLen)
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9':
			continue
		}
		switch r {
		case ' ', '#', '%', '.', '(', ')', '-', '_', '/', '"', '\'':
			continue
		default:
			return fmt.Errorf("illegal character %q", r)
		}
	}
	if strings.Count(v, `"`)%2 != 0 || strings.Count(v, `'`)%2 != 0 {
		return fmt.Errorf("unbalanced quotes")
	}
	if containsURLFunction(v) {
		return fmt.Errorf("url() is not allowed")
	}
	return nil
}

func containsURLFunction(v string) bool {
	return strings.Contains(strings.ReplaceAll(strings.ToLower(v), " ", ""), "url(")
}

func validLogoURL(s string) error {
	if len(s) > maxLogoURLLen {
		return fmt.Errorf("logo_url: too long (%d > %d)", len(s), maxLogoURLLen)
	}
	if hasControl(s) {
		return fmt.Errorf("logo_url: contains control characters")
	}
	// Allow an absolute https URL or a site-relative path only. Both are
	// safe as an <img src>; schemes like javascript:/data: are rejected.
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "/") {
		return nil
	}
	return fmt.Errorf("logo_url: must be an https URL or a site-relative path")
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
