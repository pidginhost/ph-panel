package http

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// testEncKey is the same deterministic 32-byte hex key the session
// package uses in its own unit tests. We pass it to NewService so the
// constructor accepts a real key; nothing in these middleware tests
// actually exercises encrypt/decrypt.
const testEncKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"

func testEncKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(testEncKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

// memSessionStore is an in-memory session.Store stub used by the
// SessionMiddleware tests. It mirrors the shape of the stub in
// domain/session/service_test.go but lives in this package because
// stubRepo is unexported.
type memSessionStore struct {
	rows map[uuid.UUID]session.Session
	err  error
}

func newMemStore() *memSessionStore {
	return &memSessionStore{rows: map[uuid.UUID]session.Session{}}
}

func (m *memSessionStore) Create(_ context.Context, in session.CreateInput) (session.Session, error) {
	if m.err != nil {
		return session.Session{}, m.err
	}
	s := session.Session{
		ID:              uuid.New(),
		EmailAccountID:  in.EmailAccountID,
		OwnerEmail:      in.OwnerEmail,
		CSRFToken:       in.CSRFToken,
		IMAPPasswordEnc: in.IMAPPasswordEnc,
		IP:              in.IP,
		UserAgent:       in.UserAgent,
		CreatedAt:       time.Now().UTC(),
		LastSeenAt:      time.Now().UTC(),
		ExpiresAt:       in.ExpiresAt,
	}
	m.rows[s.ID] = s
	return s, nil
}

func (m *memSessionStore) Get(_ context.Context, id uuid.UUID) (session.Session, error) {
	if m.err != nil {
		return session.Session{}, m.err
	}
	s, ok := m.rows[id]
	if !ok {
		return session.Session{}, session.ErrNotFound
	}
	return s, nil
}

func (m *memSessionStore) Touch(_ context.Context, _ uuid.UUID) error     { return nil }
func (m *memSessionStore) Delete(_ context.Context, _ uuid.UUID) error    { return nil }
func (m *memSessionStore) DeleteExpired(_ context.Context) (int64, error) { return 0, nil }

// putSession seeds a session row directly so individual tests can
// arrange a session without going through Service.Login (which would
// pull in cryptobox and RNG).
func (m *memSessionStore) putSession(s session.Session) {
	if m.rows == nil {
		m.rows = map[uuid.UUID]session.Session{}
	}
	m.rows[s.ID] = s
}

func mustRealIP(t *testing.T, cidrs []string) *RealIP {
	t.Helper()
	r, err := NewRealIP(cidrs)
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	return r
}

func newSvc(store session.Store) *session.Service {
	return session.NewService(store, testEncKeyring(), time.Hour)
}

// --- CSRF -------------------------------------------------------------

func TestCSRFSafeMethodsBypass(t *testing.T) {
	mw := CSRFMiddleware()
	called := false
	h := mw(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		called = true
		w.WriteHeader(nethttp.StatusNoContent)
	}))
	for _, m := range []string{nethttp.MethodGet, nethttp.MethodHead, nethttp.MethodOptions} {
		called = false
		w := httptest.NewRecorder()
		r := httptest.NewRequest(m, "/api/rpc", nil)
		h.ServeHTTP(w, r)
		if !called || w.Code != nethttp.StatusNoContent {
			t.Fatalf("safe method %s: called=%v code=%d", m, called, w.Code)
		}
	}
}

func TestCSRFMissingCookieRejected(t *testing.T) {
	mw := CSRFMiddleware()
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.Header.Set(HeaderCSRF, "tok")
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusForbidden {
		t.Fatalf("missing cookie: expected 403, got %d called=%v", w.Code, called)
	}
}

func TestCSRFMissingHeaderRejected(t *testing.T) {
	mw := CSRFMiddleware()
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieCSRF, Value: "tok"})
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusForbidden {
		t.Fatalf("missing header: expected 403, got %d called=%v", w.Code, called)
	}
}

// TestCSRFEmptyCookieAndHeaderRejected protects against the
// ConstantTimeCompare("", "") == 1 pitfall: without the explicit
// non-empty pre-checks an attacker could bypass CSRF by sending both an
// empty cookie and an empty header.
func TestCSRFEmptyCookieAndHeaderRejected(t *testing.T) {
	mw := CSRFMiddleware()
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieCSRF, Value: ""})
	r.Header.Set(HeaderCSRF, "")
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusForbidden {
		t.Fatalf("empty cookie+header: expected 403, got %d called=%v", w.Code, called)
	}
}

func TestCSRFMismatchRejected(t *testing.T) {
	mw := CSRFMiddleware()
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieCSRF, Value: "cookie-value"})
	r.Header.Set(HeaderCSRF, "header-value")
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusForbidden {
		t.Fatalf("mismatch: expected 403, got %d called=%v", w.Code, called)
	}
}

