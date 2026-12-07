package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
)

type issuedSession struct {
	access  string
	refresh string
	jti     string
	sid     string
}

// loginSession signs username in through the real login endpoint, so the
// session is tracked in Redis exactly as a browser login would be.
func loginSession(t *testing.T, router http.Handler, cfg *config.Config, username, password string) issuedSession {
	t.Helper()
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatalf("encode login body: %v", err)
	}
	rec := serveJSON(t, router, http.MethodPost, "/api/auth/login", "", bytes.NewReader(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s: status %d: %s", username, rec.Code, rec.Body.String())
	}
	return decodeSession(t, cfg, rec)
}

// refreshSession presents a refresh token to the real refresh endpoint.
func refreshSession(t *testing.T, router http.Handler, refresh string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"refresh_token": refresh})
	if err != nil {
		t.Fatalf("encode refresh body: %v", err)
	}
	return serveJSON(t, router, http.MethodPost, "/api/auth/refresh", "", bytes.NewReader(body))
}

func decodeSession(t *testing.T, cfg *config.Config, rec *httptest.ResponseRecorder) issuedSession {
	t.Helper()
	var resp struct {
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	jti, err := auth.ParseJTI(cfg.JWTSecret, resp.Data.AccessToken)
	if err != nil {
		t.Fatalf("parse jti: %v", err)
	}
	refresh, err := auth.ValidateRefreshToken(cfg.JWTSecret, resp.Data.RefreshToken)
	if err != nil {
		t.Fatalf("parse refresh token: %v", err)
	}
	return issuedSession{access: resp.Data.AccessToken, refresh: resp.Data.RefreshToken, jti: jti, sid: refresh.SessionID}
}

func serveJSON(t *testing.T, router http.Handler, method, path, token string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

type sessionRow struct {
	ID         string `json:"id"`
	LastSeenAt string `json:"last_seen_at"`
	Current    bool   `json:"current"`
}

func listAccountSessions(t *testing.T, router http.Handler, token string) []sessionRow {
	t.Helper()
	rec := serveJSON(t, router, http.MethodGet, "/api/account/sessions", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list sessions: status %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data []sessionRow `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	return resp.Data
}

// A browser session revoked from the sessions page, or ended by logout,
// must stop working on the account API at once, the same as it does on
// every other route group. The account routes authenticate through the
// API-token-aware middleware, so this drives the real router end to end.
func TestAccountRoutesHonourSessionRevocation_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	// App launches read the account SPA origin from configuration.
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", "https://account.example.test")
	cfg := config.Load()
	ownerID, _ := seedUser(t, db, "owner")
	tenantID, tenantName := seedUser(t, db, "account")
	seedAccount(t, db, tenantID, ownerID)
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	laptop := loginSession(t, router, cfg, tenantName, "testpass123")
	phone := loginSession(t, router, cfg, tenantName, "testpass123")

	t.Run("session list marks the caller's own session", func(t *testing.T) {
		rows := listAccountSessions(t, router, laptop.access)
		current := map[string]bool{}
		for _, row := range rows {
			if row.LastSeenAt == "" {
				t.Fatalf("session %s has no last activity; rows=%+v", row.ID, rows)
			}
			current[row.ID] = row.Current
		}
		if got, ok := current[laptop.sid]; !ok || !got {
			t.Fatalf("laptop session %s: listed=%v current=%v, want listed and current; rows=%+v", laptop.sid, ok, got, rows)
		}
		if got, ok := current[phone.sid]; !ok || got {
			t.Fatalf("phone session %s: listed=%v current=%v, want listed and not current; rows=%+v", phone.sid, ok, got, rows)
		}
	})

	t.Run("revoked session is refused on account routes", func(t *testing.T) {
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", phone.access, nil); rec.Code != http.StatusOK {
			t.Fatalf("phone before revoke: status %d, want 200: %s", rec.Code, rec.Body.String())
		}
		phoneApp := appPanelToken(t, router, cfg, phone.access, "file-manager")
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", phoneApp, nil); rec.Code != http.StatusOK {
			t.Fatalf("phone app token before revoke: status %d, want 200: %s", rec.Code, rec.Body.String())
		}
		rec := serveJSON(t, router, http.MethodDelete, "/api/account/sessions/"+phone.sid, laptop.access, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("revoke phone: status %d: %s", rec.Code, rec.Body.String())
		}
		for _, path := range []string{"/api/account/profile", "/api/account/sessions", "/api/account/domains"} {
			if rec := serveJSON(t, router, http.MethodGet, path, phone.access, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s with revoked session: status %d, want 401: %s", path, rec.Code, rec.Body.String())
			}
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/auth/me", phone.access, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/auth/me with revoked session: status %d, want 401", rec.Code)
		}
		if rec := refreshSession(t, router, phone.refresh); rec.Code != http.StatusUnauthorized {
			t.Fatalf("refresh of revoked session: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", phoneApp, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("app token of revoked session: status %d, want 401: %s", rec.Code, rec.Body.String())
		}

		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", laptop.access, nil); rec.Code != http.StatusOK {
			t.Fatalf("laptop after revoking phone: status %d, want 200: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("app launch needs a live session to bind its token to", func(t *testing.T) {
		// A valid access token that no session issued, such as one minted
		// before sessions were tracked, cannot hand out an app token that
		// no revoke would reach.
		untracked, err := auth.GenerateAccessToken(cfg.JWTSecret, cfg.JWTAccessTTL, tenantID, tenantName+"@phpanel.local", tenantName, "account", 0)
		if err != nil {
			t.Fatal(err)
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", untracked, nil); rec.Code != http.StatusOK {
			t.Fatalf("untracked token on profile: status %d, want 200: %s", rec.Code, rec.Body.String())
		}
		rec := serveJSON(t, router, http.MethodGet, "/api/account/apps/file-manager/session", untracked, nil)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "session_ended") {
			t.Fatalf("app launch without a session: status %d, want 401 session_ended: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("session revoked after a refresh stays revoked", func(t *testing.T) {
		tablet := loginSession(t, router, cfg, tenantName, "testpass123")
		rec := refreshSession(t, router, tablet.refresh)
		if rec.Code != http.StatusOK {
			t.Fatalf("refresh tablet: status %d: %s", rec.Code, rec.Body.String())
		}
		refreshed := decodeSession(t, cfg, rec)
		if refreshed.sid != tablet.sid {
			t.Fatalf("refresh moved the tablet to session %s, want %s", refreshed.sid, tablet.sid)
		}
		listed := 0
		for _, row := range listAccountSessions(t, router, laptop.access) {
			if row.ID == tablet.sid {
				listed++
			}
		}
		if listed != 1 {
			t.Fatalf("tablet session listed %d times after a refresh, want once", listed)
		}
		if rec := serveJSON(t, router, http.MethodDelete, "/api/account/sessions/"+tablet.sid, laptop.access, nil); rec.Code != http.StatusOK {
			t.Fatalf("revoke tablet: status %d: %s", rec.Code, rec.Body.String())
		}
		for name, access := range map[string]string{"before the refresh": tablet.access, "after the refresh": refreshed.access} {
			if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", access, nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("access token from %s after revoke: status %d, want 401: %s", name, rec.Code, rec.Body.String())
			}
		}
		if rec := refreshSession(t, router, refreshed.refresh); rec.Code != http.StatusUnauthorized {
			t.Fatalf("refresh after revoke: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("reused refresh token ends the session", func(t *testing.T) {
		tablet := loginSession(t, router, cfg, tenantName, "testpass123")
		rec := refreshSession(t, router, tablet.refresh)
		if rec.Code != http.StatusOK {
			t.Fatalf("refresh tablet: status %d: %s", rec.Code, rec.Body.String())
		}
		refreshed := decodeSession(t, cfg, rec)
		if rec := refreshSession(t, router, tablet.refresh); rec.Code != http.StatusUnauthorized ||
			!strings.Contains(rec.Body.String(), "refresh_token_reused") {
			t.Fatalf("replayed refresh token: status %d, want 401 refresh_token_reused: %s", rec.Code, rec.Body.String())
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", refreshed.access, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("newer access token after reuse: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
		if rec := refreshSession(t, router, refreshed.refresh); rec.Code != http.StatusUnauthorized {
			t.Fatalf("newer refresh token after reuse: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
		for _, row := range listAccountSessions(t, router, laptop.access) {
			if row.ID == tablet.sid {
				t.Fatalf("session %s still listed after reuse", tablet.sid)
			}
		}
	})

	t.Run("logged-out session is refused on account routes", func(t *testing.T) {
		laptopApp := appPanelToken(t, router, cfg, laptop.access, "dns-manager")
		body, err := json.Marshal(map[string]string{"refresh_token": laptop.refresh})
		if err != nil {
			t.Fatal(err)
		}
		if rec := serveJSON(t, router, http.MethodPost, "/api/auth/logout", laptop.access, bytes.NewReader(body)); rec.Code != http.StatusOK {
			t.Fatalf("logout: status %d: %s", rec.Code, rec.Body.String())
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", laptop.access, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/account/profile after logout: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
		if rec := refreshSession(t, router, laptop.refresh); rec.Code != http.StatusUnauthorized {
			t.Fatalf("refresh after logout: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/account/profile", laptopApp, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("app token after logout: status %d, want 401: %s", rec.Code, rec.Body.String())
		}
	})
}

// A refresh token is single-use. Two refreshes racing with the same token
// must not both get a session: exactly one wins and the others are
// refused.
func TestRefreshTokenIsSingleUse_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	cfg := config.Load()
	_, username := seedUser(t, db, "owner")
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})
	s := loginSession(t, router, cfg, username, "testpass123")
	body, err := json.Marshal(map[string]string{"refresh_token": s.refresh})
	if err != nil {
		t.Fatal(err)
	}

	const concurrent = 8
	recs := make(chan *httptest.ResponseRecorder, concurrent)
	var pending sync.WaitGroup
	for range concurrent {
		pending.Go(func() {
			recs <- serveJSON(t, router, http.MethodPost, "/api/auth/refresh", "", bytes.NewReader(body))
		})
	}
	pending.Wait()
	close(recs)
	var winners []*httptest.ResponseRecorder
	for rec := range recs {
		switch rec.Code {
		case http.StatusOK:
			winners = append(winners, rec)
		case http.StatusUnauthorized:
		default:
			t.Fatalf("parallel refresh: status %d, want 200 or 401", rec.Code)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("parallel refreshes with one token: %d succeeded, want exactly 1", len(winners))
	}
	// The losers presented a token that was already swapped: that is reuse,
	// and it ends the session the winner got too.
	won := decodeSession(t, cfg, winners[0])
	if rec := serveJSON(t, router, http.MethodGet, "/api/auth/me", won.access, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("winner's access token after reuse: status %d, want 401", rec.Code)
	}
	if rec := refreshSession(t, router, won.refresh); rec.Code != http.StatusUnauthorized {
		t.Fatalf("winner's refresh token after reuse: status %d, want 401", rec.Code)
	}
}
