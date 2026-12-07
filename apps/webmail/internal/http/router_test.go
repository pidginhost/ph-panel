package http

import (
	"encoding/json"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

func TestNewRouter_RoutesDAVExtensionMethods(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		deps   func(nethttp.Handler) RouterDeps
	}{
		{
			name:   "caldav well-known propfind",
			method: "PROPFIND",
			path:   "/.well-known/caldav",
			deps: func(h nethttp.Handler) RouterDeps {
				return RouterDeps{CalDAVWellKnown: h}
			},
		},
		{
			name:   "caldav report",
			method: "REPORT",
			path:   "/dav/calendar/a_00000000-0000-0000-0000-000000000000/calendars/default/",
			deps: func(h nethttp.Handler) RouterDeps {
				return RouterDeps{CalDAV: h}
			},
		},
		{
			name:   "caldav mkcalendar",
			method: "MKCALENDAR",
			path:   "/dav/calendar/a_00000000-0000-0000-0000-000000000000/calendars/work/",
			deps: func(h nethttp.Handler) RouterDeps {
				return RouterDeps{CalDAV: h}
			},
		},
		{
			name:   "carddav mkcol",
			method: "MKCOL",
			path:   "/dav/contacts/a_00000000-0000-0000-0000-000000000000/addressbooks/work/",
			deps: func(h nethttp.Handler) RouterDeps {
				return RouterDeps{CardDAV: h}
			},
		},
		{
			name:   "dav proxy report",
			method: "REPORT",
			path:   "/dav-proxy/calendar/default/",
			deps: func(h nethttp.Handler) RouterDeps {
				return RouterDeps{DAVProxyCalendar: h}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			h := nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
				called = true
				if r.Method != tt.method {
					t.Fatalf("method = %q, want %q", r.Method, tt.method)
				}
				w.WriteHeader(nethttp.StatusNoContent)
			})
			router := NewRouter(tt.deps(h))

			req := httptest.NewRequest(tt.method, tt.path, nil)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)

			if rr.Code != nethttp.StatusNoContent {
				t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusNoContent)
			}
			if !called {
				t.Fatal("DAV handler was not called")
			}
		})
	}
}

