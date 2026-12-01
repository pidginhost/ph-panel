package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Saved connections carry DNS provider API keys and secret access keys. When
// the OS keychain cannot hand over an encryption key the store must refuse to
// persist rather than fall back to writing plaintext into a file named
// connections.enc.
func TestSaveConnectionFailsClosedWithoutEncryptionKey(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}

	if _, err := s.SaveConnection(Connection{Name: "prod", Provider: "cloudflare", APIToken: "s3cret"}); !errors.Is(err, errNoEncryptionKey) {
		t.Fatalf("SaveConnection must fail closed without a key, got %v", err)
	}
	if _, err := os.Stat(s.filePath); !os.IsNotExist(err) {
		t.Fatal("must not write a connection file it cannot encrypt")
	}
}

func TestDeleteConnectionFailsClosedWithoutEncryptionKey(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.conns = []Connection{{ID: "c1", Name: "prod"}}

	if err := s.DeleteConnection("c1"); !errors.Is(err, errNoEncryptionKey) {
		t.Fatalf("DeleteConnection must fail closed without a key, got %v", err)
	}
	if got := s.ListConnections(); len(got) != 1 || got[0].ID != "c1" {
		t.Fatalf("failed delete changed in-memory connections: %+v", got)
	}
}

func TestSaveConnectionRollsBackMemoryOnPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.conns = []Connection{{ID: "c1", Name: "existing"}}

	if _, err := s.SaveConnection(Connection{Name: "new", Provider: "cloudflare"}); err == nil {
		t.Fatal("SaveConnection must report the persistence failure")
	}
	if got := s.ListConnections(); len(got) != 1 || got[0].ID != "c1" {
		t.Fatalf("failed save changed in-memory connections: %+v", got)
	}
}

// The legacy plaintext file is only removed once its contents are safely
// re-written encrypted. Without a key the migration must leave it alone
// instead of deleting the user's only copy.
func TestLoadLegacyKeepsPlaintextFileWhenStoreIsLocked(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "connections.json")
	if err := os.WriteFile(legacy, []byte(`[{"id":"c1","name":"prod","api_token":"s3cret"}]`), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.load()

	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy plaintext file must survive a locked store: %v", err)
	}
	if _, err := os.Stat(s.filePath); !os.IsNotExist(err) {
		t.Fatal("must not write an unencrypted store")
	}
}

func TestSaveAndLoadRoundTripEncrypts(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	if _, err := s.SaveConnection(Connection{Name: "prod", Provider: "cloudflare", APIToken: "s3cret"}); err != nil {
		t.Fatal(err)
	}

	onDisk, err := os.ReadFile(s.filePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "s3cret") {
		t.Fatal("stored connections must not contain the plaintext secret")
	}

	reloaded := &ConnectionService{filePath: s.filePath, encKey: make([]byte, 32)}
	reloaded.load()
	got := reloaded.ListConnections()
	if len(got) != 1 || got[0].APIToken != "s3cret" {
		t.Fatalf("round trip lost the connection: %+v", got)
	}
}

func TestLoadMalformedStoreDoesNotPartiallyReplaceConnections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connections.enc")
	if err := os.WriteFile(path, []byte(`[{"id":"partial"},`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &ConnectionService{filePath: path, conns: []Connection{{ID: "existing"}}}

	s.load()

	got := s.ListConnections()
	if len(got) != 1 || got[0].ID != "existing" {
		t.Fatalf("malformed store partially replaced connections: %+v", got)
	}
}

// The store directory holds credentials, so it must not be traversable by
// other accounts on a shared machine.
func TestSaveCreatesPrivateDirectory(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "nested", "connections.enc"), encKey: make([]byte, 32)}

	if _, err := s.SaveConnection(Connection{Name: "prod"}); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Dir(s.filePath))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("connection directory mode = %v, want 0700", perm)
	}
}

func TestSaveTightensExistingDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	if _, err := s.SaveConnection(Connection{Name: "prod"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("connection directory mode = %v, want 0700", perm)
	}
}

func TestSaveRejectsSymlinkedPrivateDirectory(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	dir := filepath.Join(base, "connections")
	if err := os.Symlink(outside, dir); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	if _, err := s.SaveConnection(Connection{Name: "prod"}); err == nil {
		t.Fatal("SaveConnection must reject a symlinked private directory")
	}
	if _, err := os.Stat(filepath.Join(outside, "connections.enc")); !os.IsNotExist(err) {
		t.Fatalf("credentials were written through a directory symlink: %v", err)
	}
}
