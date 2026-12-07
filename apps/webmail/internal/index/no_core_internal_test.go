package index_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const forbiddenCoreInternalPrefix = "github.com/pidginhost/ph-panel/core/internal/"

// TestNoCoreInternalImports enforces the standalone-app boundary:
// production code under apps/webmail/ must not import any package
// under github.com/pidginhost/ph-panel/core/internal/*.
// Reusable helpers live in pkg/*. Phase 6.1 hoists the agent dialer
// and the shared Prometheus registry out of core/internal so the
// webmail index pipeline can consume them without breaking the
// boundary.
//
// Test files (*_test.go) are excluded because integration harnesses
// that spin up a panel core for end-to-end coverage may need
// internals; the guard is on shipping code only.
func TestNoCoreInternalImports(t *testing.T) {
	webmailRoot, err := findWebmailRoot()
	if err != nil {
		t.Fatalf("locate webmail root: %v", err)
	}

	fset := token.NewFileSet()
	var violations []string

	walkErr := filepath.WalkDir(webmailRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Logf("parse %s: %v", path, err)
			return nil
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Logf("parse import path %s in %s: %v", imp.Path.Value, path, err)
				continue
			}
			if isForbiddenCoreInternalImportPath(importPath) {
				rel, _ := filepath.Rel(webmailRoot, path)
				violations = append(violations, rel+" imports "+importPath)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk webmail tree: %v", walkErr)
	}

	if len(violations) > 0 {
		t.Fatalf("standalone-app boundary violated, production webmail code may not import core/internal/*:\n  %s",
			strings.Join(violations, "\n  "))
	}
}

func TestForbiddenCoreInternalImportDetection(t *testing.T) {
	tests := []struct {
		name    string
		literal string
		want    bool
	}{
		{
			name:    "double quoted core internal path",
			literal: `"github.com/pidginhost/ph-panel/core/internal/agentclient"`,
			want:    true,
		},
		{
			name:    "raw quoted core internal path",
			literal: "`github.com/pidginhost/ph-panel/core/internal/agentclient`",
			want:    true,
		},
		{
			name:    "shared package path",
			literal: `"github.com/pidginhost/ph-panel/pkg/agentclient"`,
			want:    false,
		},
		{
			name:    "lookalike prefix",
			literal: `"github.com/pidginhost/ph-panel/core/internalx/agentclient"`,
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			importPath, err := strconv.Unquote(tt.literal)
			if err != nil {
				t.Fatalf("unquote import literal: %v", err)
			}
			if got := isForbiddenCoreInternalImportPath(importPath); got != tt.want {
				t.Fatalf("isForbiddenCoreInternalImportPath(%q) = %v, want %v", importPath, got, tt.want)
			}
		})
	}
}

func isForbiddenCoreInternalImportPath(importPath string) bool {
	return strings.HasPrefix(importPath, forbiddenCoreInternalPrefix)
}

// findWebmailRoot walks up from this file's directory looking for the
// apps/webmail/ module root (the directory containing go.mod). Using
// filepath instead of a hard-coded relative keeps the test stable
// across go test invocations from different working directories.
func findWebmailRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", os.ErrNotExist
		}
		dir = parent
	}
}
