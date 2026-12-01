package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Testing a local connection must apply the same checks as connecting to it,
// or the dialog reports success for a root the adapter then refuses.
func TestTestConnectionRefusesLocalFilesystemRoot(t *testing.T) {
	s := &ConnectionService{}

	err := s.TestConnection(Connection{Protocol: "local", RootPath: string(filepath.Separator)})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "filesystem root")
	require.NoError(t, s.TestConnection(Connection{Protocol: "local", RootPath: t.TempDir()}))
}

func TestTestConnectionRefusesEmptyLocalRoot(t *testing.T) {
	s := &ConnectionService{}
	require.Error(t, s.TestConnection(Connection{Protocol: "local"}))
}

func TestLocalConnectionReleasesRootOnSwitchAndDisconnect(t *testing.T) {
	s := NewFileService()
	t.Cleanup(s.Disconnect)
	require.NoError(t, s.ConnectLocal(t.TempDir()))
	previous := s.adapter

	require.NoError(t, s.ConnectLocal(t.TempDir()))
	_, err := previous.Stat(t.Context(), ".")
	require.ErrorIs(t, err, os.ErrClosed)
	_, err = s.adapter.Stat(t.Context(), ".")
	require.NoError(t, err)

	current := s.adapter
	s.Disconnect()
	_, err = current.Stat(t.Context(), ".")
	require.ErrorIs(t, err, os.ErrClosed)
	assert.False(t, s.IsConnected())
}

func TestConnectionDecodeDefaultsLegacyFTPToTLS(t *testing.T) {
	var legacy Connection
	require.NoError(t, json.Unmarshal([]byte(`{"protocol":"ftp"}`), &legacy))
	assert.True(t, legacy.UseTLS)

	var explicitPlaintext Connection
	require.NoError(t, json.Unmarshal([]byte(`{"protocol":"ftp","use_tls":false}`), &explicitPlaintext))
	assert.False(t, explicitPlaintext.UseTLS)
}

// Saved connections carry SFTP, FTP and WebDAV passwords. When the OS keychain
// cannot hand over an encryption key the store must refuse to persist rather
// than fall back to writing plaintext into a file named connections.enc.
func TestSaveConnectionFailsClosedWithoutEncryptionKey(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}

	_, err := s.SaveConnection(Connection{Name: "prod", Protocol: "sftp", Password: "s3cret"})

	require.Error(t, err)
	assert.ErrorIs(t, err, errNoEncryptionKey)
	_, statErr := os.Stat(s.filePath)
	assert.True(t, os.IsNotExist(statErr), "must not write a connection file it cannot encrypt")
}

func TestDeleteConnectionFailsClosedWithoutEncryptionKey(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.conns = []Connection{{ID: "c1", Name: "prod"}}

	err := s.DeleteConnection("c1")

	require.Error(t, err)
	assert.ErrorIs(t, err, errNoEncryptionKey)
	assert.Equal(t, []Connection{{ID: "c1", Name: "prod"}}, s.ListConnections())
}

func TestSaveConnectionRollsBackMemoryOnPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.conns = []Connection{{ID: "c1", Name: "existing"}}

	_, err := s.SaveConnection(Connection{Name: "new", Protocol: "ftp"})

	require.Error(t, err)
	assert.Equal(t, []Connection{{ID: "c1", Name: "existing"}}, s.ListConnections())
}

// The legacy plaintext file is only removed once its contents are safely
// re-written encrypted. Without a key the migration must leave it alone
// instead of deleting the user's only copy.
func TestLoadLegacyKeepsPlaintextFileWhenStoreIsLocked(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "connections.json")
	require.NoError(t, os.WriteFile(legacy, []byte(`[{"id":"c1","name":"prod","password":"s3cret"}]`), 0o600))

	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc")}
	s.load()

	require.FileExists(t, legacy)
	_, statErr := os.Stat(s.filePath)
	assert.True(t, os.IsNotExist(statErr), "must not write an unencrypted store")
}

func TestSaveAndLoadRoundTripEncrypts(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	_, err := s.SaveConnection(Connection{Name: "prod", Protocol: "sftp", Password: "s3cret"})
	require.NoError(t, err)

	onDisk, err := os.ReadFile(s.filePath)
	require.NoError(t, err)
	assert.NotContains(t, string(onDisk), "s3cret")

	reloaded := &ConnectionService{filePath: s.filePath, encKey: make([]byte, 32)}
	reloaded.load()
	require.Len(t, reloaded.ListConnections(), 1)
	assert.Equal(t, "s3cret", reloaded.ListConnections()[0].Password)
}

func TestLoadMalformedStoreDoesNotPartiallyReplaceConnections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connections.enc")
	require.NoError(t, os.WriteFile(path, []byte(`[{"id":"partial"},`), 0o600))
	s := &ConnectionService{filePath: path, conns: []Connection{{ID: "existing"}}}

	s.load()

	assert.Equal(t, []Connection{{ID: "existing"}}, s.ListConnections())
}

// The store directory holds credentials, so it must not be traversable by
// other accounts on a shared machine.
func TestSaveCreatesPrivateDirectory(t *testing.T) {
	dir := t.TempDir()
	s := &ConnectionService{filePath: filepath.Join(dir, "nested", "connections.enc"), encKey: make([]byte, 32)}

	_, err := s.SaveConnection(Connection{Name: "prod"})
	require.NoError(t, err)

	info, err := os.Stat(filepath.Dir(s.filePath))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestSaveTightensExistingDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	require.NoError(t, os.Mkdir(dir, 0o755))
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	_, err := s.SaveConnection(Connection{Name: "prod"})
	require.NoError(t, err)

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestSaveRejectsSymlinkedPrivateDirectory(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	dir := filepath.Join(base, "connections")
	if err := os.Symlink(outside, dir); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	s := &ConnectionService{filePath: filepath.Join(dir, "connections.enc"), encKey: make([]byte, 32)}

	_, err := s.SaveConnection(Connection{Name: "prod"})

	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(outside, "connections.enc"))
	assert.True(t, os.IsNotExist(statErr), "must not write credentials through a directory symlink")
}
