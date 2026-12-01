package caldav

import (
	"net/http"
	"strings"

	wcaldav "github.com/emersion/go-webdav/caldav"
)

// HandlerConfig collects the collaborators NewHTTPHandler needs. DAV
// is the wcaldav.Backend implementation the handler delegates to;
// production wires the agent-locality *AgentBackend.
type HandlerConfig struct {
	Backend MiddlewareConfig
	Prefix  string
	DAV     wcaldav.Backend
}

// NewHTTPHandler returns an http.Handler that serves the CalDAV
// surface under cfg.Prefix. The wcaldav.Handler delegates verbs to
// cfg.DAV. MKCOL, REPORT calendar-query, and REPORT calendar-multiget
// on wcaldav.Handler reach the agent backend directly. REPORT
// free-busy-query is forwarded as a raw DAV request because go-webdav
// does not parse that report type.
func NewHTTPHandler(cfg HandlerConfig) http.Handler {
	if cfg.DAV == nil {
		panic("caldav: NewHTTPHandler requires a DAV backend")
	}
	prefix := strings.TrimRight(cfg.Prefix, "/")
	if prefix == "" {
		prefix = "/dav/calendar"
	}
	auth := AuthMiddleware(cfg.Backend)
	davHandler := &wcaldav.Handler{Backend: cfg.DAV, Prefix: prefix}
	if forwarder, ok := cfg.DAV.(freeBusyReportForwarder); ok {
		return auth(newFreeBusyForwardingHandler(forwarder, davHandler))
	}
	return auth(guardedDAVHandler(davHandler))
}

// WellKnownRedirect handles `/.well-known/caldav` by sending the
// authenticated client to its principal URL. Mount this at the
// `/.well-known/caldav` route in the panel's outer router; it is
// gated by the same Basic middleware as the rest of the surface.
func WellKnownRedirect(cfg HandlerConfig) http.Handler {
	if cfg.DAV == nil {
		panic("caldav: WellKnownRedirect requires a DAV backend")
	}
	auth := AuthMiddleware(cfg.Backend)
	return auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := cfg.DAV.CurrentUserPrincipal(r.Context())
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, principal, http.StatusPermanentRedirect)
	}))
}

// guardedDAVHandler wraps the wcaldav.Handler in withDAVRequestGuards
// so DELETE / PUT see If-Match / If-None-Match on the request context.
func guardedDAVHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(rw, withDAVRequestGuards(rw, r))
	})
}
