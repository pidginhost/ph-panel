package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
)

func TestFileServiceNeverReplacesAnotherFile(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{"a.txt": "root a", "b.txt": "root b", "docs/a.txt": "docs a"}
	require.NoError(t, os.Mkdir(filepath.Join(root, "docs"), 0o750))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
	}
	a, err := adapter.NewLocalAdapter(root)
	require.NoError(t, err)
	s := &FileService{ctx: context.Background(), adapter: a}

	require.ErrorIs(t, s.CreateFile("a.txt"), adapter.ErrExists)
	require.ErrorIs(t, s.Rename("a.txt", "b.txt"), adapter.ErrExists)
	require.ErrorIs(t, s.Move("a.txt", "docs/a.txt"), adapter.ErrExists)
	require.ErrorIs(t, s.MoveFiles([]string{"a.txt"}, "docs"), adapter.ErrExists)
	require.ErrorIs(t, s.Copy("a.txt", "docs/a.txt"), adapter.ErrExists)
	for name, content := range files {
		data, err := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, err)
		assert.Equal(t, content, string(data), name)
	}

	require.NoError(t, s.WriteFile("a.txt", "saved"))
	require.NoError(t, s.CreateFile("docs/new.txt"))
	require.NoError(t, s.Rename("docs/new.txt", "newer.txt"))
	require.NoError(t, s.MoveFiles([]string{"b.txt"}, "docs"))
	require.NoError(t, s.Copy("a.txt", "copy.txt"))
}
