package appsdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// A browser holds one session cookie per app. Launching the app for a second
// account replaces it, so a tab still showing the first account must be
// refused instead of reading from or writing to the second one.
func TestRequestsStayOnTheAccountTheirTabOpened(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.Handle("POST /{$}", HandleBootstrapForm(store, "secret", server.URL, "db-manager", "", func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	}))
	mux.Handle("GET /api/session/me", HandleSessionMe(store, server.URL, "db-manager", ""))
	mux.Handle("POST /api/session/logout", HandleLogout(store, "db-manager", ""))
	served := 0
	mux.Handle("/api/data", CookieSessionMiddleware(store, "db-manager")(CSRFMiddleware("db-manager")(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served++
			WriteJSON(w, http.StatusOK, map[string]string{})
		}))))

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	send := func(method, path, account string, form url.Values) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, server.URL+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", server.URL)
		for _, cookie := range jar.Cookies(req.URL) {
			if cookie.Name == CSRFCookieName("db-manager") {
				req.Header.Set(HeaderCSRF, cookie.Value)
			}
		}
		if account != "" {
			req.Header.Set(HeaderAccount, account)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if path == "/api/data" && resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("session response could be reused across accounts")
		}
		if resp.StatusCode == http.StatusConflict && len(resp.Cookies()) != 0 {
			t.Error("a mismatched tab changed the active cookies")
		}
		var body map[string]any
		if resp.StatusCode != http.StatusSeeOther {
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, body
	}
	// open launches the app and returns the account the new tab learns.
	open := func(account string) string {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, BootstrapClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				ID: uuid.NewString(), Issuer: "phpanel", Audience: jwt.ClaimStrings{"bootstrap"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Second)),
			},
			AccountID: account, App: "db-manager", Credentials: map[string]any{"host": "example.test"},
		}).SignedString([]byte("secret"))
		if err != nil {
			t.Fatal(err)
		}
		if code, body := send(http.MethodPost, "/", "", url.Values{"token": {token}}); code != http.StatusSeeOther {
			t.Fatalf("launch -> %d %v", code, body)
		}
		_, me := send(http.MethodGet, "/api/session/me", "", nil)
		learned, _ := me["account_id"].(string)
		if learned != account {
			t.Fatalf("session/me account_id = %q, want %q", learned, account)
		}
		return learned
	}
	expect := func(what, method, path, account string, want int) {
		t.Helper()
		before := served
		code, body := send(method, path, account, nil)
		if code != want {
			t.Fatalf("%s: %s %s -> %d %v, want %d", what, method, path, code, body, want)
		}
		if want == http.StatusConflict && (body["error"] != "account_changed" || served != before) {
			t.Fatalf("%s: %s %s was served or gave the wrong error: %v", what, method, path, body)
		}
	}

	first := open("account-1")
	open("account-1")
	expect("second tab of the same account", http.MethodGet, "/api/data", first, http.StatusOK)
	expect("second tab of the same account", http.MethodPost, "/api/data", first, http.StatusOK)

	second := open("account-2")
	expect("metadata from the first tab", http.MethodGet, "/api/session/me", first, http.StatusConflict)
	expect("metadata from the second tab", http.MethodGet, "/api/session/me", second, http.StatusOK)
	expect("tab of the first account", http.MethodGet, "/api/data", first, http.StatusConflict)
	expect("tab of the first account", http.MethodPost, "/api/data", first, http.StatusConflict)
	expect("tab of the first account", http.MethodPost, "/api/session/logout", first, http.StatusConflict)
	expect("tab of the second account", http.MethodPost, "/api/data", second, http.StatusOK)
	expect("page loaded before an upgrade", http.MethodGet, "/api/data", "", http.StatusOK)

	open("account-1")
	expect("first account opened again", http.MethodPost, "/api/data", first, http.StatusOK)
	expect("first account opened again", http.MethodPost, "/api/session/logout", first, http.StatusOK)
}
