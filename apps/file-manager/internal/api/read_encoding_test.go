package api

import (
	"encoding/base64"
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

// JSON replaces bytes that are not UTF-8, and the editor would save the
// replacements. Such a file must not open as text, wherever the bytes are.
func TestHandleReadOpensOnlyUTF8AsText(t *testing.T) {
	root := t.TempDir()
	a, err := adapter.NewLocalAdapter(root)
	require.NoError(t, err)
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sessionID := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
	handler := appsdk.CookieSessionMiddleware(store, "file-manager")(http.HandlerFunc(HandleRead))

	for name, tc := range map[string]struct {
		content string
		binary  bool
	}{
		"ascii":             {"<?php echo 1;\r\n", false},
		"utf-8":             {"factur\u0103 \u2603", false},
		"empty":             {"", false},
		"windows-1250":      {"<?php // factur\xe3 \xba\xfe\r\n", true},
		"late legacy bytes": {strings.Repeat("a", 4096) + "\xe3", true},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(root, "page.php"), []byte(tc.content), 0o600))
			req := httptest.NewRequest(http.MethodGet, "/api/files/read?path=page.php", nil)
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sessionID})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var got fileContentResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))

			assert.Equal(t, tc.binary, got.IsBinary)
			content := []byte(got.Content)
			if got.IsBinary {
				content, err = base64.StdEncoding.DecodeString(got.Content)
				require.NoError(t, err)
			}
			assert.Equal(t, tc.content, string(content))
		})
	}
}
