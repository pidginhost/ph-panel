package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// usageAdapter embeds a real LocalAdapter (satisfying StorageAdapter)
// and adds a DirectoryUsage implementation so the handler's
// type-assertion path is exercised without a live agent.
type usageAdapter struct {
	*adapter.LocalAdapter
	entries []adapter.DirUsageEntry
	gotPath string
	err     error
}

func (u *usageAdapter) DirectoryUsage(_ context.Context, path string) ([]adapter.DirUsageEntry, error) {
	u.gotPath = path
	return u.entries, u.err
}

func withAdapter(t *testing.T, r *http.Request, a adapter.StorageAdapter) *http.Request {
	t.Helper()
	store := appsdk.NewStore[adapter.StorageAdapter]()
	t.Cleanup(store.Close)
	sessionID := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")
	r.AddCookie(&http.Cookie{
		Name:  appsdk.SessionCookieName("file-manager"),
		Value: sessionID,
	})

	var authenticated *http.Request
	next := http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		authenticated = request
	})
	rec := httptest.NewRecorder()
	appsdk.CookieSessionMiddleware(store, "file-manager")(next).ServeHTTP(rec, r)
	if authenticated == nil {
		t.Fatalf("session middleware rejected test request: status=%d body=%s", rec.Code, rec.Body.String())
	}
	return authenticated
}

func TestHandleDirectoryUsage_ReturnsBreakdown(t *testing.T) {
	local, err := adapter.NewLocalAdapter(t.TempDir())
	if err != nil {
		t.Fatalf("local adapter: %v", err)
	}
	mock := &usageAdapter{
		LocalAdapter: local,
		entries: []adapter.DirUsageEntry{
			{Name: "public_html", Path: "public_html", IsDir: true, Size: 500},
			{Name: "readme.txt", Path: "readme.txt", IsDir: false, Size: 10},
		},
	}

	req := withAdapter(t, httptest.NewRequest(http.MethodGet, "/api/files/directory-usage?path=/", nil), mock)
	rec := httptest.NewRecorder()
	HandleDirectoryUsage(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if mock.gotPath != "." {
		t.Errorf("adapter path = %q, want normalized \".\"", mock.gotPath)
	}
	var resp struct {
		Entries []adapter.DirUsageEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Entries) != 2 || resp.Entries[0].Name != "public_html" || resp.Entries[0].Size != 500 {
		t.Errorf("unexpected entries: %+v", resp.Entries)
	}
}

func TestHandleDirectoryUsage_UnsupportedAdapter501(t *testing.T) {
	local, err := adapter.NewLocalAdapter(t.TempDir())
	if err != nil {
		t.Fatalf("local adapter: %v", err)
	}
	// Plain LocalAdapter does not implement DirectoryUsager.
	req := withAdapter(t, httptest.NewRequest(http.MethodGet, "/api/files/directory-usage?path=/", nil), local)
	rec := httptest.NewRecorder()
	HandleDirectoryUsage(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
}

func TestHandleDirectoryUsage_ReturnsEmptyArray(t *testing.T) {
	local, err := adapter.NewLocalAdapter(t.TempDir())
	if err != nil {
		t.Fatalf("local adapter: %v", err)
	}
	mock := &usageAdapter{LocalAdapter: local}
	req := withAdapter(t, httptest.NewRequest(http.MethodGet, "/api/files/directory-usage?path=/", nil), mock)
	rec := httptest.NewRecorder()

	HandleDirectoryUsage(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "{\"entries\":[]}\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestHandleDirectoryUsage_HidesAdapterErrorDetails(t *testing.T) {
	local, err := adapter.NewLocalAdapter(t.TempDir())
	if err != nil {
		t.Fatalf("local adapter: %v", err)
	}
	mock := &usageAdapter{LocalAdapter: local, err: errors.New("scan failed")}
	req := withAdapter(t, httptest.NewRequest(http.MethodGet, "/api/files/directory-usage?path=/", nil), mock)
	rec := httptest.NewRecorder()

	HandleDirectoryUsage(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Body.String(), "{\"error\":\"directory_usage_failed\"}\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

func TestHandleFileCapabilities_ReportsDirectoryUsageSupport(t *testing.T) {
	local, err := adapter.NewLocalAdapter(t.TempDir())
	if err != nil {
		t.Fatalf("local adapter: %v", err)
	}

	tests := []struct {
		name string
		a    adapter.StorageAdapter
		want string
	}{
		{name: "supported", a: &usageAdapter{LocalAdapter: local}, want: "{\"directory_usage\":true}\n"},
		{name: "unsupported", a: local, want: "{\"directory_usage\":false}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := withAdapter(t, httptest.NewRequest(http.MethodGet, "/api/files/capabilities", nil), tt.a)
			rec := httptest.NewRecorder()

			HandleFileCapabilities(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Body.String(); got != tt.want {
				t.Fatalf("body = %q, want %q", got, tt.want)
			}
		})
	}
}
