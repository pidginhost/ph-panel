package api

import (
	"context"
	"encoding/json"
	"io"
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

// TestHandleReadRefusesFilesOverTheCap pins that a file over maxReadBytes is
// answered with 413 from its size alone, before the handler reads it into a
// process every tenant shares, while a small file still opens.
func TestHandleReadRefusesFilesOverTheCap(t *testing.T) {
	root := t.TempDir()
	big, err := os.Create(filepath.Join(root, "big.log"))
	require.NoError(t, err)
	require.NoError(t, big.Truncate(maxReadBytes+1))
	require.NoError(t, big.Close())
	require.NoError(t, os.WriteFile(filepath.Join(root, "small.txt"), []byte("hello"), 0o600))

	a, err := adapter.NewLocalAdapter(root)
	require.NoError(t, err)
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sessionID := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
	handler := appsdk.CookieSessionMiddleware(store, "file-manager")(http.HandlerFunc(HandleRead))
	read := func(name string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/files/read?path="+name, nil)
		req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sessionID})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := read("big.log")
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "file_too_large", body["error"])

	rec = read("small.txt")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var content fileContentResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &content))
	assert.Equal(t, "hello", content.Content)
}

type previewCapAdapter struct {
	adapter.StorageAdapter
	size      int64
	reader    *previewCapReader
	readCalls int
}

func (a *previewCapAdapter) Stat(context.Context, string) (*adapter.FileInfo, error) {
	return &adapter.FileInfo{Size: a.size}, nil
}

func (a *previewCapAdapter) Read(context.Context, string) (io.ReadCloser, error) {
	a.readCalls++
	return a.reader, nil
}

type previewCapReader struct {
	io.Reader
	read   int
	closed bool
}

func (r *previewCapReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.read += n
	return n, err
}

func (r *previewCapReader) Close() error {
	r.closed = true
	return nil
}

func TestHandleReadBoundsTransferAndClosesReader(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statSize   int64
		actualSize int
		status     int
		wantRead   int
	}{
		{"oversized stat", maxReadBytes + 1, 0, http.StatusRequestEntityTooLarge, 0},
		{"at limit", maxReadBytes, maxReadBytes, http.StatusOK, maxReadBytes},
		{"grew after stat", 1, maxReadBytes + 100, http.StatusRequestEntityTooLarge, maxReadBytes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &previewCapReader{Reader: strings.NewReader(strings.Repeat("x", tc.actualSize))}
			a := &previewCapAdapter{size: tc.statSize, reader: rc}
			store := appsdk.NewStore[adapter.StorageAdapter]()
			t.Cleanup(store.Close)
			sid := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
			req := httptest.NewRequest(http.MethodGet, "/api/files/read?path=file.txt", nil)
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("file-manager"), Value: sid})
			rec := httptest.NewRecorder()
			appsdk.CookieSessionMiddleware(store, "file-manager")(http.HandlerFunc(HandleRead)).ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.wantRead, rc.read)
			if tc.wantRead == 0 {
				assert.Zero(t, a.readCalls)
			} else {
				assert.Equal(t, 1, a.readCalls)
				assert.True(t, rc.closed)
			}
			if tc.status == http.StatusRequestEntityTooLarge {
				assert.JSONEq(t, `{"error":"file_too_large"}`, rec.Body.String())
			} else {
				var body fileContentResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assert.EqualValues(t, maxReadBytes, body.Size)
				assert.Len(t, body.Content, maxReadBytes)
			}
		})
	}
}
