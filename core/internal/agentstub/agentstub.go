// Package agentstub builds a stand-in for the released agent binary, for
// tests of the paths that read its build metadata.
package agentstub

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Build compiles a stub carrying the build metadata of a released Linux
// amd64 agent, which is all the panel reads before it accepts a node as
// static, and returns its path.
func Build(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "phpanel-agent")
	for name, content := range map[string]string{
		"go.mod":            "module github.com/pidginhost/ph-panel-agent\n\ngo 1.22\n",
		"cmd/agent/main.go": "package main\n\nvar version string\n\nfunc main() { _ = version }\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("agent stub: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("agent stub: %v", err)
		}
	}
	cmd := exec.Command("go", "build", "-p", "4", "-ldflags", "-X main.version=1.11.0", "-o", out, "./cmd/agent") // #nosec G204 -- fixed arguments, the output is a test directory.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("agent stub: %v\n%s", err, output)
	}
	return out
}
