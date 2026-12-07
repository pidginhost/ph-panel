package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

const upstreamDetail = "upstream-detail-7f3a"

// The panel access token baked into an agent session expires long before the
// app session. The SPA relaunches only on 401, so an upstream rejection must
// surface as 401 with a generic body, never as 500 with the upstream text.
func TestFileHandlersMapPanelUnauthorizedToSessionExpired(t *testing.T) {
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"token expired `+upstreamDetail+`"}`)
	}))
	t.Cleanup(panel.Close)

	a, err := adapter.NewAgentAdapter(panel.URL, "expired-token")
	require.NoError(t, err)
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sessionID := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
	withSession := appsdk.CookieSessionMiddleware(store, "file-manager")

	for _, tc := range []struct {
		name, method, target, body string
		handler                    http.HandlerFunc
	}{
		{"list", http.MethodGet, "/api/files/list?path=docs", "", HandleList},
		{"stat", http.MethodGet, "/api/files/stat?path=docs/a.txt", "", HandleStat},
		{"read", http.MethodGet, "/api/files/read?path=docs/a.txt", "", HandleRead},
		{"search", http.MethodGet, "/api/files/search?path=docs&q=a", "", HandleSearch},
		{"directory usage", http.MethodGet, "/api/files/directory-usage?path=docs", "", HandleDirectoryUsage},
		{"write", http.MethodPost, "/api/files/write", `{"path":"docs/a.txt","content":"x"}`, HandleWrite},
		{"mkdir", http.MethodPost, "/api/files/mkdir", `{"path":"docs/new"}`, HandleMkdir},
		{"delete", http.MethodPost, "/api/files/delete", `{"paths":["docs/a.txt"]}`, HandleDelete},
		{"move", http.MethodPost, "/api/files/move", `{"from":"docs/a.txt","to":"docs/b.txt"}`, HandleMove},
		{"copy", http.MethodPost, "/api/files/copy", `{"from":"docs/a.txt","to":"docs/b.txt"}`, HandleCopy},
		{"rename", http.MethodPost, "/api/files/rename", `{"path":"docs/a.txt","name":"b.txt"}`, HandleRename},
		{"chmod", http.MethodPost, "/api/files/chmod", `{"path":"docs/a.txt","mode":"600"}`, HandleChmod},
		{"compress", http.MethodPost, "/api/files/compress", `{"paths":["docs/a.txt"],"dest":"docs/a.zip","format":"zip"}`, HandleCompress},
		{"extract", http.MethodPost, "/api/files/extract", `{"path":"docs/a.zip","dest":"docs"}`, HandleExtract},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sessionID})
			rec := httptest.NewRecorder()
			withSession(tc.handler).ServeHTTP(rec, req)

			assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, map[string]string{"error": "session_expired"}, body)
			assert.NotContains(t, rec.Body.String(), upstreamDetail)
		})
	}
}

func TestFileHandlersKeepOtherUpstreamFailuresInternal(t *testing.T) {
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(panel.Close)

	a, err := adapter.NewAgentAdapter(panel.URL, "token")
	require.NoError(t, err)
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sessionID := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")

	req := httptest.NewRequest(http.MethodGet, "/api/files/list?path=docs", nil)
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sessionID})
	rec := httptest.NewRecorder()
	appsdk.CookieSessionMiddleware(store, "file-manager")(http.HandlerFunc(HandleList)).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
