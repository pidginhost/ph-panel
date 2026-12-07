package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

type writeCaptureAdapter struct {
	adapter.StorageAdapter
	called  bool
	content string
}

func (a *writeCaptureAdapter) Write(_ context.Context, _ string, r io.Reader, _ os.FileMode) error {
	a.called = true
	data, err := io.ReadAll(r)
	a.content = string(data)
	return err
}

func TestHandleWriteEncodedContent(t *testing.T) {
	for _, tc := range []struct {
		name, content, encoding, want string
		status                        int
	}{
		{"plain", "hello", "", "hello", http.StatusOK},
		{"base64", base64.StdEncoding.EncodeToString([]byte("\u00e9\n\"\x01")), "base64", "\u00e9\n\"\x01", http.StatusOK},
		{"empty", "", "base64", "", http.StatusOK},
		{"malformed", "aGVsbG8=invalid", "base64", "", http.StatusBadRequest},
		{"unknown encoding", "hello", "hex", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &writeCaptureAdapter{}
			handler, sid := writeCapRouter(t, a)
			body, err := json.Marshal(map[string]string{"path": "file.txt", "content": tc.content, "encoding": tc.encoding})
			require.NoError(t, err)
			rec := writeCapRequest(handler, sid, body)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Equal(t, tc.status == http.StatusOK, a.called)
			assert.Equal(t, tc.want, a.content)
		})
	}
}

func TestHandleWriteSavesPreviewLimitWithEscapes(t *testing.T) {
	content := strings.Repeat("\x01", maxReadBytes)
	body, err := json.Marshal(map[string]string{
		"path": "file.txt", "content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
	})
	require.NoError(t, err)
	require.Less(t, len(body), appsdk.MaxRequestBodyBytes)
	a := &writeCaptureAdapter{}
	handler, sid := writeCapRouter(t, a)
	rec := writeCapRequest(handler, sid, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.True(t, a.called)
	assert.True(t, a.content == content, "saved content differs")
}

func writeCapRouter(t *testing.T, a adapter.StorageAdapter) (http.Handler, string) {
	t.Helper()
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sid := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
	router := appsdk.NewRouter(appsdk.AppConfig{Name: "file-manager"}, store, nil, func(r chi.Router) {
		r.Post("/files/write", HandleWrite)
	})
	return router, sid
}

func writeCapRequest(handler http.Handler, sid string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/files/write", bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sid})
	req.AddCookie(&http.Cookie{Name: appsdk.CSRFCookieName("file-manager"), Value: "csrf-token"})
	req.Header.Set(appsdk.HeaderCSRF, "csrf-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}
