// Router wires the chi mux + middleware chain + binary handlers +
// JMAP-envelope RPC dispatcher into one http.Handler. cmd/server/main.go
// constructs a RouterDeps with every collaborator and calls NewRouter
// to produce the listener-ready Handler. Everything below the RouterDeps
// struct is plumbing: route mounts, the per-session mailclient pool, the
// PWA manifest payload, and the rpc wrapper that emits cookie markers
// the SPA's Session/login + Session/logout responses request.
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

// Version is set by the release bundle linker.
var Version = "phase-6"

// chi checks its method map before dispatching to mounted handlers.
// Register the DAV extension verbs served by CalDAV, CardDAV, and the
// DAV proxy once at package import so every router instance can route
// them to the owning handler.
func init() {
	for _, method := range []string{"PROPFIND", "REPORT", "MKCOL", "MKCALENDAR"} {
		chi.RegisterMethod(method)
	}
}

// RouterDeps is the explicit collaborator bundle cmd/server hands to
// NewRouter. Field-by-field assignment at the call site doubles as a
// startup contract: missing collaborators surface as nil at NewRouter
// time, never at request time.
type RouterDeps struct {
	Dispatcher       *Dispatcher
	RealIP           *RealIP
	OriginCheckMW    func(http.Handler) http.Handler
	SecurityMW       func(http.Handler) http.Handler
	SessionMW        func(http.Handler) http.Handler
	RPCSessionMW     func(http.Handler) http.Handler
	CSRFMW           func(http.Handler) http.Handler
	Upload           http.HandlerFunc
	Blob             http.HandlerFunc
	Attachment       http.HandlerFunc
	ImgProxy         http.HandlerFunc
	EventStream      http.HandlerFunc // Phase 3: GET /api/events SSE
	PushPublicKey    http.HandlerFunc // Phase 3: GET /api/push/public-key (unauthenticated)
	CalDAV           http.Handler     // Phase 4: /dav/calendar/* CalDAV (Basic auth)
	CalDAVWellKnown  http.Handler     // Phase 4: /.well-known/caldav redirect
	CardDAV          http.Handler     // Phase 5: /dav/contacts/* CardDAV (Basic auth)
	CardDAVWellKnown http.Handler     // Phase 5: /.well-known/carddav redirect
	DAVProxyCalendar http.Handler     // Phase 6: /dav-proxy/calendar/* same-origin DAV proxy (session+csrf)
	DAVProxyContacts http.Handler     // Phase 6: /dav-proxy/contacts/* same-origin DAV proxy (session+csrf)
	BlobProxy        http.Handler     // Phase 6 D4: /dav-proxy/blob/{sha} session+csrf gated attachment-blob proxy
	SPAFallback      http.HandlerFunc
}

