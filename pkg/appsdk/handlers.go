package appsdk

import (
	"net/http"
	"os"
	"path"
	"strings"
)

// HealthHandler returns a simple health check response.
func HealthHandler(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// InfoHandler returns an app info response with the given name and version.
func InfoHandler(name, version string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{
			"name":    name,
			"version": version,
		})
	}
}

// SPAHandler serves a single-page application from the given directory.
// Non-file requests fall through to index.html. API requests get 404.
//
// Every read is confined to staticDir by os.Root rather than by inspecting
// the request path: path.Clean only strips ".." from a path that already
// starts with "/", and a cleaned path says nothing about symlinks inside the
// directory that point out of it. os.Root refuses both, so the confinement
// does not depend on net/http having normalised the target first.
func SPAHandler(staticDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if containsDotDotPathElement(r.URL.Path) {
			// ServeFile rejected dot segments before opening either the asset
			// or the SPA fallback. Keep that boundary now that ServeContent
			// handles the already-confined file descriptor.
			http.Error(w, "invalid URL path", http.StatusBadRequest)
			return
		}
		// A deployment may replace staticDir atomically. Keep one root for the
		// complete response, but resolve it again so the next request sees the
		// replacement instead of an old directory held open indefinitely.
		root, err := os.OpenRoot(staticDir)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// A close error on the read-only root cannot change the response.
		defer func() { _ = root.Close() }()
		requestPath := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/")), "/")
		if requestPath == "." || requestPath == "" {
			requestPath = "index.html"
		}
		if serveConfinedFile(w, r, root, requestPath) {
			return
		}
		if serveConfinedFile(w, r, root, "index.html") {
			return
		}
		http.NotFound(w, r)
	}
}

func containsDotDotPathElement(name string) bool {
	for part := range strings.FieldsFuncSeq(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// serveConfinedFile serves name from root when it resolves to a regular file
// inside it, and reports whether it did. Any resolution that would leave the
// root fails the open and is reported as "not served".
func serveConfinedFile(w http.ResponseWriter, r *http.Request, root *os.Root, name string) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	// Read-only handle; a close error tells the caller nothing useful.
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if redirectCanonicalIndexPath(w, r) {
		return true
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return true
}

// redirectCanonicalIndexPath preserves ServeFile's relative redirect without
// giving it an unconfined filesystem path. The relative Location matters when
// the app is mounted below a URL prefix.
func redirectCanonicalIndexPath(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/index.html") {
		return false
	}
	if escapedPath := r.URL.EscapedPath(); strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%2F") {
		http.NotFound(w, r)
		return true
	}

	location := "./"
	if r.URL.RawQuery != "" {
		location += "?" + escapeRedirectControls(r.URL.RawQuery)
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusMovedPermanently)
	return true
}
