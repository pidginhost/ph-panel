package appsdk

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPAHandler must confine every read to its static directory itself rather
// than trusting the caller to have rooted the path. path.Clean only removes
// ".." segments for a path that already starts with "/", so a relative
// request path walks straight out of the directory.
func TestSPAHandlerConfinesTraversalToStaticDir(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	handler := SPAHandler(staticDir)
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
			name:       "rooted traversal",
			path:       "/../../" + filepath.Base(secretDir) + "/secret.txt",
			wantStatus: http.StatusBadRequest,
			wantBody:   "invalid URL path\n",
		},
		{
			name:       "absolute path",
			path:       filepath.ToSlash(secret),
			wantStatus: http.StatusOK,
			wantBody:   "spa-index",
		},
		{
			name:       "NUL byte",
			path:       "/secret\x00.txt",
			wantStatus: http.StatusOK,
			wantBody:   "spa-index",
		},
		{
			name:       "Windows separators",
			path:       "..\\" + filepath.Base(secretDir) + "\\secret.txt",
			wantStatus: http.StatusBadRequest,
			wantBody:   "invalid URL path\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/placeholder", nil)
			// net/http normally guarantees a rooted path, but middleware and
			// tests can construct requests directly. Confinement must hold for
			// every URL.Path value accepted by the handler.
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

// A symlink inside the static directory pointing outside it must not be
// followed either — the confinement is about what is reachable, not about
// the shape of the request path.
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

	handler := SPAHandler(staticDir)
	req := httptest.NewRequest(http.MethodGet, "/leak.txt", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want SPA fallback status 200", rec.Code)
	}
	if got := rec.Body.String(); got != "spa-index" {
		t.Fatalf("body = %q, want confined SPA fallback", got)
	}
}

// Static assets are commonly deployed by renaming a complete replacement
// directory into place. A handler must resolve staticDir again for a later
// request instead of serving the old directory through a cached handle.
func TestSPAHandlerUsesReplacementStaticDir(t *testing.T) {
	parentDir := t.TempDir()
	staticDir := filepath.Join(parentDir, "static")
	if err := os.Mkdir(staticDir, 0o755); err != nil {
		t.Fatalf("create initial static directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("old-index"), 0o644); err != nil {
		t.Fatalf("write initial index: %v", err)
	}

	handler := SPAHandler(staticDir)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Body.String(); got != "old-index" {
		t.Fatalf("initial index body = %q, want old-index", got)
	}

	oldDir := filepath.Join(parentDir, "static-old")
	if err := os.Rename(staticDir, oldDir); err != nil {
		t.Fatalf("move initial static directory: %v", err)
	}
	if err := os.Mkdir(staticDir, 0o755); err != nil {
		t.Fatalf("create replacement static directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("new-index"), 0o644); err != nil {
		t.Fatalf("write replacement index: %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Body.String(); got != "new-index" {
		t.Fatalf("replacement index body = %q, want new-index", got)
	}
}

func TestSPAHandlerRecoversWhenStaticDirAppears(t *testing.T) {
	staticDir := filepath.Join(t.TempDir(), "static")
	handler := SPAHandler(staticDir)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing static directory status = %d, want 404", rec.Code)
	}

	if err := os.Mkdir(staticDir, 0o755); err != nil {
		t.Fatalf("create static directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("deployed-index"), 0o644); err != nil {
		t.Fatalf("write deployed index: %v", err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("deployed static directory status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "deployed-index" {
		t.Fatalf("deployed index body = %q, want deployed-index", got)
	}
}

func TestSPAHandlerPreservesHTTPFileServingSemantics(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<!doctype html><title>SPA</title>"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "asset.unknown"), []byte("0123456789"), 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	handler := SPAHandler(staticDir)

	t.Run("content type sniffing", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/asset.unknown", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want sniffed text/plain", got)
		}
	})

	t.Run("range request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/asset.unknown", nil)
		req.Header.Set("Range", "bytes=2-5")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("status = %d, want 206", rec.Code)
		}
		if got := rec.Header().Get("Content-Range"); got != "bytes 2-5/10" {
			t.Fatalf("Content-Range = %q, want bytes 2-5/10", got)
		}
		if got := rec.Body.String(); got != "2345" {
			t.Fatalf("range body = %q, want 2345", got)
		}
	})

	t.Run("index fallback", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/client/route", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want text/html", got)
		}
		if got := rec.Body.String(); got != "<!doctype html><title>SPA</title>" {
			t.Fatalf("fallback body = %q", got)
		}
	})

	t.Run("index path redirect", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/client/index.html?keep=1", nil))
		if rec.Code != http.StatusMovedPermanently {
			t.Fatalf("status = %d, want 301", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "./?keep=1" {
			t.Fatalf("Location = %q, want ./?keep=1", got)
		}
	})
}

// The legacy-parameter strip redirects to the same page with the credential
// carrying parameters removed. That Location must always be root-relative:
// URL.RequestURI() returns an absolute URL when the parsed request target is
// opaque, which would turn the strip into an open redirect.
func TestStripLegacyLaunchParametersRedirectsRootRelative(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(r *http.Request)
	}{
		{
			name:   "opaque target",
			mutate: func(r *http.Request) { r.URL.Opaque = "//evil.example/steal" },
		},
		{
			name:   "scheme-relative path",
			mutate: func(r *http.Request) { r.URL.Path = "//evil.example/steal" },
		},
		{
			name: "absolute-form target",
			mutate: func(r *http.Request) {
				r.URL.Scheme = "https"
				r.URL.Host = "evil.example"
			},
		},
		{
			name:   "literal backslashes",
			mutate: func(r *http.Request) { r.URL.Path = `\\evil.example\steal` },
		},
		{
			name: "encoded leading slashes",
			mutate: func(r *http.Request) {
				r.URL.Path = "//evil.example/steal"
				r.URL.RawPath = "%2f%2fevil.example%2fsteal"
			},
		},
		{
			name: "userinfo and authority",
			mutate: func(r *http.Request) {
				r.URL.Scheme = "https"
				r.URL.User = url.UserPassword("trusted.example", "password")
				r.URL.Host = "evil.example"
			},
		},
		{
			name: "header control bytes",
			mutate: func(r *http.Request) {
				r.URL.RawQuery = "keep=1\r\nLocation: //evil.example/steal&token=jwt-secret"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, "/?keep=1&token=jwt-secret", nil)
			tt.mutate(req)

			rec := httptest.NewRecorder()
			stripLegacyLaunchParameters("")(next).ServeHTTP(rec, req)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			loc := rec.Header().Get("Location")
			if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
				t.Fatalf("Location = %q, want a root-relative path", loc)
			}
			if len(loc) > 1 && loc[1] == '\\' {
				t.Fatalf("Location = %q, browser treats a leading backslash as an authority", loc)
			}
			if strings.ContainsAny(loc, "\r\n\x00") {
				t.Fatalf("Location contains an HTTP header control byte: %q", loc)
			}
			// What matters is that the browser resolves this against the
			// current origin: no scheme, no authority. A hostile hostname
			// surviving as a path segment ("/evil.example/steal") is just a
			// path on this app and is harmless.
			parsed, err := url.Parse(loc)
			if err != nil {
				t.Fatalf("Location %q does not parse: %v", loc, err)
			}
			if parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" {
				t.Fatalf("Location %q is not same-origin (scheme=%q host=%q opaque=%q)",
					loc, parsed.Scheme, parsed.Host, parsed.Opaque)
			}
			if strings.Contains(loc, "jwt-secret") {
				t.Fatalf("Location retained the stripped credential: %q", loc)
			}
		})
	}
}
