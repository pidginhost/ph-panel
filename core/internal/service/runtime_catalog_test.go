package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestRuntimesWithBuiltins(t *testing.T) {
	// Empty catalog: every built-in surfaces as a read-only entry.
	got := RuntimesWithBuiltins(nil)
	byKey := map[string]models.Runtime{}
	for _, rt := range got {
		byKey[rt.Name+"/"+rt.Version] = rt
	}
	for _, k := range []string{"php/8.3", "php/8.4", "php/8.5", "python/3.12", "python/3.13", "python/3.14", "node/22", "static/1"} {
		rt, ok := byKey[k]
		if !ok {
			t.Fatalf("built-in %s missing from admin list", k)
		}
		if !rt.BuiltIn {
			t.Errorf("%s must be marked BuiltIn", k)
		}
		if rt.ID != uuid.Nil {
			t.Errorf("built-in %s must have zero ID (read-only), got %s", k, rt.ID)
		}
	}
	if len(got) != 8 {
		t.Fatalf("empty catalog must yield exactly the 8 built-ins, got %d", len(got))
	}

	// Operator override: a custom php 8.4 row suppresses the synthesized
	// built-in php 8.4 (no duplicate, not marked built-in); php 8.3 still
	// surfaces and a wholly custom runtime is returned untouched.
	custom := []models.Runtime{
		{ID: uuid.New(), Name: "php", Version: "8.4"},
		{ID: uuid.New(), Name: "go", Version: "1.22"},
	}
	got = RuntimesWithBuiltins(custom)
	byKey = map[string]models.Runtime{}
	builtins, php84 := 0, 0
	for _, rt := range got {
		byKey[rt.Name+"/"+rt.Version] = rt
		if rt.BuiltIn {
			builtins++
		}
		if rt.Name == "php" && rt.Version == "8.4" {
			php84++
		}
	}
	if byKey["php/8.4"].BuiltIn {
		t.Error("operator php 8.4 row must not be marked built-in")
	}
	if php84 != 1 {
		t.Errorf("php 8.4 must appear exactly once (the operator row), got %d", php84)
	}
	if !byKey["php/8.3"].BuiltIn {
		t.Error("php 8.3 must still surface as a built-in")
	}
	if byKey["go/1.22"].BuiltIn {
		t.Error("custom go runtime must not be marked built-in")
	}
	if builtins != 7 { // php8.3, php8.5, python3.12/3.13/3.14, node22, static1 (php8.4 overridden)
		t.Errorf("expected 7 synthesized built-ins after php 8.4 override, got %d", builtins)
	}
}

func TestRuntimeChoicesFromCatalogAddsCustomVersions(t *testing.T) {
	choices := RuntimeChoicesFromCatalog([]models.Runtime{
		{Name: "ruby", Version: "3.3"},
		{Name: "php", Version: "8.10"},
	})

	if !RuntimeChoiceValid(choices, "ruby", "3.3") {
		t.Fatal("custom ruby runtime missing from choices")
	}
	if !RuntimeChoiceValid(choices, "php", "8.4") {
		t.Fatal("built-in php runtime missing from choices")
	}
	got := choices["php"]
	want := []string{"8.3", "8.4", "8.5", "8.10"}
	if len(got) != len(want) {
		t.Fatalf("php choices = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("php choices = %v, want %v", got, want)
		}
	}
	got = choices["python"]
	want = []string{"3.12", "3.13", "3.14"}
	if len(got) != len(want) {
		t.Fatalf("python choices = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("python choices = %v, want %v", got, want)
		}
	}
}

func TestScopeMatchesLabels(t *testing.T) {
	if !ScopeMatchesLabels(nil, nil) {
		t.Fatal("empty scope must be fleet-wide")
	}
	if !ScopeMatchesLabels([]string{"WP"}, []string{"wp"}) {
		t.Fatal("scope/label match should be case-insensitive")
	}
	if ScopeMatchesLabels([]string{"edge"}, []string{"wp"}) {
		t.Fatal("non-overlapping scope and labels matched")
	}
}

