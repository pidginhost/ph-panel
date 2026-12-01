package theme

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestLoadMissingDirIsEmpty(t *testing.T) {
	got, problems := Load(filepath.Join(t.TempDir(), "does-not-exist"))
	if len(got) != 0 || len(problems) != 0 {
		t.Fatalf("missing dir: got %d manifests, %d problems; want 0,0", len(got), len(problems))
	}
}

func TestLoadFilesystemRootIsProblemNotFatal(t *testing.T) {
	got, problems := Load(string(filepath.Separator))
	if len(got) != 0 {
		t.Fatalf("expected no valid manifests from root, got %d", len(got))
	}
	if len(problems) != 1 {
		t.Fatalf("expected 1 problem for root dir, got %d: %v", len(problems), problems)
	}
}

func TestLoadEmptyPathIsEmpty(t *testing.T) {
	got, problems := Load("  ")
	if got != nil || problems != nil {
		t.Fatalf("empty path: got %v / %v; want nil/nil", got, problems)
	}
}

func TestLoadValidManifestsSortedByID(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "z.json", `{"id":"zebra","label":"Zebra","light":{"--color-primary":"#123456"}}`)
	writeFile(t, dir, "a.json", `{"id":"apple","label":"Apple","dark":{"--color-background":"#000000"}}`)
	writeFile(t, dir, "notes.txt", `ignored`)

	got, problems := Load(dir)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(got) != 2 {
		t.Fatalf("got %d manifests, want 2", len(got))
	}
	if got[0].ID != "apple" || got[1].ID != "zebra" {
		t.Fatalf("not sorted by id: %q, %q", got[0].ID, got[1].ID)
	}
	if got[0].Dark["--color-background"] != "#000000" {
		t.Fatalf("dark var lost: %v", got[0].Dark)
	}
}

func TestLoadRejectsUnknownVar(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "bad.json", `{"id":"bad","label":"Bad","light":{"--evil-var":"#fff"}}`)
	got, problems := Load(dir)
	if len(got) != 0 {
		t.Fatalf("expected no valid manifests, got %d", len(got))
	}
	if len(problems) != 1 {
		t.Fatalf("expected 1 problem, got %d: %v", len(problems), problems)
	}
}

func TestLoadRejectsInjectionValue(t *testing.T) {
	tests := map[string]string{
		"semicolon":       "#fff; } body { display:none",
		"brace":           "#fff }",
		"angle":           "<style>",
		"colon":           "https://example.test/x",
		"backslash":       `\75rl(/evil)`,
		"comma":           "rgb(1, 2, 3)",
		"unbalancedQuote": `"Inter`,
	}
	for name, value := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "x.json", fmt.Sprintf(`{"id":"x","label":"X","light":{"--color-primary":%q}}`, value))
			got, problems := Load(dir)
			if len(got) != 0 || len(problems) != 1 {
				t.Fatalf("injection value %q not rejected: %d manifests, %d problems", value, len(got), len(problems))
			}
		})
	}
}

func TestLoadRejectsURLValue(t *testing.T) {
	tests := map[string]string{
		"plain":         `url(/evil)`,
		"case":          `URL(/evil)`,
		"spaced":        `u r l (/evil)`,
		"unicodeEscape": `url(/evil)`,
	}
	for name, value := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if name == "unicodeEscape" {
				writeFile(t, dir, "x.json", `{"id":"x","label":"X","light":{"--color-background":"\u0075rl(/evil)"}}`)
			} else {
				writeFile(t, dir, "x.json", fmt.Sprintf(`{"id":"x","label":"X","light":{"--color-background":%q}}`, value))
			}
			got, problems := Load(dir)
			if len(got) != 0 || len(problems) != 1 {
				t.Fatalf("url() value %q not rejected: %d manifests, %d problems", value, len(got), len(problems))
			}
		})
	}
}

func TestLoadRejectsBadID(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", `{"id":"Bad ID!","label":"X","light":{"--color-primary":"#fff"}}`)
	got, problems := Load(dir)
	if len(got) != 0 || len(problems) != 1 {
		t.Fatalf("bad id not rejected: %d manifests, %d problems", len(got), len(problems))
	}
}

func TestLoadRejectsEmptyManifest(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", `{"id":"x","label":"X"}`)
	got, problems := Load(dir)
	if len(got) != 0 || len(problems) != 1 {
		t.Fatalf("empty manifest not rejected: %d manifests, %d problems", len(got), len(problems))
	}
}

func TestLoadRejectsUnknownJSONField(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", `{"id":"x","label":"X","light":{"--color-primary":"#fff"},"extra":true}`)
	got, problems := Load(dir)
	if len(got) != 0 || len(problems) != 1 {
		t.Fatalf("unknown field not rejected: %d manifests, %d problems", len(got), len(problems))
	}
}

func TestLoadRejectsTrailingJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", `{"id":"x","label":"X","light":{"--color-primary":"#fff"}} {}`)
	got, problems := Load(dir)
	if len(got) != 0 || len(problems) != 1 {
		t.Fatalf("trailing JSON not rejected: %d manifests, %d problems", len(got), len(problems))
	}
}

func TestLoadRejectsOversizedManifest(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", strings.Repeat(" ", maxManifestBytes+1))
	got, problems := Load(dir)
	if len(got) != 0 || len(problems) != 1 {
		t.Fatalf("oversized manifest not rejected: %d manifests, %d problems", len(got), len(problems))
	}
}

func TestLoadReportsDuplicateID(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.json", `{"id":"dup","label":"A","light":{"--color-primary":"#aaaaaa"}}`)
	writeFile(t, dir, "b.json", `{"id":"dup","label":"B","light":{"--color-primary":"#bbbbbb"}}`)
	got, problems := Load(dir)
	if len(got) != 1 {
		t.Fatalf("expected 1 manifest kept, got %d", len(got))
	}
	if got[0].Label != "A" {
		t.Fatalf("expected first file (A) to win, got %q", got[0].Label)
	}
	if len(problems) != 1 {
		t.Fatalf("expected 1 duplicate problem, got %d: %v", len(problems), problems)
	}
}

func TestLoadAcceptsFontStackAndRadius(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "x.json", `{"id":"x","label":"X","light":{"--font-sans":"\"Segoe UI\"","--radius":"0.5rem"}}`)
	got, problems := Load(dir)
	if len(problems) != 0 || len(got) != 1 {
		t.Fatalf("valid font/radius rejected: %d manifests, %v", len(got), problems)
	}
}