func TestNewRouter_APIInfoReportsVersionAndAgentLocality(t *testing.T) {
	const release = "v1.2.3"
	original := Version
	Version = release
	t.Cleanup(func() { Version = original })

	router := NewRouter(RouterDeps{})
	req := httptest.NewRequest(nethttp.MethodGet, "/api/info", nil)
	rr := httptest.NewRecorder()

	router.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusOK {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusOK)
	}
	var body struct {
		Version         string `json:"version"`
		StorageLocality string `json:"storage_locality"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Version != release {
		t.Fatalf("version = %q, want %q", body.Version, release)
	}
	if body.StorageLocality != "agent" {
		t.Fatalf("storage_locality = %q, want agent", body.StorageLocality)
	}
}

func TestCSRFWhenSessionCookiePrimesOnlySessionMeAndRestoresBody(t *testing.T) {
	const body = `{"using":[],"method_calls":[["Session/me",{},"0"]]}`
	csrfCalled := false
	nextCalled := false

	handler := csrfWhenSessionCookie(func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			csrfCalled = true
			w.WriteHeader(nethttp.StatusForbidden)
		})
	}, OriginCheckWithSameOrigin(nil))(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		nextCalled = true
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read restored body: %v", err)
		}
		if string(got) != body {
			t.Fatalf("body = %q, want %q", got, body)
		}
		w.WriteHeader(nethttp.StatusNoContent)
	}))

	req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body))
	req.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: "session-cookie"})
	req.Header.Set("Origin", "http://example.com")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusNoContent {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusNoContent)
	}
	if !nextCalled {
		t.Fatal("expected priming request to reach downstream handler")
	}
	if csrfCalled {
		t.Fatal("csrf middleware should not run for Session/me-only priming")
	}
}

func TestCSRFWhenSessionCookieFallsThroughForMixedPrimingBatch(t *testing.T) {
	const body = `{"using":[],"method_calls":[["Session/me",{},"0"],["Mailbox/get",{},"1"]]}`
	protectedCalled := false
	var protectedBody string

	handler := csrfWhenSessionCookie(func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			protectedCalled = true
			got, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read protected body: %v", err)
			}
			protectedBody = string(got)
			w.WriteHeader(nethttp.StatusForbidden)
		})
	}, OriginCheckWithSameOrigin(nil))(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		t.Fatal("mixed batch bypassed CSRF middleware")
	}))

	req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body))
	req.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: "session-cookie"})
	req.Header.Set("Origin", "http://example.com")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusForbidden {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusForbidden)
	}
	if !protectedCalled {
		t.Fatal("expected mixed batch to fall through to CSRF middleware")
	}
	if protectedBody != body {
		t.Fatalf("protected body = %q, want %q", protectedBody, body)
	}
}

func TestCSRFWhenSessionCookieFallsThroughForOverLimitPrimingBody(t *testing.T) {
	body := `{"using":[],"method_calls":[["Session/me",{},"0"]]}` + strings.Repeat(" ", int(csrfPrimingBodyLimit)+1)
	protectedCalled := false
	var protectedBody string

	handler := csrfWhenSessionCookie(func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			protectedCalled = true
			got, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read protected body: %v", err)
			}
			protectedBody = string(got)
			w.WriteHeader(nethttp.StatusForbidden)
		})
	}, OriginCheckWithSameOrigin(nil))(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		t.Fatal("over-limit priming body bypassed CSRF middleware")
	}))

	req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body))
	req.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: "session-cookie"})
	req.Header.Set("Origin", "http://example.com")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusForbidden {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusForbidden)
	}
	if !protectedCalled {
		t.Fatal("expected over-limit body to fall through to CSRF middleware")
	}
	if protectedBody != body {
		t.Fatalf("protected body len = %d, want %d", len(protectedBody), len(body))
	}
}

// The priming exemption skips the csrf gate, so it must not also skip the
// Origin check: a request without an Origin, or with a foreign one, gets
// no exemption.
func TestCSRFWhenSessionCookiePrimingRequiresAcceptedOrigin(t *testing.T) {
	const body = `{"using":[],"method_calls":[["Session/me",{},"0"]]}`
	for _, tc := range []struct {
		name, origin string
		want         int
	}{
		{"missing origin", "", nethttp.StatusTeapot},
		{"foreign origin", "https://evil.example", nethttp.StatusForbidden},
		{"opaque origin", "null", nethttp.StatusForbidden},
		{"malformed origin", "://", nethttp.StatusForbidden},
		{"whitespace origin", " ", nethttp.StatusForbidden},
		{"relative origin", "/", nethttp.StatusForbidden},
		{"origin with path", "http://example.com/path", nethttp.StatusForbidden},
		{"origin with user info", "http://user@example.com", nethttp.StatusForbidden},
		{"origin with query", "http://example.com/?q=1", nethttp.StatusForbidden},
		{"origin with fragment", "http://example.com/#fragment", nethttp.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := csrfWhenSessionCookie(func(nethttp.Handler) nethttp.Handler {
				return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
					w.WriteHeader(nethttp.StatusTeapot)
				})
			}, OriginCheckWithSameOrigin(nil))(nethttp.HandlerFunc(func(nethttp.ResponseWriter, *nethttp.Request) {
				t.Fatal("priming without an accepted Origin reached the handler")
			}))
			req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body))
			req.AddCookie(&nethttp.Cookie{Name: CookieSession, Value: "session-cookie"})
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestApplyCSRFRefreshMarkerMatchesLoginCSRFCookie(t *testing.T) {
	expiresAt := time.Now().Add(time.Hour).UTC()
	sessionID := "00000000-0000-4000-8000-000000000001"
	loginRaw := json.RawMessage(fmt.Sprintf(`{"session_state":%q,"csrf_token":"csrf-token","expires_at":%q}`, sessionID, expiresAt.Format(time.RFC3339Nano)))
	refreshRaw := json.RawMessage(fmt.Sprintf(`{"csrf_token":"csrf-token","expires_at":%q}`, expiresAt.Format(time.RFC3339Nano)))

	loginRec := httptest.NewRecorder()
	if !applyLoginMarker(loginRec, loginRaw, true) {
		t.Fatal("login marker was not applied")
	}
	refreshRec := httptest.NewRecorder()
	if !applyCSRFRefreshMarker(refreshRec, refreshRaw, true) {
		t.Fatal("csrf refresh marker was not applied")
	}

	loginCSRF := findCookie(t, loginRec.Result().Cookies(), CookieCSRF)
	refreshCookies := refreshRec.Result().Cookies()
	if len(refreshCookies) != 1 {
		t.Fatalf("refresh emitted %d cookies, want 1", len(refreshCookies))
	}
	refreshCSRF := findCookie(t, refreshCookies, CookieCSRF)
	if refreshCSRF.Value != loginCSRF.Value {
		t.Fatalf("csrf value = %q, want %q", refreshCSRF.Value, loginCSRF.Value)
	}
	if refreshCSRF.Path != loginCSRF.Path || refreshCSRF.HttpOnly != loginCSRF.HttpOnly || refreshCSRF.Secure != loginCSRF.Secure || refreshCSRF.SameSite != loginCSRF.SameSite {
		t.Fatalf("refresh csrf attrs = %+v, want login attrs %+v", refreshCSRF, loginCSRF)
	}
	if diff := refreshCSRF.MaxAge - loginCSRF.MaxAge; diff < -1 || diff > 1 {
		t.Fatalf("refresh csrf max-age = %d, want approximately %d", refreshCSRF.MaxAge, loginCSRF.MaxAge)
	}
}

func TestApplyCSRFRefreshMarkerBailsWhenSessionStatePresent(t *testing.T) {
	expiresAt := time.Now().Add(time.Hour).UTC()
	raw := json.RawMessage(fmt.Sprintf(`{"session_state":"00000000-0000-4000-8000-000000000001","csrf_token":"csrf-token","expires_at":%q}`, expiresAt.Format(time.RFC3339Nano)))
	rec := httptest.NewRecorder()

	if applyCSRFRefreshMarker(rec, raw, true) {
		t.Fatal("csrf refresh marker accepted a response with session_state")
	}
	if got := len(rec.Result().Cookies()); got != 0 {
		t.Fatalf("cookies emitted = %d, want 0", got)
	}
}

func TestApplyCSRFRefreshMarkerRequiresLiveExpiry(t *testing.T) {
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"csrf_token":"csrf-token"}`),
		json.RawMessage(fmt.Sprintf(`{"csrf_token":"csrf-token","expires_at":%q}`, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano))),
	} {
		rec := httptest.NewRecorder()
		if applyCSRFRefreshMarker(rec, raw, true) {
			t.Fatalf("csrf refresh marker accepted %s", raw)
		}
		if got := len(rec.Result().Cookies()); got != 0 {
			t.Fatalf("cookies emitted = %d, want 0", got)
		}
	}
}