// NewRouter assembles the production chi router. The middleware chain
// runs in declaration order; security-header injection comes first so
// every response (including the 401 problem+json from
// SessionMiddleware) carries the same CSP / HSTS / nosniff trio.
//
// Mounts:
//   - GET /api/health: unauthenticated 200 liveness probe.
//   - GET /api/info: unauthenticated build-info JSON.
//   - GET /api/manifest.webmanifest: unauthenticated PWA manifest.
//   - POST /api/rpc: JMAP-envelope dispatcher with optional session
//     context and CSRF only when a session cookie is present.
//   - POST /api/upload: session+csrf gated multipart upload.
//   - GET  /api/blob/{id}: session gated blob fetch.
//   - GET  /api/attachment/{mailbox_id}/{uidvalidity}/{uid}/{part}:
//     session gated download of one received attachment from the
//     session's own IMAP mailbox (see attachment.go).
//   - GET  /api/img-proxy: session gated remote-image fetch.
//   - everything else: SPAFallback (static file server).
func NewRouter(d RouterDeps) http.Handler {
	r := chi.NewRouter()
	// Request logging + panic recovery are operational concerns: they
	// belong at the very outside so a panic in any inner middleware
	// still produces a 500 response rather than tearing down the
	// goroutine. RequestID stamps a per-call correlation id used by
	// slog-context middleware in later phases. It copies a client's
	// X-Request-Id, so it is for log correlation only and must never
	// key security state.
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	if d.RealIP != nil {
		r.Use(d.RealIP.Middleware())
	}
	r.Use(CaptureUserAgent())
	if d.SecurityMW != nil {
		r.Use(d.SecurityMW)
	}
	if d.OriginCheckMW != nil {
		r.Use(d.OriginCheckMW)
	}
	r.Use(pkgmetrics.HTTPMiddleware)

	r.Get("/api/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/api/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"version":          Version,
			"storage_locality": "agent",
		})
	})
	r.Get("/api/manifest.webmanifest", manifestHandler)

	// Phase 3 WebPush. The VAPID public key is a non-secret value the
	// SPA needs to subscribe a service worker; the endpoint is
	// unauthenticated (cacheable for 5 min) so the SW can call it on
	// boot. Returns 503 when the deployment has no VAPID config so the
	// SPA can disable push UI cleanly.
	if d.PushPublicKey != nil {
		r.Get("/api/push/public-key", d.PushPublicKey)
	}

	// Phase 4 CalDAV. DAV clients (Apple Calendar, Thunderbird,
	// DAVx5) come in here with HTTP Basic credentials; cookies are
	// not involved and the CSRF gate does not apply. The handler is
	// mounted outside the cookie/CSRF route group so the browser SPA
	// never accidentally negotiates Basic.
	if d.CalDAV != nil {
		r.Mount("/dav/calendar", d.CalDAV)
	}
	if d.CalDAVWellKnown != nil {
		r.Method(http.MethodGet, "/.well-known/caldav", d.CalDAVWellKnown)
		r.Method("PROPFIND", "/.well-known/caldav", d.CalDAVWellKnown)
	}

	// Phase 5 CardDAV. Same shape as CalDAV: DAV clients come in
	// with HTTP Basic credentials, cookies are not involved, CSRF
	// does not apply.
	if d.CardDAV != nil {
		r.Mount("/dav/contacts", d.CardDAV)
	}
	if d.CardDAVWellKnown != nil {
		r.Method(http.MethodGet, "/.well-known/carddav", d.CardDAVWellKnown)
		r.Method("PROPFIND", "/.well-known/carddav", d.CardDAVWellKnown)
	}

	dispatch := rpcHandler(d.Dispatcher)
	rpc := http.Handler(dispatch)
	if d.CSRFMW != nil {
		rpc = csrfWhenSessionCookie(d.CSRFMW, d.OriginCheckMW)(rpc)
	}
	if d.RPCSessionMW != nil {
		protected := rpc
		rpc = d.RPCSessionMW(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// A browser can retain the HttpOnly cookie past server-side
			// expiry. With an accepted Origin and no live session, handle
			// login like any other anonymous request.
			if _, ok := SessionFromContext(req.Context()); !ok && d.OriginCheckMW != nil && req.Header.Get("Origin") != "" {
				dispatch.ServeHTTP(w, req)
				return
			}
			protected.ServeHTTP(w, req)
		}))
	}
	r.Post("/api/rpc", rpc.ServeHTTP)

	r.Group(func(g chi.Router) {
		if d.SessionMW != nil {
			g.Use(d.SessionMW)
		}
		if d.CSRFMW != nil {
			g.Use(d.CSRFMW)
		}
		if d.Upload != nil {
			g.Post("/api/upload", d.Upload)
		}
		if d.Blob != nil {
			g.Get("/api/blob/{id}", d.Blob)
		}
		if d.Attachment != nil {
			g.Get(attachmentRoutePattern, d.Attachment)
		}
		if d.ImgProxy != nil {
			g.Get("/api/img-proxy", d.ImgProxy)
		}
		// Phase 3 SSE. The session middleware is applied via this
		// group, but the SSE handler itself accepts an opaque
		// stream_token query (minted by EventStreamToken/create)
		// and validates that the cookie-backed session matches the
		// token's session_id. CSRF protection does not apply here
		// because native EventSource cannot set headers.
		if d.EventStream != nil {
			g.Get("/api/events", d.EventStream)
		}
		// Phase 6 DAV-over-panel proxy. Same-origin SPA route that
		// forwards CalDAV / CardDAV verbs to the tenant agent with a
		// session-derived Basic credential. SessionMiddleware enforces
		// auth; CSRFMiddleware enforces double-submit on every
		// state-changing DAV verb (PROPFIND / REPORT are read-only but
		// gating them too keeps the rule trivial: only safe HTTP
		// methods skip CSRF, and DAV verbs are not in that set).
		if d.DAVProxyCalendar != nil {
			g.Mount("/dav-proxy/calendar", d.DAVProxyCalendar)
		}
		if d.DAVProxyContacts != nil {
			g.Mount("/dav-proxy/contacts", d.DAVProxyContacts)
		}
		// Phase 6 D4 blob proxy. Same session+csrf gating as the
		// other dav-proxy mounts; mounted only when agent locality
		// is active so the SPA's locality probe (/api/info) is the
		// single source of truth for whether the route exists.
		if d.BlobProxy != nil {
			g.Mount("/dav-proxy/blob", d.BlobProxy)
		}
	})

	if d.SPAFallback != nil {
		r.NotFound(d.SPAFallback)
	} else {
		r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
	}
	return r
}