func TestCSRFOKWhenHeaderMatches(t *testing.T) {
	mw := CSRFMiddleware()
	h := mw(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(nethttp.StatusNoContent) }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieCSRF, Value: "tok"})
	r.Header.Set(HeaderCSRF, "tok")
	h.ServeHTTP(w, r)
	if w.Code != nethttp.StatusNoContent {
		t.Fatalf("status=%d", w.Code)
	}
}

// --- Session ----------------------------------------------------------

func seedSession(store *memSessionStore, ip net.IP) session.Session {
	s := session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "alice@example.com",
		CSRFToken:      "tok",
		IP:             ip,
		CreatedAt:      time.Now().UTC(),
		LastSeenAt:     time.Now().UTC(),
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}
	store.putSession(s)
	return s
}

func TestSessionMiddlewareMissingCookieRejected(t *testing.T) {
	store := newMemStore()
	mw := SessionMiddleware(newSvc(store))
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusUnauthorized {
		t.Fatalf("missing cookie: expected 401 got %d called=%v", w.Code, called)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected problem+json content-type, got %q", ct)
	}
}

func TestSessionMiddlewareMalformedCookieRejected(t *testing.T) {
	store := newMemStore()
	mw := SessionMiddleware(newSvc(store))
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) {}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: "not-a-uuid"})
	h.ServeHTTP(w, r)
	if w.Code != nethttp.StatusUnauthorized {
		t.Fatalf("malformed cookie: expected 401 got %d", w.Code)
	}
}

func TestSessionMiddlewareUnknownSessionRejected(t *testing.T) {
	store := newMemStore()
	mw := SessionMiddleware(newSvc(store))
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) {}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: uuid.New().String()})
	h.ServeHTTP(w, r)
	if w.Code != nethttp.StatusUnauthorized {
		t.Fatalf("unknown session: expected 401 got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["type"] != "urn:phpanel:webmail:problem:unauthenticated" {
		t.Fatalf("problem type: got %v", body["type"])
	}
}

func TestSessionMiddlewareStoreErrorReturnsProblem(t *testing.T) {
	store := newMemStore()
	store.err = errors.New("database unavailable")
	mw := SessionMiddleware(newSvc(store))
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: uuid.New().String()})
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusInternalServerError {
		t.Fatalf("store error: expected 500 got %d called=%v", w.Code, called)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected problem+json content-type, got %q", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["type"] != "urn:phpanel:webmail:problem:session-store" {
		t.Fatalf("problem type: got %v", body["type"])
	}
	if body["status"] != float64(nethttp.StatusInternalServerError) {
		t.Fatalf("problem status: got %v", body["status"])
	}
}

func TestSessionMiddlewareExpiredSessionRejected(t *testing.T) {
	store := newMemStore()
	expired := session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "x@example.com",
		CSRFToken:      "tok",
		IP:             net.ParseIP("203.0.113.1"),
		CreatedAt:      time.Now().UTC().Add(-2 * time.Hour),
		LastSeenAt:     time.Now().UTC().Add(-2 * time.Hour),
		ExpiresAt:      time.Now().UTC().Add(-time.Minute),
	}
	store.putSession(expired)
	mw := SessionMiddleware(newSvc(store))
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) {}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: expired.ID.String()})
	h.ServeHTTP(w, r)
	if w.Code != nethttp.StatusUnauthorized {
		t.Fatalf("expired session: expected 401 got %d", w.Code)
	}
}

func TestSessionMiddlewareInjectsSessionIntoContext(t *testing.T) {
	store := newMemStore()
	sess := seedSession(store, net.ParseIP("203.0.113.10"))
	mw := SessionMiddleware(newSvc(store))
	var gotID uuid.UUID
	h := mw(nethttp.HandlerFunc(func(_ nethttp.ResponseWriter, r *nethttp.Request) {
		s, ok := SessionFromContext(r.Context())
		if !ok {
			t.Fatalf("expected session in context")
		}
		gotID = s.ID
	}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: sess.ID.String()})
	h.ServeHTTP(w, r)
	if gotID != sess.ID {
		t.Fatalf("session id mismatch: got %s want %s", gotID, sess.ID)
	}
}

