package carddav

import (
	"net/http"
	"strings"

	wcarddav "github.com/emersion/go-webdav/carddav"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
)

// HandlerConfig collects the collaborators NewHTTPHandler needs. DAV
// is the wcarddav.Backend implementation the handler delegates to;
// production wires the agent-locality *AgentBackend.
type HandlerConfig struct {
	Auth   caldav.MiddlewareConfig
	Prefix string
	DAV    wcarddav.Backend
}

// NewHTTPHandler returns an http.Handler that serves CardDAV under
// cfg.Prefix. AuthMiddleware (from internal/caldav) gates every
// request via HTTP Basic + the credential cache; guardedHandler stamps
// If-Match / If-None-Match onto the request context so DELETE / PUT
// see preconditions regardless of which backend implementation is in
// use.
func NewHTTPHandler(cfg HandlerConfig) http.Handler {
	if cfg.DAV == nil {
		panic("carddav: NewHTTPHandler requires a DAV backend")
	}
	prefix := strings.TrimRight(cfg.Prefix, "/")
	if prefix == "" {
		prefix = "/dav/contacts"
	}
	auth := caldav.AuthMiddleware(cfg.Auth)
	davHandler := &wcarddav.Handler{Backend: cfg.DAV, Prefix: prefix}
	return auth(guardedHandler(sanitizeServerErrors(davHandler)))
}

// WellKnownRedirect handles `/.well-known/carddav` by sending the
// authenticated client to its principal URL.
func WellKnownRedirect(cfg HandlerConfig) http.Handler {
	if cfg.DAV == nil {
		panic("carddav: WellKnownRedirect requires a DAV backend")
	}
	auth := caldav.AuthMiddleware(cfg.Auth)
	return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := cfg.DAV.CurrentUserPrincipal(r.Context())
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, principal, http.StatusPermanentRedirect)
	}))
}

func sanitizeServerErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&serverErrorSanitizer{ResponseWriter: w}, r)
	})
}

type serverErrorSanitizer struct {
	http.ResponseWriter
	status       int
	suppressBody bool
}

func (w *serverErrorSanitizer) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	if status < http.StatusInternalServerError {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.suppressBody = true
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.ResponseWriter.WriteHeader(status)
	_, _ = w.ResponseWriter.Write([]byte(http.StatusText(status) + "\n"))
}

func (w *serverErrorSanitizer) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.suppressBody {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