// OptionalSessionMiddleware loads CookieSession into request context
// when it is present and valid. Missing, malformed, or expired cookies
// deliberately fall through without a context session so the RPC
// method handler can return its method-level notAuthenticated problem.
func OptionalSessionMiddleware(svc *domainsession.Service) func(http.Handler) http.Handler {
	if svc == nil {
		panic("webmail/http: OptionalSessionMiddleware requires a non-nil session.Service")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(CookieSession)
			if err != nil || c.Value == "" {
				next.ServeHTTP(w, r)
				return
			}
			id, err := uuid.Parse(c.Value)
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}
			sess, err := svc.Get(r.Context(), id)
			if err != nil {
				if errors.Is(err, domainsession.ErrNotFound) {
					next.ServeHTTP(w, r)
					return
				}
				writeProblem(w, http.StatusInternalServerError, "urn:phpanel:webmail:problem:session-store", "session store error", "session store unavailable")
				return
			}
			ctx := context.WithValue(r.Context(), ctxSession, sess)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func csrfWhenSessionCookie(csrfMW, originMW func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	if csrfMW == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		protected := csrfMW(next)
		var primed http.Handler
		if originMW != nil {
			primed = originMW(next)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(CookieSession)
			if err != nil || c.Value == "" {
				next.ServeHTTP(w, r)
				return
			}
			// Cold-load CSRF priming: a deep-link hard refresh arrives
			// with a valid HttpOnly session cookie but no readable csrf
			// cookie (login set it, the refresh did not re-run login).
			// The very first Session/me would otherwise 403 on the csrf
			// gate before it can re-mint the cookie. Let that single
			// token-priming read through -- and only that read. The
			// exemption is gated on four conditions, all required:
			//   1. a csrf cookie is ABSENT (a present cookie always
			//      enforces, so the token-mismatch path is unaffected),
			//   2. the body's method_calls contain ONLY Session/me, a
			//      side-effect-free re-validation that mutates nothing,
			//   3. a valid session cookie is present (checked above),
			//   4. the request carries an Origin the origin check
			//      accepts; without one the csrf gate stands in for it.
			// Session/me then re-issues the csrf cookie via the refresh
			// marker, so the batched data RPCs later in the same page
			// load carry it and pass the gate normally.
			if csrf, cerr := r.Cookie(CookieCSRF); cerr != nil || csrf.Value == "" {
				if primed != nil && r.Header.Get("Origin") != "" && isCSRFPrimingRequest(r) {
					primed.ServeHTTP(w, r)
					return
				}
			}
			protected.ServeHTTP(w, r)
		})
	}
}

// csrfPrimingMethod is the single safe read the CSRF gate lets through
// when no csrf cookie is present yet. It re-validates the session and
// re-issues the double-submit token; it mutates no state.
const csrfPrimingMethod = "Session/me"

// isCSRFPrimingRequest reports whether r is a token-priming RPC batch:
// a body whose method_calls are all csrfPrimingMethod. It restores
// r.Body before returning so either the downstream dispatcher or the
// normal CSRF failure path sees the same body the client sent. A body
// that cannot be read or parsed, exceeds the peek cap, or names any
// other method is not priming and falls through to normal CSRF
// enforcement.
func isCSRFPrimingRequest(r *http.Request) bool {
	if r.Body == nil {
		return false
	}
	body := r.Body
	buf, err := io.ReadAll(io.LimitReader(body, csrfPrimingBodyLimit+1))
	if err != nil {
		r.Body = replayRequestBody(buf, body)
		return false
	}
	if int64(len(buf)) > csrfPrimingBodyLimit {
		r.Body = replayRequestBody(buf, body)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(buf))

	env, problem := decodeRequest(bytes.NewReader(buf))
	if problem != nil {
		return false
	}
	if len(env.MethodCalls) == 0 {
		return false
	}
	for i, raw := range env.MethodCalls {
		call, problem := parseMethodCall(i, raw)
		if problem != nil || call.name != csrfPrimingMethod {
			return false
		}
	}
	return true
}

type replayBody struct {
	io.Reader
	io.Closer
}

func replayRequestBody(prefix []byte, rest io.ReadCloser) io.ReadCloser {
	if rest == nil {
		return io.NopCloser(bytes.NewReader(prefix))
	}
	return replayBody{
		Reader: io.MultiReader(bytes.NewReader(prefix), rest),
		Closer: rest,
	}
}

// csrfPrimingBodyLimit caps the body the priming peek reads. A real
// Session/me priming batch is a few hundred bytes; the cap stops a
// hostile caller from forcing an unbounded read in the gate while the
// request still has no csrf cookie.
const csrfPrimingBodyLimit int64 = 64 << 10

