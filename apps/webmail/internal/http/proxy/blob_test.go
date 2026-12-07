package proxy

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// validSHA is a deterministic, syntactically-valid 64-char hex
// digest. The exact bytes are irrelevant; the proxy only checks the
// shape, not the cryptographic content.
const validSHA = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

func newBlobHandler(t *testing.T, revealer PasswordRevealer, upstreamURL string, logger *slog.Logger) http.Handler {
	t.Helper()
	client, err := davclient.NewClient(davclient.Config{
		AgentBaseURL: upstreamURL,
		HTTPClient:   upstreamClient(upstreamURL),
	})
	require.NoError(t, err)
	h, err := NewBlobHandler(BlobConfig{
		MountPath:      "/dav-proxy/blob",
		Client:         client,
		Sessions:       revealer,
		SessionGetter:  staticSessionGetter,
		Logger:         logger,
		MaxUploadBytes: 1 << 20,
	})
	require.NoError(t, err)
	return h
}

func TestNewBlobHandlerRequiresEachDependency(t *testing.T) {
	client, err := davclient.NewClient(davclient.Config{AgentBaseURL: "http://agent.test:8843"})
	require.NoError(t, err)
	rev := &fakeRevealer{}
	base := BlobConfig{
		MountPath:     "/dav-proxy/blob",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
	}
	t.Run("missing mount", func(t *testing.T) {
		c := base
		c.MountPath = ""
		_, err := NewBlobHandler(c)
		require.Error(t, err)
	})
	t.Run("missing client", func(t *testing.T) {
		c := base
		c.Client = nil
		_, err := NewBlobHandler(c)
		require.Error(t, err)
	})
	t.Run("missing sessions", func(t *testing.T) {
		c := base
		c.Sessions = nil
		_, err := NewBlobHandler(c)
		require.Error(t, err)
	})
	t.Run("missing session getter", func(t *testing.T) {
		c := base
		c.SessionGetter = nil
		_, err := NewBlobHandler(c)
		require.Error(t, err)
	})
}

func TestBlobProxyRejectsUnsupportedMethod(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/dav-proxy/blob/"+validSHA, nil)
			req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
			assert.Contains(t, rec.Header().Get("Allow"), "PUT")
			assert.Empty(t, up.requests(), "upstream must not be called for unsupported methods")
		})
	}
}

func TestBlobProxyRejectsMalformedHash(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	cases := []struct {
		name string
		path string
	}{
		{"too short", "/dav-proxy/blob/deadbeef"},
		{"uppercase", "/dav-proxy/blob/" + strings.ToUpper(validSHA)},
		{"non-hex char", "/dav-proxy/blob/" + strings.Repeat("z", 64)},
		{"extra segment", "/dav-proxy/blob/" + validSHA + "/extra"},
		{"empty", "/dav-proxy/blob/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("HEAD", tc.path, nil)
			req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.False(t, rev.lastCallSeen, "revealer must not be called on a malformed hash")
			assert.Empty(t, up.requests(), "upstream must not be called on a malformed hash")
		})
	}
}

func TestBlobProxyRequiresSession(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	rev := &fakeRevealer{sessionID: uuid.New(), ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("HEAD", "/dav-proxy/blob/"+validSHA, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.False(t, rev.lastCallSeen)
	assert.Empty(t, up.requests())
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestBlobProxyHEADForwardsAndInjectsBasic(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("HEAD", "/dav-proxy/blob/"+validSHA, nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, "HEAD", reqs[0].method)
	assert.Equal(t, "/api/drafts/blob/"+validSHA, reqs[0].path)
	assert.True(t, strings.HasPrefix(reqs[0].header.Get("Authorization"), "Basic "))
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestBlobProxyHEADMissingMaps404(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusNotFound})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("HEAD", "/dav-proxy/blob/"+validSHA, nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// 404 is the canonical "not present" answer the SPA pre-flight
	// loop branches on, NOT mapped to 502.
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestBlobProxyPUTForwardsBodyAndDefaultsContentType(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusCreated})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	payload := []byte("attachment bytes for upload")
	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader(payload))
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusCreated, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, "PUT", reqs[0].method)
	assert.Equal(t, "/api/drafts/blob/"+validSHA, reqs[0].path)
	assert.Equal(t, payload, reqs[0].body)
	assert.Equal(t, "application/octet-stream", reqs[0].header.Get("Content-Type"))
}

func TestBlobProxyPUTHonoursCallerContentType(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusCreated})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader([]byte("ok")))
	req.Header.Set("Content-Type", "image/png")
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, "image/png", reqs[0].header.Get("Content-Type"))
}

func TestBlobProxyPUTOverflowMapsToTooLarge(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusCreated})
	client, err := davclient.NewClient(davclient.Config{AgentBaseURL: up.server.URL, HTTPClient: up.server.Client()})
	require.NoError(t, err)
	h, err := NewBlobHandler(BlobConfig{
		MountPath:      "/dav-proxy/blob",
		Client:         client,
		Sessions:       rev,
		SessionGetter:  staticSessionGetter,
		Logger:         logger,
		MaxUploadBytes: 8,
	})
	require.NoError(t, err)

	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader(bytes.Repeat([]byte("A"), 64)))
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// MaxBytesReader writes its own 413 response when the cap is
	// exceeded; either path is acceptable as long as the upstream
	// stays untouched.
	assert.True(t, rec.Code == http.StatusRequestEntityTooLarge || rec.Code == http.StatusBadRequest, "got %d", rec.Code)
	assert.Empty(t, up.requests(), "upstream must not see an oversized body")
}

