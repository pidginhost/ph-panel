package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestNewFilesDroppedTarget(t *testing.T) {
	paths := []string{"/tmp/a.txt", "/tmp/b.txt"}
	tests := []struct {
		name   string
		target *application.DropTargetDetails
		want   string
	}{
		{"no target details", nil, ""},
		{"window drop zone", &application.DropTargetDetails{Attributes: map[string]string{"data-file-drop-target": ""}}, ""},
		{"folder", &application.DropTargetDetails{Attributes: map[string]string{"data-file-drop-target": "", "data-drop-path": "/srv/www"}}, "/srv/www"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewFilesDropped(paths, tt.target)
			assert.Equal(t, paths, got.Paths)
			assert.Equal(t, tt.want, got.Target)
		})
	}
}

func TestNativeDropRespectsConnectionRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	source := filepath.Join(t.TempDir(), "dropped.txt")
	require.NoError(t, os.WriteFile(source, []byte("dropped content"), 0o600))
	service := NewFileService()
	require.NoError(t, service.ServiceStartup(context.Background(), application.ServiceOptions{}))
	require.NoError(t, service.ConnectLocal(root))
	t.Cleanup(service.Disconnect)

	tests := []struct {
		name   string
		target string
		valid  bool
	}{
		{"connection root", root, true},
		{"outside connection", outside, false},
		{"parent traversal", filepath.Join(root, ".."), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			drop := NewFilesDropped([]string{source}, &application.DropTargetDetails{
				Attributes: map[string]string{"data-drop-path": tt.target},
			})
			err := service.ImportFiles(drop.Paths, drop.Target)
			if tt.valid {
				require.NoError(t, err)
				content, readErr := os.ReadFile(filepath.Join(root, "dropped.txt"))
				require.NoError(t, readErr)
				assert.Equal(t, "dropped content", string(content))
			} else {
				require.ErrorContains(t, err, "path outside root")
				assert.NoFileExists(t, filepath.Join(tt.target, "dropped.txt"))
			}
		})
	}
}
