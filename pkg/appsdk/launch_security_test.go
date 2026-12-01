package appsdk

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestBootstrapFormMatchesNormalizedPanelOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, panelURL, origin string
	}{
		{"https default port", "https://panel.example.test:443", "https://panel.example.test"},
		{"http default port", "http://panel.example.test:80", "http://panel.example.test"},
		{"padded port", "https://panel.example.test:08443", "https://panel.example.test:8443"},
		{"ipv6", "https://[2001:0db8:0:0:0:0:0:1]:443", "https://[2001:db8::1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, signedOrigin := range []bool{false, true} {
				store := NewStore[stubAdapter]()
				t.Cleanup(store.Close)
				creds := map[string]any{"host": "example.test"}
				configuredURL := tc.panelURL
				if signedOrigin {
					creds["origin_panel_url"] = tc.panelURL
					configuredURL = "https://fallback.example.test"
				}
				token := launchTokenWithCreds(t, "secret", creds)
				calls := 0
				h := HandleBootstrapForm(store, "secret", configuredURL, "file-manager", "", func(map[string]any) (stubAdapter, error) {
					calls++
					return stubAdapter{}, nil
				})
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, launchRequest(token, tc.origin))
				if rec.Code != http.StatusSeeOther || calls != 1 {
					t.Fatalf("signed origin=%v: status=%d adapter calls=%d, want 303 and 1", signedOrigin, rec.Code, calls)
				}
				cookie := cookieNamed(t, rec, SessionCookieName("file-manager"))
				if sess := store.Get(cookie.Value); sess == nil || sess.PanelURL != tc.panelURL {
					t.Fatal("launch did not preserve its panel URL in the session")
				}
			}
		})
	}
}

func TestBootstrapFormRejectsInvalidOriginWithoutConsumingToken(t *testing.T) {
	for _, origin := range []string{
		"", "null", "https://other.example.test", "http://panel.example.test",
		"https://panel.example.test:8443", "https://user@panel.example.test",
		"https://panel.example.test/path", "https://panel.example.test?query=value",
		"https://panel.example.test#fragment", "https://panel.example.test https://other.example.test",
	} {
		t.Run(origin, func(t *testing.T) {
			store := NewStore[stubAdapter]()
			t.Cleanup(store.Close)
			calls := 0
			h := HandleBootstrapForm(store, "secret", "https://fallback.example.test", "file-manager", "", func(map[string]any) (stubAdapter, error) {
				calls++
				return stubAdapter{}, nil
			})
			token := launchTokenWithCreds(t, "secret", map[string]any{"origin_panel_url": "https://panel.example.test"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, launchRequest(token, origin))
			if rec.Code != http.StatusForbidden || calls != 0 || len(rec.Result().Cookies()) != 0 {
				t.Fatalf("invalid origin: status=%d adapter calls=%d cookies=%d", rec.Code, calls, len(rec.Result().Cookies()))
			}
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, launchRequest(token, "https://panel.example.test"))
			if rec.Code != http.StatusSeeOther || calls != 1 {
				t.Fatal("refused origin consumed the launch token")
			}
		})
	}
}

func TestLaunchTokenLedgerRejectsExpiryAtConsumption(t *testing.T) {
	start := time.Unix(1000, 0)
	expires := start.Add(30 * time.Second)
	for _, previouslyUsed := range []bool{false, true} {
		for _, now := range []time.Time{expires, expires.Add(time.Second)} {
			ledger := &launchTokenLedger{seen: map[string]time.Time{}}
			if previouslyUsed && !ledger.firstUse("launch", expires, func() time.Time { return start }) {
				t.Fatal("first use of an unexpired token was refused")
			}
			// JWT validation may have finished before expiry while this request
			// waited to consume the token. Pruning must not make it usable again.
			if ledger.firstUse("launch", expires, func() time.Time { return now }) {
				t.Fatalf("expired token accepted: previously used=%v, now=%v", previouslyUsed, now)
			}
		}
	}
}

func TestLaunchTokenLedgerChecksTimeUnderLock(t *testing.T) {
	ledger := &launchTokenLedger{seen: map[string]time.Time{}}
	expires := time.Unix(1000, 0)
	clockCalled := false
	clock := func() time.Time {
		clockCalled = true
		if ledger.mu.TryLock() {
			ledger.mu.Unlock()
			t.Error("expiry clock was read before acquiring the ledger lock")
		}
		return expires
	}
	if ledger.firstUse("launch", expires, clock) {
		t.Fatal("token that expired while waiting for the lock was accepted")
	}
	if !clockCalled {
		t.Fatal("expiry was not checked at consumption")
	}
}

func TestSameOriginRejectsInvalidPanelURL(t *testing.T) {
	for _, panelURL := range []string{
		"", "null", "ftp://panel.example.test", "https://user@panel.example.test",
		"https://panel.example.test/path", "https://panel.example.test:65536",
	} {
		if sameOrigin(panelURL, panelURL) {
			t.Errorf("invalid origin %q matched itself", panelURL)
		}
	}
}

func TestLaunchTokenLedgerPrunesOnlyExpiredIDs(t *testing.T) {
	now := time.Unix(1000, 0)
	ledger := &launchTokenLedger{seen: map[string]time.Time{
		"expired": now,
		"live":    now.Add(time.Minute),
	}}
	clock := func() time.Time { return now }
	if !ledger.firstUse("new", now.Add(time.Minute), clock) {
		t.Fatal("fresh token was refused")
	}
	if _, ok := ledger.seen["expired"]; ok {
		t.Fatal("expired token was retained")
	}
	if ledger.firstUse("live", now.Add(time.Minute), clock) {
		t.Fatal("pruning removed an unexpired token")
	}
	if len(ledger.seen) != 2 {
		t.Fatalf("ledger has %d entries, want the two live tokens", len(ledger.seen))
	}
}

func TestBootstrapFormConcurrentReplayCreatesOneSession(t *testing.T) {
	store := NewStore[stubAdapter]()
	t.Cleanup(store.Close)
	var calls atomic.Int32
	h := HandleBootstrapForm(store, "secret", "https://panel.example.test", "file-manager", "", func(map[string]any) (stubAdapter, error) {
		calls.Add(1)
		return stubAdapter{}, nil
	})
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(time.Minute), jwt.ClaimStrings{"bootstrap"}, "file-manager")
	const count = 32
	responses := make([]*httptest.ResponseRecorder, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, launchRequest(token, "https://panel.example.test"))
			responses[i] = rec
		}()
	}
	close(start)
	wg.Wait()
	succeeded := 0
	for _, rec := range responses {
		switch rec.Code {
		case http.StatusSeeOther:
			succeeded++
			cookie := cookieNamed(t, rec, SessionCookieName("file-manager"))
			if store.Get(cookie.Value) == nil {
				t.Fatal("accepted launch has no session")
			}
		case http.StatusUnauthorized:
			if len(rec.Result().Cookies()) != 0 {
				t.Fatal("replayed launch set cookies")
			}
		default:
			t.Fatalf("unexpected launch status %d", rec.Code)
		}
	}
	store.mu.Lock()
	sessions := len(store.sessions)
	store.mu.Unlock()
	if succeeded != 1 || calls.Load() != 1 || sessions != 1 {
		t.Fatalf("successes=%d adapters=%d sessions=%d, want one of each", succeeded, calls.Load(), sessions)
	}
}