func TestRuntimeChoicesForLabelsExcludesUnavailableCatalogRows(t *testing.T) {
	rows := []models.Runtime{
		{Name: "php", Version: "8.2", Scope: []string{"legacy"}},
		{Name: "php", Version: "8.1", Scope: []string{"edge"}},
		{Name: "ruby", Version: "3.3"},
	}

	choices := RuntimeChoicesForLabels(rows, []string{"edge"})
	if RuntimeChoiceValid(choices, "php", "8.2") {
		t.Fatal("runtime scoped to another node label must not be advertised")
	}
	if !RuntimeChoiceValid(choices, "php", "8.1") {
		t.Fatal("runtime matching the node label is missing")
	}
	if !RuntimeChoiceValid(choices, "ruby", "3.3") {
		t.Fatal("fleet-wide runtime is missing")
	}
	if !RuntimeChoiceValid(choices, "php", "8.4") {
		t.Fatal("built-in runtime must remain available")
	}
}

// Ubuntu 26.04 ships only PHP 8.5 and every other supported distro can
// install it, so an account with no stored runtime gets php 8.5, a
// version the agent ships built in.
func TestBuildRuntimeConfigDefaultsToBuiltinPHP85(t *testing.T) {
	for name, acct := range map[string]*models.Account{"nil": nil, "empty": {}} {
		cfg := buildRuntimeConfig(acct)
		if cfg.GetRuntime() != "php" || cfg.GetVersion() != "8.5" {
			t.Errorf("%s account runtime = %s/%s, want php/8.5", name, cfg.GetRuntime(), cfg.GetVersion())
		}
		if !RuntimeChoiceValid(DefaultRuntimeChoices, cfg.GetRuntime(), cfg.GetVersion()) {
			t.Errorf("%s account default %s/%s is not a built-in runtime", name, cfg.GetRuntime(), cfg.GetVersion())
		}
	}
}

// The agent builds the same token from its runtime definitions, so the
// encoding is a wire contract (cmd/agent runtimeCapability).
func TestRuntimeCapability(t *testing.T) {
	for _, tc := range []struct{ name, version, want string }{
		{"php", "8.5", "runtime-php-8_5"},
		{" Python ", " 3.14 ", "runtime-python-3_14"},
		{"static", "1", "runtime-static-1"},
	} {
		if got := RuntimeCapability(tc.name, tc.version); got != tc.want {
			t.Errorf("RuntimeCapability(%q, %q) = %q, want %q", tc.name, tc.version, got, tc.want)
		}
	}
}

func TestRuntimeChoicesInstalledOnNode(t *testing.T) {
	choices := map[string][]string{
		"php":    {"8.3", "8.4", "8.5"},
		"python": {"3.12"},
		"custom": {"1.0+build"},
	}
	reported := []string{"runtime-php-8_5", "waf"}

	got := RuntimeChoicesInstalledOnNode(choices, reported)
	want := map[string][]string{"php": {"8.5"}}
	require.Equal(t, want, got, "unreported runtimes must not be offered")
	if !RuntimeInstalledOnNode(reported, "php", "8.5") || RuntimeInstalledOnNode(reported, "php", "8.4") {
		t.Fatal("a node reporting runtimes offers exactly the reported versions")
	}
	for _, capabilities := range [][]string{nil, {"waf"}} {
		require.Equal(t, choices, RuntimeChoicesInstalledOnNode(choices, capabilities))
		if !RuntimeInstalledOnNode(capabilities, "php", "8.4") {
			t.Fatalf("a node reporting no runtime token (%v) must not be gated", capabilities)
		}
	}
}

func TestRuntimeInstalledOnNodeRequiresReportedToken(t *testing.T) {
	for _, version := range []string{"1.0+build", "1.0RC1", strings.Repeat("1", 64)} {
		t.Run(version, func(t *testing.T) {
			require.False(t, RuntimeInstalledOnNode([]string{"runtime-static-1"}, "custom", version))
			require.True(t, RuntimeInstalledOnNode(nil, "custom", version), "older agents keep the full catalog")
		})
	}
}
