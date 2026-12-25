package adapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gonzalop/ftp/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequireFreeLocalWithoutReadPermission(t *testing.T) {
	root := t.TempDir()
	a, err := NewLocalAdapter(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	// os.Root needs read access to open intermediate directories. Its
	// already open root allows writing with search and write access alone.
	dir := root
	require.NoError(t, os.WriteFile(filepath.Join(dir, "taken"), nil, 0o600))
	require.NoError(t, os.Symlink("missing", filepath.Join(dir, "link")))
	require.NoError(t, os.Chmod(dir, 0o300))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o700)) })
	require.NoError(t, RequireFree(t.Context(), a, "new"))
	require.NoError(t, CreateFile(t.Context(), a, "new", strings.NewReader("ok")))
	require.ErrorIs(t, RequireFree(t.Context(), a, "taken"), ErrExists)
	require.ErrorIs(t, RequireFree(t.Context(), a, "link"), ErrExists)
}

func TestWebDAVChangesWithUnlistableParent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "OPTIONS":
			w.Header().Set("DAV", "1")
		case "PROPFIND":
			if r.Header.Get("Depth") == "0" && r.URL.Path == "/inbox/new" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusForbidden)
		case "MKCOL":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "MOVE", "COPY":
			assert.Equal(t, "F", r.Header.Get("Overwrite"))
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	a, err := NewWebDAVAdapter(WebDAVConfig{URL: srv.URL})
	require.NoError(t, err)
	assert.NoError(t, RequireFree(t.Context(), a, "inbox/new"))
	assert.Error(t, RequireFree(t.Context(), a, "inbox/unknown"))
	assert.ErrorIs(t, a.Move(t.Context(), "source", "inbox/new"), ErrExists)
	assert.ErrorIs(t, a.Copy(t.Context(), "source", "inbox/new"), ErrExists)
	assert.ErrorIs(t, a.Rename(t.Context(), "inbox/source", "new"), ErrExists)
}

func TestRequireFreeAgentChecksAllPages(t *testing.T) {
	a := newAgentFileServer(t).adapter(t)
	a.httpc = agentFileTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NotEmpty(t, r.URL.Query().Get("limit"), "request a page with a total even at offset zero")
		name := "first"
		if r.URL.Query().Get("offset") == "1" {
			name = "last/"
		}
		writeAgentData(w, map[string]any{"entries": []agentEntry{{Name: name}}, "total": 2})
	}))
	require.ErrorIs(t, RequireFree(t.Context(), a, "last"), ErrExists)
	require.NoError(t, RequireFree(t.Context(), a, "new"))
}

func TestRequireFreeFTPKeepsSpacesAndChecksHiddenNames(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		a, root, _ := newLocalFTP(t, server.WithDisableMLSD(legacy))
		for _, name := range []string{"two  spaces", ".hidden"} {
			require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("keep"), 0o600))
			require.ErrorIs(t, RequireFree(t.Context(), a, name), ErrExists)
		}
		require.NoError(t, RequireFree(t.Context(), a, "two spaces"))
		require.NoError(t, os.Mkdir(filepath.Join(root, "locked"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "locked", "taken"), nil, 0o600))
		require.ErrorIs(t, RequireFree(t.Context(), a, "locked/taken"), ErrExists)
		require.Error(t, RequireFree(t.Context(), a, "locked/unknown"))
	}
}

type concurrentMove struct {
	StorageAdapter
	started chan struct{}
	resume  chan struct{}
}

func (a *concurrentMove) List(context.Context, string, bool) ([]FileInfo, error) { return nil, nil }
func (a *concurrentMove) Move(_ context.Context, src, dst string) error {
	if src == "first" {
		close(a.started)
		<-a.resume
	}
	return nil
}

func TestConcurrentMovesCannotClaimSameDestination(t *testing.T) {
	a := &concurrentMove{started: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- MoveToFree(t.Context(), a, "first", "dir/target") }()
	<-a.started
	err := MoveToFree(t.Context(), a, "second", "dir/./target")
	close(a.resume)
	require.NoError(t, <-done)
	require.ErrorIs(t, err, ErrExists)
}

func TestLocalCopyDoesNotTruncateLateDestination(t *testing.T) {
	root := t.TempDir()
	a, err := NewLocalAdapter(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	require.NoError(t, os.WriteFile(filepath.Join(root, "original"), []byte("original"), 0o600))
	require.NoError(t, RequireFree(t.Context(), a, "new"))
	require.NoError(t, os.WriteFile(filepath.Join(root, "new"), []byte("arrived"), 0o600))
	require.ErrorIs(t, a.Copy(t.Context(), "original", "new"), ErrExists)
	data, err := os.ReadFile(filepath.Join(root, "new"))
	require.NoError(t, err)
	require.Equal(t, "arrived", string(data))
}