func findCookie(t *testing.T, cookies []*nethttp.Cookie, name string) *nethttp.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("missing cookie %q in %+v", name, cookies)
	return nil
}

func TestNewRouter_ServesValidFaviconManifest(t *testing.T) {
	router := NewRouter(RouterDeps{})
	req := httptest.NewRequest(nethttp.MethodGet, "/api/manifest.webmanifest", nil)
	rr := httptest.NewRecorder()

	router.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusOK {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusOK)
	}
	if contentType := rr.Header().Get("Content-Type"); contentType != "application/manifest+json" {
		t.Fatalf("Content-Type = %q, want application/manifest+json", contentType)
	}
	var body struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Display         string `json:"display"`
		BackgroundColor string `json:"background_color"`
		ThemeColor      string `json:"theme_color"`
		Icons           []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
		Shortcuts []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"shortcuts"`
	}
	dec := json.NewDecoder(rr.Body)
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if body.Name != "PH Panel Webmail" || body.ShortName != "Webmail" {
		t.Fatalf("unexpected app names: name=%q short_name=%q", body.Name, body.ShortName)
	}
	if body.StartURL != "/inbox" || body.Display != "standalone" {
		t.Fatalf("unexpected launch fields: start_url=%q display=%q", body.StartURL, body.Display)
	}
	if body.BackgroundColor != "#ffffff" || body.ThemeColor != "#4f46e5" {
		t.Fatalf("unexpected colours: background=%q theme=%q", body.BackgroundColor, body.ThemeColor)
	}
	if len(body.Icons) != 1 {
		t.Fatalf("icons len = %d, want 1", len(body.Icons))
	}
	icon := body.Icons[0]
	if icon.Src != "/favicon.svg" || icon.Sizes != "any" || icon.Type != "image/svg+xml" {
		t.Fatalf("icon = %+v, want /favicon.svg SVG entry", icon)
	}
	if len(body.Shortcuts) != 2 {
		t.Fatalf("shortcuts len = %d, want 2", len(body.Shortcuts))
	}
}

func TestNewRouter_RecordsHTTPMetricsByRoute(t *testing.T) {
	router := NewRouter(RouterDeps{})
	req := httptest.NewRequest(nethttp.MethodGet, "/api/info", nil)
	rr := httptest.NewRecorder()

	router.ServeHTTP(rr, req)

	if rr.Code != nethttp.StatusOK {
		t.Fatalf("status = %d, want %d", rr.Code, nethttp.StatusOK)
	}

	metricsReq := httptest.NewRequest(nethttp.MethodGet, "/metrics", nil)
	metricsRec := httptest.NewRecorder()
	pkgmetrics.Handler().ServeHTTP(metricsRec, metricsReq)
	if metricsRec.Code != nethttp.StatusOK {
		t.Fatalf("metrics status = %d", metricsRec.Code)
	}
	want := `phpanel_http_requests_total{method="GET",route="/api/info",status="200"}`
	if !strings.Contains(metricsRec.Body.String(), want) {
		t.Fatalf("missing webmail HTTP metric %q in:\n%s", want, metricsRec.Body.String())
	}
}