// OriginCheckWithSameOrigin keeps the configured allowlist while also
// accepting browser POSTs from the webmail app's own origin. That
// covers deployments where webmail is served on a distinct app host
// from the panel iframe origin.
func OriginCheckWithSameOrigin(allowed []string) func(http.Handler) http.Handler {
	set := make(map[string]struct{}, len(allowed))
	for _, a := range allowed {
		norm := normalizeOriginForCompare(a)
		if norm == "" {
			continue
		}
		set[norm] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			rawOrigin := r.Header.Get("Origin")
			if rawOrigin == "" {
				next.ServeHTTP(w, r)
				return
			}
			// An opaque or malformed origin is not an absent header.
			// CSRF priming relies on this check without a token pair.
			origin := normalizeOriginForCompare(rawOrigin)
			if origin == "" {
				writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:origin", "origin not allowed", "request Origin is invalid")
				return
			}
			if _, ok := set[origin]; ok {
				next.ServeHTTP(w, r)
				return
			}
			if origin == requestSelfOrigin(r) {
				next.ServeHTTP(w, r)
				return
			}
			writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:origin", "origin not allowed", "request Origin is not in the allowlist")
		})
	}
}

func requestSelfOrigin(r *http.Request) string {
	scheme := "http"
	if requestIsSecure(r) {
		scheme = "https"
	}
	return scheme + "://" + strings.ToLower(strings.TrimRight(strings.TrimSpace(r.Host), "/"))
}