func TestBlobProxyStripsClientAuthAndConditionals(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader([]byte("ok")))
	req.Header.Set("Authorization", "Bearer attacker-token")
	req.Header.Set("Cookie", "session=stolen")
	req.Header.Set("If-None-Match", "*")
	req.Header.Set("If-Match", "\"deadbeef\"")
	req.Header.Set("If-Modified-Since", "Thu, 01 Jan 1970 00:00:00 GMT")
	req.Header.Set("Forwarded", "for=203.0.113.9")
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	reqs := up.requests()
	require.Len(t, reqs, 1)
	hdr := reqs[0].header
	auth := hdr.Get("Authorization")
	require.True(t, strings.HasPrefix(auth, "Basic "), "Authorization must be set by proxy, not client")
	assert.NotContains(t, auth, "attacker-token")
	assert.Empty(t, hdr.Get("Cookie"))
	assert.Empty(t, hdr.Get("If-None-Match"), "conditional headers must be stripped")
	assert.Empty(t, hdr.Get("If-Match"))
	assert.Empty(t, hdr.Get("If-Modified-Since"))
	assert.Empty(t, hdr.Get("Forwarded"))
	assert.Empty(t, hdr.Get("X-Forwarded-Host"))
}

func TestBlobProxyStripsUpstreamSensitiveResponseHeaders(t *testing.T) {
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
			"Content-Type":       []string{"application/octet-stream"},
		},
		body: []byte("blob bytes"),
	})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("GET", "/dav-proxy/blob/"+validSHA, nil)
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
	assert.Equal(t, "application/octet-stream", out.Get("Content-Type"))
	assert.Equal(t, "blob bytes", rec.Body.String())
}

func TestBlobProxyFailureDoesNotLeakPassword(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{
		status: http.StatusInternalServerError,
		body:   []byte("agent boom " + passwordSecret),
	})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader([]byte("ok")))
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/problem+json")
	assert.Contains(t, rec.Body.String(), problemUpstream)
	assert.NotContains(t, rec.Body.String(), "agent boom")
	assert.NotContains(t, rec.Body.String(), passwordSecret)
	assert.NotContains(t, logBuf.String(), passwordSecret)
	for i, b := range rev.lastBytes {
		require.Equalf(t, byte(0), b, "byte %d not zeroed: %v", i, rev.lastBytes)
	}
}

func TestBlobProxyMapsUpstreamAuthFailuresToProblem(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		logger, logBuf := newCapturedLogger()
		sid := uuid.New()
		rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
		up := newUpstream(t, recordedResponse{
			status: status,
			header: http.Header{
				"WWW-Authenticate": []string{"Basic realm=\"agent\""},
			},
			body: []byte("agent auth detail"),
		})
		h := newBlobHandler(t, rev, up.server.URL, logger)

		req := httptest.NewRequest("HEAD", "/dav-proxy/blob/"+validSHA, nil)
		req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		assert.Equalf(t, http.StatusBadGateway, rec.Code, "status=%d", status)
		assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
		assert.Contains(t, rec.Body.String(), problemUpstream)
		assert.NotContains(t, rec.Body.String(), "agent auth detail")
		assert.NotContains(t, logBuf.String(), passwordSecret)
	}
}

func TestBlobProxyTranslatesNetworkFailureToProblem(t *testing.T) {
	logger, logBuf := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	closedURL := "http://agent-proxy-closed.test"
	client := newFailingDAVClient(t, closedURL)
	h, err := NewBlobHandler(BlobConfig{
		MountPath:     "/dav-proxy/blob",
		Client:        client,
		Sessions:      rev,
		SessionGetter: staticSessionGetter,
		Logger:        logger,
	})
	require.NoError(t, err)

	req := httptest.NewRequest("PUT", "/dav-proxy/blob/"+validSHA, bytes.NewReader([]byte("x")))
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/problem+json")
	assert.NotContains(t, rec.Body.String(), closedURL, "upstream URL must not leak to the SPA")
	assert.NotContains(t, logBuf.String(), passwordSecret)
}

func TestBlobProxyRevealerErrorReturns502(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org", revealErr: errors.New("kms timeout")}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("HEAD", "/dav-proxy/blob/"+validSHA, nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Empty(t, up.requests())
	assert.NotContains(t, rec.Body.String(), "kms timeout")
}

func TestBlobProxyRejectsPathOutsideMount(t *testing.T) {
	logger, _ := newCapturedLogger()
	sid := uuid.New()
	rev := &fakeRevealer{sessionID: sid, ownerEmail: "alice@example.org"}
	up := newUpstream(t, recordedResponse{status: http.StatusOK})
	h := newBlobHandler(t, rev, up.server.URL, logger)

	req := httptest.NewRequest("GET", "/elsewhere/"+validSHA, nil)
	req = req.WithContext(withSession(req.Context(), session.Session{ID: sid, OwnerEmail: "alice@example.org"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, up.requests())
}
