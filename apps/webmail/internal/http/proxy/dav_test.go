package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// passwordSecret is the canary plaintext we feed every test through the
// fake PasswordRevealer. G4 (the spec acceptance test) requires that
// this value never appears in proxy response bodies or in any captured
// observability output.
const passwordSecret = "canary-PASSWORD-do-not-leak"

// fakeRevealer satisfies PasswordRevealer for tests. It mints a Session
// with a stable OwnerEmail + ID, hands a fresh []byte containing
// passwordSecret to fn, and records whether the slice has been zeroed
// after the proxy returns.
type fakeRevealer struct {
	sessionID    uuid.UUID
	ownerEmail   string
	revealErr    error
	lastBytes    []byte
	lastCallSeen bool
}

func (f *fakeRevealer) WithRevealedPassword(_ context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
	f.lastCallSeen = true
	if f.revealErr != nil {
		return f.revealErr
	}
	if id != f.sessionID {
		return fmt.Errorf("fakeRevealer: unexpected session id %s", id)
	}
	pw := []byte(passwordSecret)
	f.lastBytes = pw
	err := fn(session.Session{ID: f.sessionID, OwnerEmail: f.ownerEmail}, pw)
	// Production WithRevealedPassword zeroes the slice after fn returns;
	// the fake mirrors that contract so the test can assert the proxy
	// did not stash the slice somewhere outside fn.
	for i := range pw {
		pw[i] = 0
	}
	return err
}

// newCapturedLogger returns a slog.Logger that writes JSON lines to buf,
// plus the underlying buffer so tests can assert no canary leaks land
// in any log line.
func newCapturedLogger() (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// withSession returns a context carrying sess via the same key
// http.SessionMiddleware uses. The proxy reads it through SessionGetter.
func withSession(ctx context.Context, sess session.Session) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, sess)
}

// staticSessionGetter is the SessionGetter injected by tests so the
// proxy's session lookup does not depend on the parent http package.
func staticSessionGetter(ctx context.Context) (session.Session, bool) {
	s, ok := ctx.Value(sessionCtxKey{}).(session.Session)
	return s, ok
}

// upstreamServer records every inbound request through an in-memory
// transport and lets the test control the response. It uses plain http
// because the davclient package already exercises TLS dial behavior.
type upstreamServer struct {
	t      *testing.T
	server *upstreamEndpoint
	mu     sync.Mutex
	reqs   []recordedRequest
	resp   recordedResponse
}

type upstreamEndpoint struct {
	URL    string
	client *http.Client
}

func (u *upstreamEndpoint) Client() *http.Client {
	return u.client
}

func (u *upstreamEndpoint) Close() {}

type recordedRequest struct {
	method   string
	path     string
	rawPath  string
	rawQuery string
	header   http.Header
	body     []byte
}

type recordedResponse struct {
	status int
	header http.Header
	body   []byte
}

func newUpstream(t *testing.T, resp recordedResponse) *upstreamServer {
	t.Helper()
	u := &upstreamServer{t: t, resp: resp}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		u.mu.Lock()
		u.reqs = append(u.reqs, recordedRequest{
			method:   r.Method,
			path:     r.URL.Path,
			rawPath:  r.URL.RawPath,
			rawQuery: r.URL.RawQuery,
			header:   r.Header.Clone(),
			body:     body,
		})
		u.mu.Unlock()
		for k, vs := range u.resp.header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		status := u.resp.status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(u.resp.body)
	})
	u.server = &upstreamEndpoint{
		URL:    fmt.Sprintf("http://agent-proxy-%d.test", upstreamID.Add(1)),
		client: proxyTestClient(handler),
	}
	upstreamClients.Store(u.server.URL, u.server.client)
	t.Cleanup(func() {
		upstreamClients.Delete(u.server.URL)
		u.server.Close()
	})
	return u
}

func (u *upstreamServer) requests() []recordedRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]recordedRequest, len(u.reqs))
	copy(out, u.reqs)
	return out
}

// newHandler is the per-test factory. revealer + upstream are injected
// so each test gets a clean state. kind is KindCalendar or KindContacts.
func newHandler(t *testing.T, kind Kind, revealer PasswordRevealer, upstreamURL string, logger *slog.Logger) http.Handler {
	t.Helper()
	client, err := davclient.NewClient(davclient.Config{
		AgentBaseURL: upstreamURL,
		HTTPClient:   upstreamClient(upstreamURL),
	})
	require.NoError(t, err)
	h, err := NewDAVHandler(Config{
		Kind:          kind,
		MountPath:     "/dav-proxy/" + string(kind),
		Client:        client,
		Sessions:      revealer,
		SessionGetter: staticSessionGetter,
		Logger:        logger,
	})
	require.NoError(t, err)
	return h
}

var upstreamID atomic.Int64
var upstreamClients sync.Map

func upstreamClient(url string) *http.Client {
	client, _ := upstreamClients.Load(url)
	if client == nil {
		return nil
	}
	return client.(*http.Client)
}

type proxyRoundTripFunc func(*http.Request) (*http.Response, error)

