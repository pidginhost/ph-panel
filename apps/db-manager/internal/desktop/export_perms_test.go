package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A database export is a full copy of the data, so it must not land
// world-readable on a shared machine.
func TestWriteExportArchiveUsesPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "export.zip")

	require.NoError(t, writeExportArchive(path, []byte("PK\x03\x04")))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// Overwriting an export that already exists must not inherit a looser mode
// left over from an earlier version of the file.
func TestWriteExportArchiveTightensAnExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "export.zip")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o644))

	require.NoError(t, writeExportArchive(path, []byte("new")))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestWriteExportArchiveDoesNotChangeSelectedDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "exports")
	require.NoError(t, os.Mkdir(dir, 0o755))

	require.NoError(t, writeExportArchive(filepath.Join(dir, "export.zip"), []byte("data")))

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func TestWriteExportArchiveRejectsSymlinkDestination(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "export.zip")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}

	err := writeExportArchive(path, []byte("replace"))

	require.Error(t, err)
	content, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "keep", string(content))
}
