package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// A new, renamed, moved or pasted item must not replace what already has that
// name. Saving in the editor still does.
func TestFileChangesNeverReplaceAnotherFile(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		handler    http.HandlerFunc
		status     int
	}{
		{"new file over a file", `{"path":"/docs/taken.txt","content":"","create":true}`, HandleWrite, http.StatusConflict},
		{"new file over a hidden file", `{"path":"/.htaccess","content":"","create":true}`, HandleWrite, http.StatusConflict},
		{"new file over a folder", `{"path":"/docs","content":"","create":true}`, HandleWrite, http.StatusConflict},
		{"rename over a file", `{"path":"/docs/a.txt","name":"taken.txt"}`, HandleRename, http.StatusConflict},
		{"move over a file", `{"from":"/a.txt","to":"/docs/a.txt"}`, HandleMove, http.StatusConflict},
		{"move over an empty folder", `{"from":"/other","to":"/docs/empty"}`, HandleMove, http.StatusConflict},
		{"copy over a file", `{"from":"/a.txt","to":"/docs/a.txt"}`, HandleCopy, http.StatusConflict},
		{"copy onto itself", `{"from":"/a.txt","to":"/a.txt"}`, HandleCopy, http.StatusConflict},
		{"save an open file", `{"path":"/docs/taken.txt","content":"new"}`, HandleWrite, http.StatusOK},
		{"new file", `{"path":"/docs/new.txt","content":"","create":true}`, HandleWrite, http.StatusOK},
		// The SPA joins the root folder "/" and a name with another slash.
		{"new file in the root over a file", `{"path":"//a.txt","content":"","create":true}`, HandleWrite, http.StatusConflict},
		{"new file in the root", `{"path":"//new.txt","content":"","create":true}`, HandleWrite, http.StatusOK},
		{"new file in a new folder", `{"path":"/x/y/new.txt","content":"","create":true}`, HandleWrite, http.StatusOK},
		{"rename", `{"path":"/docs/a.txt","name":"b.txt"}`, HandleRename, http.StatusOK},
		{"move onto itself", `{"from":"/docs/a.txt","to":"/docs/a.txt"}`, HandleMove, http.StatusOK},
		{"move", `{"from":"/a.txt","to":"/docs/empty/a.txt"}`, HandleMove, http.StatusOK},
		{"copy", `{"from":"/a.txt","to":"/docs/empty/a.txt"}`, HandleCopy, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"a.txt": "root a", ".htaccess": "deny", "docs/a.txt": "docs a", "docs/taken.txt": "keep"}
			require.NoError(t, os.MkdirAll(filepath.Join(root, "docs/empty"), 0o750))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "other"), 0o750))
			for name, content := range files {
				require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
			}
			a, err := adapter.NewLocalAdapter(root)
			require.NoError(t, err)
			store := appsdk.NewStore[adapter.StorageAdapter]()
			t.Cleanup(store.Close)
			sid := store.CreateWithPanelURLAndCSRF(a, "", "csrf")
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sid})
			rec := httptest.NewRecorder()
			appsdk.CookieSessionMiddleware(store, "file-manager")(tc.handler).ServeHTTP(rec, req)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.status != http.StatusConflict {
				return
			}
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, "already_exists", body["error"])
			for name, content := range files {
				data, err := os.ReadFile(filepath.Join(root, name))
				require.NoError(t, err)
				assert.Equal(t, content, string(data), name)
			}
			assert.DirExists(t, filepath.Join(root, "other"))
		})
	}
}

func TestWebDAVConditionalCreateAndRegularSave(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "OPTIONS":
			w.Header().Set("DAV", "1")
		case "PROPFIND":
			w.WriteHeader(http.StatusNotFound)
		case "MKCOL":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "PUT":
			if r.Header.Get("If-None-Match") == "*" {
				w.WriteHeader(http.StatusPreconditionFailed)
			} else {
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	a, err := adapter.NewWebDAVAdapter(adapter.WebDAVConfig{URL: srv.URL})
	require.NoError(t, err)
	for body, status := range map[string]int{
		`{"path":"new","content":"","create":true}`: http.StatusConflict,
		`{"path":"new","content":"saved"}`:          http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		HandleWrite(rec, withAdapter(t, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), a))
		require.Equal(t, status, rec.Code)
	}
}