func (f proxyRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func proxyTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: proxyRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body == nil {
				r.Body = http.NoBody
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}
}

func newFailingDAVClient(t *testing.T, upstreamURL string) *davclient.Client {
	t.Helper()
	client, err := davclient.NewClient(davclient.Config{
		AgentBaseURL: upstreamURL,
		HTTPClient: &http.Client{Transport: proxyRoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("operation not permitted")
		})},
	})
	require.NoError(t, err)
	return client
}

func TestNewDAVHandlerRequiresEachDependency(t *testing.T) {
	client, err := davclient.NewClient(davclient.Config{AgentBaseURL: "http://agent.test:8843"})
	require.NoError(t, err)
	rev := &fakeRevealer{}
	baseCfg := Config{
		Kind:          KindCalendar,
		MountPath:     "/dav-proxy/calendar",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
	}
	t.Run("missing kind", func(t *testing.T) {
		c := baseCfg
		c.Kind = ""
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
	t.Run("unsupported kind", func(t *testing.T) {
		c := baseCfg
		c.Kind = "drafts"
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
	t.Run("missing mount", func(t *testing.T) {
		c := baseCfg
		c.MountPath = ""
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
	t.Run("missing client", func(t *testing.T) {
		c := baseCfg
		c.Client = nil
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
	t.Run("missing sessions", func(t *testing.T) {
		c := baseCfg
		c.Sessions = nil
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
	t.Run("missing session getter", func(t *testing.T) {
		c := baseCfg
		c.SessionGetter = nil
		_, err := NewDAVHandler(c)
		require.Error(t, err)
	})
}

func TestProxyRequiresSessionInContext(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	rev := &fakeRevealer{sessionID: uuid.New(), ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.False(t, rev.lastCallSeen, "revealer must not be called without a session")
	assert.Empty(t, up.requests(), "upstream must not be reached without a session")
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestProxyForwardsAuthenticatedCalendarRequest(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{
		status: http.StatusMultiStatus,
		header: http.Header{"Content-Type": []string{"application/xml; charset=utf-8"}},
		body:   []byte("<multistatus/>"),
	})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	body := bytes.NewReader([]byte(`<propfind xmlns="DAV:"><allprop/></propfind>`))
	req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/event.ics", body)
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml")
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusMultiStatus, rec.Code)
	assert.Equal(t, "application/xml; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "<multistatus/>", rec.Body.String())

	reqs := up.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, "PROPFIND", reqs[0].method)
	assert.Equal(t, "/dav/calendar/alice@example.org/default/event.ics", reqs[0].path)
	assert.Equal(t, "1", reqs[0].header.Get("Depth"))
	assert.True(t, strings.HasPrefix(reqs[0].header.Get("Authorization"), "Basic "))
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestProxyMailboxIsURLEscapedOnTheWire(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice+tag@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindContacts, rev, up.server.URL, logger)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/contacts/default/", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice+tag@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	// Decoded path should still resolve to the literal mailbox; the raw
	// path should keep '+' percent-encoded so a downstream router that
	// re-parses the path does not collapse it into a space.
	assert.Equal(t, "/dav/contacts/alice+tag@example.org/default/", reqs[0].path)
	assert.Contains(t, reqs[0].rawPath, "alice%2Btag%40example.org")
}

func TestProxyPreservesEscapedDAVTailOnTheWire(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/folder%2Fchild%20name.ics?sync-token=a%2Fb", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	assert.Contains(t, reqs[0].rawPath, "folder%2Fchild%20name.ics")
	assert.Equal(t, "sync-token=a%2Fb", reqs[0].rawQuery)
}

func TestProxyRejectsPathOutsideMount(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("GET", "/elsewhere/foo", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, up.requests())
}

func TestProxyStripsClientSuppliedAuthAndHopByHop(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("REPORT", "/dav-proxy/calendar/default/", nil)
	req.Header.Set("Authorization", "Bearer attacker-token")
	req.Header.Set("Cookie", "session=stolen")
	req.Header.Set("Forwarded", "for=203.0.113.9;host=attacker.example")
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	req.Header.Set("X-Forwarded-Port", "443")
	req.Header.Set("X-Forwarded-User", "alice")
	req.Header.Set("Connection", "Upgrade, X-Foo")
	req.Header.Set("X-Foo", "should-be-stripped")
	req.Header.Set("Proxy-Authorization", "Basic attacker")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("TE", "trailers")
	req.Header.Set("Transfer-Encoding", "chunked")
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	hdr := reqs[0].header
	// Authorization is owned by davclient.
	auth := hdr.Get("Authorization")
	require.True(t, strings.HasPrefix(auth, "Basic "), "Authorization must be set by proxy, not client")
	assert.NotContains(t, auth, "attacker-token")
	// Cookie + X-Forwarded-Host + hop-by-hop must not survive.
	assert.Empty(t, hdr.Get("Cookie"))
	assert.Empty(t, hdr.Get("Forwarded"))
	assert.Empty(t, hdr.Get("X-Forwarded-Host"))
	assert.Empty(t, hdr.Get("X-Forwarded-Port"))
	assert.Empty(t, hdr.Get("X-Forwarded-User"))
	assert.Empty(t, hdr.Get("X-Foo"))
	assert.Empty(t, hdr.Get("Proxy-Authorization"))
	assert.Empty(t, hdr.Get("Upgrade"))
	assert.Empty(t, hdr.Get("TE"))
	assert.Empty(t, hdr.Get("Transfer-Encoding"))
	assert.Empty(t, hdr.Get("Connection"))
}

func TestProxyStripsUpstreamSensitiveResponseHeaders(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{
		status: http.StatusOK,
		header: http.Header{
			"Set-Cookie":         []string{"agentsession=leak"},
			"WWW-Authenticate":   []string{"Basic realm=\"agent\""},
			"Proxy-Authenticate": []string{"Basic realm=\"agent\""},
			"Connection":         []string{"Upgrade, X-Bar"},
			"X-Bar":              []string{"should-be-stripped"},
			"Upgrade":            []string{"websocket"},
			"Trailer":            []string{"X-Trailer"},
			"Transfer-Encoding":  []string{"chunked"},
			"Content-Type":       []string{"application/xml"},
		},
		body: []byte("ok"),
	})
	h := newHandler(t, KindContacts, rev, up.server.URL, logger)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/contacts/default/", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	out := rec.Header()
	assert.Empty(t, out.Get("Set-Cookie"))
	assert.Empty(t, out.Get("WWW-Authenticate"))
	assert.Empty(t, out.Get("Proxy-Authenticate"))
	assert.Empty(t, out.Get("Connection"))
	assert.Empty(t, out.Get("X-Bar"))
	assert.Empty(t, out.Get("Upgrade"))
	assert.Empty(t, out.Get("Trailer"))
	assert.Empty(t, out.Get("Transfer-Encoding"))
	assert.Equal(t, "application/xml", out.Get("Content-Type"))
}

// G4 — secret-leak acceptance. Forces an upstream failure to maximize
// the chance the password lands in an error message; asserts it does
// not surface anywhere observable.
func TestProxyFailureDoesNotLeakPassword(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{
		status: http.StatusInternalServerError,
		body:   []byte("agent boom " + passwordSecret),
	})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("REPORT", "/dav-proxy/calendar/default/", bytes.NewReader([]byte("<r/>")))
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/problem+json")
	assert.Contains(t, rec.Body.String(), problemUpstream)
	assert.NotContains(t, rec.Body.String(), "agent boom")
	assert.NotContains(t, rec.Body.String(), passwordSecret, "password must not appear in response body")
	assert.NotContains(t, rec.Header().Get("WWW-Authenticate"), passwordSecret)
	assert.NotContains(t, logBuf.String(), passwordSecret, "password must not appear in any captured log line")
	// fakeRevealer zeroed the slice; verify the proxy did not retain the
	// plaintext anywhere reachable from the test by checking the slice
	// it handed in is all-zero.
	for i, b := range rev.lastBytes {
		require.Equalf(t, byte(0), b, "byte %d not zeroed: %v", i, rev.lastBytes)
	}
}

func TestProxyMapsUpstreamAuthFailuresToProblem(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "forbidden", status: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, logBuf := newCapturedLogger()
			sid := uuid.New()
			rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
			up := newUpstream(t, recordedResponse{
				status: tt.status,
				header: http.Header{
					"WWW-Authenticate": []string{"Basic realm=\"agent\""},
				},
				body: []byte("agent auth detail"),
			})
			h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

			req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/", nil)
			req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusBadGateway, rec.Code)
			assert.Contains(t, rec.Header().Get("Content-Type"), "application/problem+json")
			assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
			assert.Contains(t, rec.Body.String(), problemUpstream)
			assert.NotContains(t, rec.Body.String(), "agent auth detail")
			assert.NotContains(t, logBuf.String(), passwordSecret)
		})
	}
}

func TestProxyTranslatesNetworkFailureToProblem(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	closedURL := "http://agent-proxy-closed.test"
	client := newFailingDAVClient(t, closedURL)
	h, herr := NewDAVHandler(Config{
		Kind:          KindCalendar,
		MountPath:     "/dav-proxy/calendar",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
		Logger:        logger,
	})
	require.NoError(t, herr)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/problem+json")
	assert.NotContains(t, rec.Body.String(), passwordSecret)
	assert.NotContains(t, rec.Body.String(), closedURL, "upstream URL must not leak to the SPA")
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestProxyRevealerErrorReturns502(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org", revealErr: errors.New("kms timeout")}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newHandler(t, KindCalendar, rev, up.server.URL, logger)

	req := httptest.NewRequest("PROPFIND", "/dav-proxy/calendar/default/", nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Empty(t, up.requests(), "upstream must not be reached when reveal fails")
	// Error message must not leak the underlying KMS detail to the SPA.
	assert.NotContains(t, rec.Body.String(), "kms timeout")
	assert.NotContains(t, logBuf.String(), passwordSecret)
}
