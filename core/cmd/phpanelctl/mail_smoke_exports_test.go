package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMailSmokeExportsCoversEveryVariableTheSmokesRead(t *testing.T) {
	got := mailSmokeExports("__smoketest@example.test", "node-1", "example.test", "s3cret")

	for _, want := range []string{
		"export PHPANEL_SMOKE_MAILBOX='__smoketest@example.test'",
		"export PHPANEL_SMOKE_MAIL_PASSWORD='s3cret'",
		"export PHPANEL_MAIL_DNS_DOMAIN='example.test'",
		"export PHPANEL_MAIL_DNS_RESOLVER='127.0.0.1'",
		"export PHPANEL_MAILBOX_USAGE_NODE_ID='node-1'",
		"export PHPANEL_WEBMAIL_MAILBOX='__smoketest@example.test'",
		"export PHPANEL_WEBMAIL_PASSWORD='s3cret'",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("exports missing %q\ngot:\n%s", want, got)
		}
	}
}

// A password with shell metacharacters has to survive sourcing without
// executing substitutions embedded in the value.
func TestMailSmokeExportsQuotesThePassword(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "substitution-ran")
	password := "pa'\"ss $(touch substitution-ran)\nsecond line"
	path := filepath.Join(dir, "smoke.env")
	if err := writeMailSmokeEnv(path, mailSmokeExports("a@b.test", "n", "b.test", password)); err != nil {
		t.Fatalf("write env: %v", err)
	}

	cmd := exec.Command("sh", "-c", `. "$1" && printf '%s' "$PHPANEL_SMOKE_MAIL_PASSWORD"`, "sh", path)
	cmd.Dir = dir
	got, err := cmd.Output()
	if err != nil {
		t.Fatalf("source env: %v", err)
	}
	if string(got) != password {
		t.Fatalf("sourced password = %q, want %q", got, password)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("shell substitution executed; marker stat error = %v", err)
	}
}

// The env file holds a live mailbox password, so it must not be readable
// by anyone else — including when it replaces a world-readable file that
// was already there.
func TestMailSmokeEnvFileIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "smoke.env")

	if err := os.WriteFile(path, []byte("stale\n"), 0o644); err != nil {
		t.Fatalf("seed pre-existing file: %v", err)
	}

	exports := mailSmokeExports("a@b.test", "n", "b.test", "pw")
	if err := writeMailSmokeEnv(path, exports); err != nil {
		t.Fatalf("write: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("env file mode = %04o, want 0600", perm)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(body), "stale") {
		t.Fatalf("env file still carries the previous contents:\n%s", body)
	}
}

func TestWriteMailSmokeEnvDoesNotFollowDestinationSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	path := filepath.Join(dir, "smoke.env")
	if err := os.WriteFile(victim, []byte("keep me\n"), 0o644); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	if err := os.Symlink(victim, path); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	if err := writeMailSmokeEnv(path, "secret\n"); err != nil {
		t.Fatalf("write env: %v", err)
	}
	body, err := os.ReadFile(victim)
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if string(body) != "keep me\n" {
		t.Fatalf("destination symlink target was overwritten: %q", body)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat env: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("destination remained a symlink")
	}
}