func normalizeOriginForCompare(raw string) string {
	value := strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
	if value == "" {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Path != "" && u.Path != "/" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// rpcHandler turns a Dispatcher into a chi-mounted POST handler. The
// wrapper additionally inspects every MethodResponse before flushing
// the envelope so it can translate Session/login + Session/logout
// marker fields (session_state, csrf_token, expires_at, clear_session)
// into matching Set-Cookie headers on the way out.
//
// The double-write protocol (HttpOnly session cookie + readable
// double-submit CSRF cookie) is the only place the http layer touches
// cookies; the SPA cannot mint either side because the session id is
// only emitted in the Set-Cookie header (never echoed into JSON). This
// keeps the RPC envelope free of secrets that would otherwise live in
// any response cache.
func rpcHandler(d *Dispatcher) http.HandlerFunc {
	if d == nil {
		return func(w http.ResponseWriter, _ *http.Request) {
			writeProblem(w, http.StatusInternalServerError, ProblemInternal, "rpc dispatcher unavailable", "router was wired without a dispatcher")
		}
	}
	// One gate per router. Batches for the same session queue behind
	// each other so they cannot interleave on the session's single
	// stateful IMAP connection; see sessionGate.
	var gate sessionGate
	return func(w http.ResponseWriter, r *http.Request) {
		// Scope the defer to Dispatch. Response encoding can block on a slow
		// client, but it does not touch the session's IMAP connection.
		resp, err, dispatched := func() (Response, error, bool) {
			if s, ok := SessionFromContext(r.Context()); ok {
				release, acquired := gate.acquire(r.Context(), s.ID)
				if !acquired {
					return Response{}, nil, false
				}
				defer release()
			}
			resp, err := d.Dispatch(r.Context(), r.Body)
			return resp, err, true
		}()
		if !dispatched {
			return
		}
		if err != nil {
			var p *Problem
			if errors.As(err, &p) {
				status := p.Status
				if status == 0 {
					status = http.StatusBadRequest
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				if encErr := json.NewEncoder(w).Encode(p); encErr != nil {
					return
				}
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		applySessionMarkers(w, r, resp)
		writeJSON(w, http.StatusOK, resp)
	}
}

// applySessionMarkers walks the response's MethodResponses looking for
// the Session/login + Session/logout marker payloads and emits the
// matching Set-Cookie headers. We accept any method name that yields
// either a session_state/csrf_token pair or a clear_session=true flag
// so future Session/* methods do not require new switch arms.
func applySessionMarkers(w http.ResponseWriter, r *http.Request, resp Response) {
	secure := requestIsSecure(r)
	for _, mr := range resp.MethodResponses {
		raw, ok := mr[1].(json.RawMessage)
		if !ok || len(raw) == 0 {
			continue
		}
		if applyLoginMarker(w, raw, secure) {
			continue
		}
		if applyCSRFRefreshMarker(w, raw, secure) {
			continue
		}
		applyLogoutMarker(w, raw, secure)
	}
}

// loginMarker mirrors SessionLoginOut (kept private to avoid an import
// cycle from http -> http/methods).
type loginMarker struct {
	SessionState string    `json:"session_state"`
	CSRFToken    string    `json:"csrf_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// logoutMarker mirrors SessionLogoutOut.
type logoutMarker struct {
	ClearSession bool `json:"clear_session"`
}

// csrfRefreshMarker mirrors the csrf re-issue fields on SessionMeOut. A
// Session/me response carries a csrf_token (the token already bound to
// the live session row) without a session_state -- the session cookie
// is HttpOnly and already valid on these requests, so only the readable
// double-submit cookie needs refreshing. The absent session_state is
// what distinguishes this marker from the login marker.
type csrfRefreshMarker struct {
	SessionState string    `json:"session_state"`
	CSRFToken    string    `json:"csrf_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func applyLoginMarker(w http.ResponseWriter, raw json.RawMessage, secure bool) bool {
	var m loginMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	if m.SessionState == "" || m.CSRFToken == "" {
		return false
	}
	// Sanity-check the SessionState as a UUID: the cookie value goes
	// straight into SessionMiddleware's uuid.Parse, so a non-UUID would
	// already be rejected on the next request -- emitting it would
	// confuse the SPA. Refusing here keeps the marker contract tight.
	if _, err := uuid.Parse(m.SessionState); err != nil {
		return false
	}
	maxAge := 0
	if !m.ExpiresAt.IsZero() {
		if d := time.Until(m.ExpiresAt); d > 0 {
			maxAge = int(d.Seconds())
		}
	}
	// #nosec G124 -- HttpOnly+SameSite set; Secure is variable to allow HTTP in dev.
	http.SetCookie(w, &http.Cookie{
		Name:     CookieSession,
		Value:    m.SessionState,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
	setCSRFCookie(w, m.CSRFToken, secure, maxAge)
	return true
}

// applyCSRFRefreshMarker re-issues the readable CSRF cookie when a
// Session/me response carries a csrf_token. It is the cold-load
// counterpart to applyLoginMarker: on a deep-link hard refresh the
// browser still holds the HttpOnly session cookie but lost the csrf
// cookie, so the first Session/me re-mints it here and the batched data
// RPCs later in the same page load carry it. Only the csrf cookie is
// touched -- the session cookie stays as the client sent it.
//
// The login marker is tried first and consumes any response that also
// carries a session_state, so a Session/login response never reaches
// this function; we additionally bail when session_state is present to
// keep the two markers mutually exclusive.
func applyCSRFRefreshMarker(w http.ResponseWriter, raw json.RawMessage, secure bool) bool {
	var m csrfRefreshMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	if m.SessionState != "" || m.CSRFToken == "" || m.ExpiresAt.IsZero() {
		return false
	}
	d := time.Until(m.ExpiresAt)
	if d <= 0 {
		return false
	}
	maxAge := int(d.Seconds())
	if maxAge <= 0 {
		return false
	}
	setCSRFCookie(w, m.CSRFToken, secure, maxAge)
	return true
}

func setCSRFCookie(w http.ResponseWriter, token string, secure bool, maxAge int) {
	// #nosec G124 -- HttpOnly intentionally false (double-submit CSRF pattern needs JS read), Secure+SameSite set.
	http.SetCookie(w, &http.Cookie{
		Name:     CookieCSRF,
		Value:    token,
		Path:     "/",
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

func applyLogoutMarker(w http.ResponseWriter, raw json.RawMessage, secure bool) bool {
	var m logoutMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	if !m.ClearSession {
		return false
	}
	// #nosec G124 -- HttpOnly+SameSite set; Secure is variable to allow HTTP in dev.
	http.SetCookie(w, &http.Cookie{
		Name:     CookieSession,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
	// #nosec G124 -- HttpOnly intentionally false (double-submit CSRF clearing matches issuance), Secure+SameSite set.
	http.SetCookie(w, &http.Cookie{
		Name:     CookieCSRF,
		Value:    "",
		Path:     "/",
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
	return true
}

// requestIsSecure reports whether the request reached us over TLS,
// either directly or via a trusted reverse proxy that set
// X-Forwarded-Proto. The header is ignored from any other peer, the same
// trust decision RealIP makes for X-Forwarded-For.
func requestIsSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if trusted, _ := r.Context().Value(ctxTrustedPeer).(bool); !trusted {
		return false
	}
	proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")))
	return proto == "https"
}

// manifestHandler serves the static PWA manifest. The payload is
// embedded as a string constant so the binary does not depend on a
// runtime manifest file. Future locale-aware variants can switch on
// the Accept-Language header without changing the route.
func manifestHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	_, _ = w.Write([]byte(webmailManifestJSON))
}

const webmailManifestJSON = `{
  "name": "PH Panel Webmail",
  "short_name": "Webmail",
  "start_url": "/inbox",
  "display": "standalone",
  "background_color": "#ffffff",
  "theme_color": "#4f46e5",
  "icons": [
    {"src": "/favicon.svg", "sizes": "any", "type": "image/svg+xml"}
  ],
  "shortcuts": [
    {"name": "Compose", "url": "/compose"},
    {"name": "Inbox", "url": "/inbox"}
  ]
}`

// MailclientPool keeps one *mailclient.MailClient alive per session id
// so consecutive Email/* RPC calls reuse one IMAP connection rather
// than dialling fresh per request. The pool is intentionally
// in-memory: webmail traffic is session-affined per backend instance
// and a cluster-wide pool would belong in a service mesh, not here.
//
// Concurrency: callers hold no lock; every method takes the pool mutex
// for the duration of map mutation. The stored *MailClient itself
// guards its own IMAP connection with a mutex, so concurrent Email/*
// requests against the same session serialise inside the mailclient.
type MailclientPool struct {
	mu       sync.Mutex
	clients  map[uuid.UUID]*mailclient.MailClient
	dialing  map[uuid.UUID]*dialEntry
	failures map[uuid.UUID]dialFailure
}

// dialEntry broadcasts one completed dial to every caller that joined it.
// The entry stays valid after removal from dialing because waiters hold its
// pointer until done closes.
type dialEntry struct {
	done        chan struct{}
	err         error
	invalidated bool
	retry       bool
}

type dialFailure struct {
	err     error
	retryAt time.Time
}

const (
	mailclientRedialRetryDelay     = 5 * time.Second
	mailclientRedialTimeout        = 15 * time.Second
	mailclientSessionLogoutTimeout = 5 * time.Second
)

// NewMailclientPool returns an empty pool ready to accept sessions.
func NewMailclientPool() *MailclientPool {
	return &MailclientPool{
		clients:  map[uuid.UUID]*mailclient.MailClient{},
		dialing:  map[uuid.UUID]*dialEntry{},
		failures: map[uuid.UUID]dialFailure{},
	}
}

// GetOrDial returns the session's cached mailclient, dialling a fresh one
// through dial when the pool has none.
//
// The pool is in-memory and was populated only at Session/login, so a
// webmail restart left every still-valid session with no connection: the
// session cookie kept working while every mail call failed, and because
// that surfaces as a 500 rather than a 401 the SPA never redirected to
// login. It stayed broken until the user signed out and back in. Dialling
// on a cache miss makes a restart survivable.
//
// Dials are single-flight per session and the result is cached before it is
// published, so concurrent callers share one connection. Transient failures
// are briefly cached; authentication failures remain cached until the stale
// session is removed so repeated requests cannot lock the mailbox account.
func (p *MailclientPool) GetOrDial(
	ctx context.Context,
	sessionID uuid.UUID,
	dial func(context.Context) (*mailclient.MailClient, error),
) (*mailclient.MailClient, error) {
	if p == nil || sessionID == uuid.Nil || dial == nil {
		return nil, ErrNoMailclient
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if mc := p.clients[sessionID]; mc != nil {
			p.mu.Unlock()
			return mc, nil
		}
		if failure, ok := p.failures[sessionID]; ok {
			if failure.retryAt.IsZero() || time.Now().Before(failure.retryAt) {
				p.mu.Unlock()
				return nil, failure.err
			}
			delete(p.failures, sessionID)
		}
		if p.dialing == nil {
			p.dialing = map[uuid.UUID]*dialEntry{}
		}
		if entry := p.dialing[sessionID]; entry != nil {
			p.mu.Unlock()
			select {
			case <-entry.done:
				if entry.err != nil {
					if entry.retry && ctx.Err() == nil {
						continue
					}
					return nil, entry.err
				}
				if mc, ok := p.Lookup(sessionID); ok && mc != nil {
					return mc, nil
				}
				return nil, ErrNoMailclient
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		entry := &dialEntry{done: make(chan struct{})}
		p.dialing[sessionID] = entry
		p.mu.Unlock()

		mc, err := dial(ctx)
		if err == nil && mc == nil {
			err = ErrNoMailclient
		}

		p.mu.Lock()
		delete(p.dialing, sessionID)
		var closeClient *mailclient.MailClient
		switch {
		case entry.invalidated:
			entry.err = ErrNoMailclient
			closeClient = mc
		case err != nil:
			entry.err = err
			entry.retry = ctx.Err() != nil
			closeClient = mc
			if !entry.retry {
				if p.failures == nil {
					p.failures = map[uuid.UUID]dialFailure{}
				}
				retryAt := time.Now().Add(mailclientRedialRetryDelay)
				if mailclient.IsAuthenticationError(err) {
					retryAt = time.Time{}
				}
				p.failures[sessionID] = dialFailure{err: err, retryAt: retryAt}
			}
		case p.clients[sessionID] != nil && p.clients[sessionID] != mc:
			// A concurrent login wins. Its client may already be serving a
			// request, so only the redundant dial is closed.
			closeClient = mc
			mc = p.clients[sessionID]
		default:
			p.clients[sessionID] = mc
			delete(p.failures, sessionID)
		}
		close(entry.done)
		p.mu.Unlock()
		if closeClient != nil {
			_ = closeClient.Close()
		}
		if entry.err != nil {
			return nil, entry.err
		}
		return mc, nil
	}
}

// dialSize reports how many sessions have a dial in flight. Used by the
// leak regression test.
func (p *MailclientPool) dialSize() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.dialing)
}

// Put stores mc under sessionID. An existing client under the same id
// is closed first so a re-login during an active session does not leak
// the previous connection.
func (p *MailclientPool) Put(sessionID uuid.UUID, mc *mailclient.MailClient) {
	if mc == nil || sessionID == uuid.Nil {
		return
	}
	p.mu.Lock()
	old := p.clients[sessionID]
	p.clients[sessionID] = mc
	delete(p.failures, sessionID)
	if entry := p.dialing[sessionID]; entry != nil {
		entry.invalidated = false
	}
	p.mu.Unlock()
	if old != nil && old != mc {
		_ = old.Close()
	}
}

// Lookup returns the mailclient bound to sessionID, if any.
func (p *MailclientPool) Lookup(sessionID uuid.UUID) (*mailclient.MailClient, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mc, ok := p.clients[sessionID]
	return mc, ok
}

// Drop removes and closes the mailclient bound to sessionID. Safe to
// call on a missing id (Logout idempotency).
func (p *MailclientPool) Drop(sessionID uuid.UUID) {
	p.mu.Lock()
	mc := p.clients[sessionID]
	delete(p.clients, sessionID)
	delete(p.failures, sessionID)
	if entry := p.dialing[sessionID]; entry != nil {
		entry.invalidated = true
	}
	p.mu.Unlock()
	if mc != nil {
		_ = mc.Close()
	}
}

// SessionIDs returns every session id the pool holds anything for: a
// cached client, a remembered dial failure, or a dial in flight. The
// session sweeper checks them against the session store and Drops the
// ones whose session has ended, so a connection lives no longer than
// its session.
func (p *MailclientPool) SessionIDs() []uuid.UUID {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := make(map[uuid.UUID]struct{}, len(p.clients)+len(p.failures)+len(p.dialing))
	for id := range p.clients {
		seen[id] = struct{}{}
	}
	for id := range p.failures {
		seen[id] = struct{}{}
	}
	for id := range p.dialing {
		seen[id] = struct{}{}
	}
	ids := make([]uuid.UUID, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return ids
}

// CloseAll closes every cached mailclient. Used at shutdown to release
// sockets and watchers without waiting for the IMAP servers to respond.
func (p *MailclientPool) CloseAll() {
	p.mu.Lock()
	clients := make([]*mailclient.MailClient, 0, len(p.clients))
	for id, mc := range p.clients {
		clients = append(clients, mc)
		delete(p.clients, id)
	}
	clear(p.failures)
	for _, entry := range p.dialing {
		entry.invalidated = true
	}
	p.mu.Unlock()
	for _, mc := range clients {
		_ = mc.Close()
	}
}

// ContextMailclientProvider is the MailclientProvider implementation
// the mail adapters bind to. It pulls the active session from the
// request context (the SessionMiddleware stamped it) and looks up the
// matching *mailclient.MailClient in the pool. A missing entry is a
// caller-visible error rather than a silent nil so the adapters can
// surface it as a method-level internalProblem.
type ContextMailclientProvider struct {
	Pool *MailclientPool

	// Sessions decrypts the session's stored IMAP password so a cache
	// miss can be recovered without asking the user to sign in again.
	// Every other subsystem (CalDAV, CardDAV, blob, DAV proxy,
	// draftbridge) already re-dials this way. Nil disables re-dial and
	// restores the original fail-closed behaviour.
	Sessions SessionCredentialStore

	// OnRedial runs after GetOrDial builds a fresh connection so a
	// recovered session is wired up the same way Session/login wires a
	// fresh one (today: the push bridge's IDLE subscription). Without it
	// a re-dialled connection is invisible to everything that attaches
	// per-connection watchers at login.
	//
	// Note this does NOT by itself make the SPA's live refresh work.
	// Nothing in production calls mailclient.IdleBroker.Publish, so the
	// broker these watchers subscribe to never emits; see idle.go's own
	// note that live events "still require a watcher that calls Publish
	// from go-imap IDLE / NOTIFY callbacks". Nil skips the hook.
	OnRedial func(ctx context.Context, mc *mailclient.MailClient, accountID uuid.UUID)

	// DialClient dials IMAP for the session owner. Kept as a func so this
	// package does not have to import the mail adapter. Nil disables
	// re-dial.
	DialClient func(ctx context.Context, email string, passwordSource mailclient.PasswordSource) (*mailclient.MailClient, error)
}

// SessionCredentialStore reveals the session's IMAP password only for the
// duration of fn and can invalidate a session whose stored password is stale.
type SessionCredentialStore interface {
	WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(domainsession.Session, []byte) error) error
	Logout(ctx context.Context, id uuid.UUID) error
}

// NewContextMailclientProvider builds a provider bound to pool.
func NewContextMailclientProvider(pool *MailclientPool) *ContextMailclientProvider {
	return &ContextMailclientProvider{Pool: pool}
}

// ErrNoMailclient is returned when the active session has no cached
// mailclient. The handler turns this into an internal-error problem
// because every authenticated request should already have a mailclient
// attached -- a missing one means a sweeper raced the request, which
// the SPA retries.
var ErrNoMailclient = errors.New("webmail/http: no mailclient for session")

// Get implements the adapter.MailclientProvider contract.
func (p *ContextMailclientProvider) Get(ctx context.Context) (*mailclient.MailClient, error) {
	if p == nil || p.Pool == nil {
		return nil, ErrNoMailclient
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, ErrNoMailclient
	}
	if mc, found := p.Pool.Lookup(s.ID); found && mc != nil {
		return mc, nil
	}
	if p.Sessions == nil || p.DialClient == nil {
		return nil, ErrNoMailclient
	}
	owner := strings.TrimSpace(s.OwnerEmail)
	if owner == "" {
		return nil, ErrNoMailclient
	}
	passwordSource := func(sourceCtx context.Context, use func(string) error) error {
		return p.Sessions.WithRevealedPassword(sourceCtx, s.ID, func(sess domainsession.Session, pw []byte) error {
			if !strings.EqualFold(strings.TrimSpace(sess.OwnerEmail), owner) {
				return errors.New("webmail/http: session mailbox identity changed")
			}
			return use(string(pw))
		})
	}
	return p.Pool.GetOrDial(ctx, s.ID, func(ctx context.Context) (*mailclient.MailClient, error) {
		dialCtx, cancel := context.WithTimeout(ctx, mailclientRedialTimeout)
		defer cancel()
		dialed, dialErr := p.DialClient(dialCtx, owner, passwordSource)
		if dialErr == nil && dialed != nil && p.OnRedial != nil {
			// Bind the change watcher to the connection, not to the
			// short-lived dial context: the watcher must outlive this
			// request.
			p.OnRedial(context.WithoutCancel(ctx), dialed, s.EmailAccountID)
		}
		if mailclient.IsAuthenticationError(dialErr) {
			logoutCtx, logoutCancel := context.WithTimeout(context.WithoutCancel(ctx), mailclientSessionLogoutTimeout)
			defer logoutCancel()
			if logoutErr := p.Sessions.Logout(logoutCtx, s.ID); logoutErr != nil {
				return nil, errors.Join(dialErr, logoutErr)
			}
			p.Pool.Drop(s.ID)
		}
		return dialed, dialErr
	})
}

// Compile-time guard: the provider must always satisfy the
// MailclientProvider interface the adapter package consumes. Stamping
// the assertion via a *session.Service-typed nil keeps the check
// self-documenting without importing the adapter package (which would
// re-introduce the cycle we worked around by splitting adapter/ off).
var _ interface {
	Get(ctx context.Context) (*mailclient.MailClient, error)
} = (*ContextMailclientProvider)(nil)

// IPProvider returns the client IP captured by RealIP.Middleware. The
// methods package consumes this to drive the login rate limiter + audit
// rows without re-parsing X-Forwarded-For.
func IPProvider() func(ctx context.Context) net.IP {
	return func(ctx context.Context) net.IP {
		ip, _ := ClientIPFromContext(ctx)
		return ip
	}
}

// UserAgentProvider returns the User-Agent of the request bound to
// ctx. The methods package uses this when stamping new session rows.
// Empty UA is tolerated; the session row stores it as-is.
func UserAgentProvider() func(ctx context.Context) string {
	return func(ctx context.Context) string {
		ua, _ := UserAgentFromContext(ctx)
		return ua
	}
}

// CaptureUserAgent is a middleware that stamps the request's
// User-Agent header into the request context so handlers can read it
// via UserAgentFromContext. The header is captured once at the edge so
// downstream calls do not need access to *http.Request.
func CaptureUserAgent() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ua := r.Header.Get("User-Agent"); ua != "" {
				ctx := context.WithValue(r.Context(), ctxUserAgent, ua)
				r = r.WithContext(ctx)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// UserAgentFromContext returns the User-Agent stamped by
// CaptureUserAgent, plus an ok flag for the absent case.
func UserAgentFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(ctxUserAgent).(string)
	return v, ok
}

// ctxUserAgent is the package-private context key for the captured
// User-Agent string. Keeping it private alongside the other ctxKey
// values in middleware.go would mean editing that file; T18 keeps the
// blast radius small and adds the key here.
const ctxUserAgent ctxKey = "webmail.userAgent"