func TestSessionMiddlewarePreservesClientIPContext(t *testing.T) {
	store := newMemStore()
	sess := seedSession(store, net.ParseIP("198.51.100.7"))
	rip := mustRealIP(t, []string{"127.0.0.0/8"})
	called := false
	h := rip.Middleware()(SessionMiddleware(newSvc(store))(nethttp.HandlerFunc(func(_ nethttp.ResponseWriter, r *nethttp.Request) {
		called = true
		ip, ok := ClientIPFromContext(r.Context())
		if !ok || ip.String() != "198.51.100.7" {
			t.Fatalf("expected client ip 198.51.100.7 in context, got %v ok=%v", ip, ok)
		}
	})))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.RemoteAddr = "127.0.0.1:1000"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	r.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: sess.ID.String()})
	h.ServeHTTP(w, r)
	if !called {
		t.Fatalf("handler not called, code=%d", w.Code)
	}
}

func TestSessionMiddlewarePanicsOnNilService(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic on nil service")
		}
	}()
	_ = SessionMiddleware(nil)
}

// --- OriginCheck ------------------------------------------------------

func TestOriginCheckAllowsSafeMethods(t *testing.T) {
	mw := OriginCheck([]string{"https://panel.example.com"})
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/api/rpc", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	h.ServeHTTP(w, r)
	if !called {
		t.Fatalf("safe method should bypass origin check")
	}
}

func TestOriginCheckAllowsMissingOrigin(t *testing.T) {
	mw := OriginCheck([]string{"https://panel.example.com"})
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	h.ServeHTTP(w, r)
	if !called {
		t.Fatalf("missing Origin should be allowed, code=%d", w.Code)
	}
}

func TestOriginCheckAllowsMatchedOriginCaseAndSlash(t *testing.T) {
	mw := OriginCheck([]string{"https://Panel.Example.Com/"})
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.Header.Set("Origin", "https://panel.example.com")
	h.ServeHTTP(w, r)
	if !called {
		t.Fatalf("matched origin (case-insensitive, trailing-slash-tolerant) should be allowed, code=%d", w.Code)
	}
}

func TestOriginCheckRejectsForeignOrigin(t *testing.T) {
	mw := OriginCheck([]string{"https://panel.example.com"})
	called := false
	h := mw(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) { called = true }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	r.Header.Set("Origin", "https://evil.example.com")
	h.ServeHTTP(w, r)
	if called || w.Code != nethttp.StatusForbidden {
		t.Fatalf("foreign origin: expected 403, got %d called=%v", w.Code, called)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected problem+json content-type, got %q", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["type"] == "" || body["title"] == "" {
		t.Fatalf("problem body missing fields: %v", body)
	}
}

// --- SecurityHeaders --------------------------------------------------

func TestSecurityHeadersWithPanelOrigin(t *testing.T) {
	mw := SecurityHeaders("https://panel.example.com")
	h := mw(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(nethttp.StatusOK) }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/", nil)
	h.ServeHTTP(w, r)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self' https://panel.example.com") {
		t.Fatalf("frame-ancestors missing panel origin: %q", csp)
	}
	for _, h := range []string{
		"Content-Security-Policy",
		"Strict-Transport-Security",
		"X-Content-Type-Options",
		"X-Frame-Options",
		"Referrer-Policy",
		"Permissions-Policy",
		"Cross-Origin-Opener-Policy",
		"Cross-Origin-Resource-Policy",
	} {
		if w.Header().Get(h) == "" {
			t.Fatalf("missing header %s", h)
		}
	}
	if got := w.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options: %q", got)
	}
	// font-src must allow data: so the FullCalendar base64 icon font
	// loads; a regression to 'self'-only renders the calendar nav as
	// tofu boxes (caught in the field on the test VM).
	if !strings.Contains(csp, "font-src 'self' data:") {
		t.Fatalf("font-src must allow data: for the calendar icon font: %q", csp)
	}
}

func TestSecurityHeadersEmptyPanelOriginUsesSelfOnly(t *testing.T) {
	mw := SecurityHeaders("")
	h := mw(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(nethttp.StatusOK) }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/", nil)
	h.ServeHTTP(w, r)
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self';") && !strings.HasSuffix(csp, "frame-ancestors 'self'") {
		t.Fatalf("frame-ancestors should be self-only when PanelOrigin empty: %q", csp)
	}
	if strings.Contains(csp, "frame-ancestors 'self' ") {
		t.Fatalf("frame-ancestors must not include a trailing second source when PanelOrigin empty: %q", csp)
	}
}

func TestSecurityHeadersRejectsMalformedPanelOrigin(t *testing.T) {
	mw := SecurityHeaders("https://panel.example.com; frame-ancestors *")
	h := mw(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(nethttp.StatusOK) }))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(nethttp.MethodGet, "/", nil)
	h.ServeHTTP(w, r)
	csp := w.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "panel.example.com") || strings.Contains(csp, "*") {
		t.Fatalf("malformed panel origin must not be interpolated into CSP: %q", csp)
	}
	if !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("frame-ancestors should fall back to self-only: %q", csp)
	}
}
