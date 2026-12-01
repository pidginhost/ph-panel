package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// spaHandler must confine every read to its static directory itself. A
// symlink placed inside that directory pointing outside it is reachable
// through an ordinary-looking request path, so path inspection alone is not
// confinement.
func TestSPAHandlerDoesNotFollowSymlinkOutOfStaticDir(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(staticDir, "leak.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	rec := httptest.NewRecorder()
	spaHandler(staticDir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/leak.txt", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want SPA fallback status 200", rec.Code)
	}
	if got := rec.Body.String(); got != "spa-index" {
		t.Fatalf("body = %q, want confined SPA fallback", got)
	}
}

// A request path that is not rooted must not escape either: path.Clean only
// removes ".." for a path that already starts with "/".
func TestSPAHandlerConfinesTraversalToStaticDir(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	secretDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secretDir, "secret.txt"), []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	handler := spaHandler(staticDir)
	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "relative traversal",
			path:       "../" + filepath.Base(secretDir) + "/secret.txt",
			wantStatus: http.StatusBadRequest,
			wantBody:   "invalid URL path\n",
		},
		{
			name:       "absolute path",
			path:       filepath.ToSlash(filepath.Join(secretDir, "secret.txt")),
			wantStatus: http.StatusOK,
			wantBody:   "spa-index",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/placeholder", nil)
			req.URL.Path = tt.path
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Body.String(); got != tt.wantBody {
				t.Fatalf("body = %q, want %q", got, tt.wantBody)
			}
		})
	}
}

// The normal path still works: a real asset is served, and an unknown route
// falls through to the SPA entry point.
func TestSPAHandlerServesAssetAndFallsBackToIndex(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	if err := os.Mkdir(filepath.Join(staticDir, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "assets", "encoded.js"), []byte("encoded-slash"), 0o644); err != nil {
		t.Fatalf("write encoded path asset: %v", err)
	}

	rec := httptest.NewRecorder()
	spaHandler(staticDir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if got := rec.Body.String(); got != "console.log(1)" {
		t.Fatalf("asset body = %q", got)
	}

	rec = httptest.NewRecorder()
	spaHandler(staticDir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets%2fencoded.js", nil))
	if got := rec.Body.String(); got != "encoded-slash" {
		t.Fatalf("encoded-slash asset body = %q", got)
	}

	rec = httptest.NewRecorder()
	spaHandler(staticDir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/deep/link", nil))
	if got := rec.Body.String(); got != "spa-index" {
		t.Fatalf("deep link body = %q, want the SPA index", got)
	}

	rec = httptest.NewRecorder()
	spaHandler(staticDir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/whatever", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/api/ route = %d, want 404", rec.Code)
	}
}

// A deployment can replace the static directory atomically. Holding one root
// open for the process lifetime keeps serving the directory that existed at
// startup, so a deploy appears to do nothing until the panel restarts.
func TestSPAHandlerServesReplacementStaticDir(t *testing.T) {
	parent := t.TempDir()
	staticDir := filepath.Join(parent, "static")
	if err := os.Mkdir(staticDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("old-build"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	handler := spaHandler(staticDir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Body.String(); got != "old-build" {
		t.Fatalf("first response = %q", got)
	}

	// Atomic replace, as a deploy would do.
	next := filepath.Join(parent, "next")
	if err := os.Mkdir(next, 0o755); err != nil {
		t.Fatalf("mkdir next: %v", err)
	}
	if err := os.WriteFile(filepath.Join(next, "index.html"), []byte("new-build"), 0o644); err != nil {
		t.Fatalf("write new index: %v", err)
	}
	if err := os.RemoveAll(staticDir); err != nil {
		t.Fatalf("remove old: %v", err)
	}
	if err := os.Rename(next, staticDir); err != nil {
		t.Fatalf("rename: %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Body.String(); got != "new-build" {
		t.Fatalf("after replacement = %q, want the new build", got)
	}
}

func TestSPAHandlerRecoversWhenStaticDirAppears(t *testing.T) {
	staticDir := filepath.Join(t.TempDir(), "static")
	handler := spaHandler(staticDir)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing static directory status = %d, want 404", rec.Code)
	}

	if err := os.Mkdir(staticDir, 0o755); err != nil {
		t.Fatalf("mkdir static: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("deployed-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("deployed static directory status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "deployed-index" {
		t.Fatalf("body = %q, want deployed-index", got)
	}
}

// http.ServeFile answered 400 for a path carrying a dot segment. Confinement
// alone changes that into a silent SPA fallback, which hides the attempt.
func TestSPAHandlerRejectsDotSegmentPaths(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	handler := spaHandler(staticDir)

	for _, target := range []string{
		"/../secret",
		"/assets/../../secret",
		`/..\secret`,
		"/%2e%2e/secret",
		"/assets%2f..%2fsecret",
		"/%2e%2e%5csecret",
	} {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

// http.ServeFile redirects /index.html to ./ so the canonical URL is the
// directory. The relative Location matters when the panel is mounted under a
// URL prefix.
func TestSPAHandlerRedirectsCanonicalIndexPath(t *testing.T) {
	staticDir := filepath.Join(t.TempDir(), "missing")
	handler := spaHandler(staticDir)

	tests := []struct {
		name       string
		path       string
		rawPath    string
		rawQuery   string
		wantStatus int
		want       string
	}{
		{
			name:       "without query",
			path:       "/index.html",
			wantStatus: http.StatusMovedPermanently,
			want:       "./",
		},
		{
			name:       "valid query",
			path:       "/client/index.html",
			rawQuery:   "b=two%20words&a=1",
			wantStatus: http.StatusMovedPermanently,
			want:       "./?a=1&b=two+words",
		},
		{
			name:       "header controls and malformed pair",
			path:       "/client/index.html",
			rawQuery:   "keep=line\r\nLocation:%20//evil.example/&bad=%zz",
			wantStatus: http.StatusMovedPermanently,
			want:       "./?keep=line%0D%0ALocation%3A+%2F%2Fevil.example%2F",
		},
		{
			name:       "all header controls",
			path:       "/client/index.html",
			rawQuery:   "keep=\x00\x01\x02\x03\x04\x05\x06\a\b\t\n\v\f\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f",
			wantStatus: http.StatusMovedPermanently,
			want:       "./?keep=%00%01%02%03%04%05%06%07%08%09%0A%0B%0C%0D%0E%0F%10%11%12%13%14%15%16%17%18%19%1A%1B%1C%1D%1E%1F%7F",
		},
		{
			name:       "only malformed pair",
			path:       "/client/index.html",
			rawQuery:   "bad=%zz",
			wantStatus: http.StatusMovedPermanently,
			want:       "./",
		},
		{
			name:       "encoded path separator",
			path:       "/client/index.html",
			rawPath:    "/client%2findex.html",
			wantStatus: http.StatusNotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/placeholder", nil)
			req.URL.Path = tt.path
			req.URL.RawPath = tt.rawPath
			req.URL.RawQuery = tt.rawQuery
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Header().Get("Location"); got != tt.want {
				t.Fatalf("Location = %q, want %q", got, tt.want)
			}
		})
	}
}
