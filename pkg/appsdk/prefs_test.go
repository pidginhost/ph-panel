package appsdk

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"
)

// prefsRequest runs a preferences handler behind the cookie session
// middleware, the way NewRouter mounts it.
func prefsRequest(t *testing.T, store *Store[stubAdapter], sessionID, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := HandleGetPrefs
	if method == http.MethodPut {
		handler = HandleSetPrefs
	}
	req := httptest.NewRequest(method, "/api/preferences", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: SessionCookieName("file-manager"), Value: sessionID})
	rec := httptest.NewRecorder()
	CookieSessionMiddleware(store, "file-manager")(http.HandlerFunc(handler)).ServeHTTP(rec, req)
	return rec
}

func TestPrefsRoundTripPerSession(t *testing.T) {
	store := NewStore[stubAdapter]()
	t.Cleanup(store.Close)
	first := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "csrf-a")
	second := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "csrf-b")

	if rec := prefsRequest(t, store, first, http.MethodPut, `{"sort_by":"size"}`); rec.Code != http.StatusOK {
		t.Fatalf("set prefs -> %d: %s", rec.Code, rec.Body.String())
	}

	rec := prefsRequest(t, store, first, http.MethodGet, "")
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["sort_by"] != "size" || len(got) != 1 {
		t.Fatalf("first session prefs = %s (err %v), want only sort_by=size", rec.Body.String(), err)
	}

	rec = prefsRequest(t, store, second, http.MethodGet, "")
	got = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["sort_by"] != DefaultPreferences["sort_by"] {
		t.Fatalf("second session prefs = %s (err %v), want the defaults", rec.Body.String(), err)
	}
}

func TestSetPrefsRejectsNonObjectBody(t *testing.T) {
	store := NewStore[stubAdapter]()
	t.Cleanup(store.Close)
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "csrf-token")

	for _, body := range []string{"null", "[]", "not json"} {
		if rec := prefsRequest(t, store, id, http.MethodPut, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("set prefs %q -> %d, want 400", body, rec.Code)
		}
	}
}

// Preferences used to live in a process-global map keyed by session id that
// logout and expiry never cleaned. They must now be reachable only through
// the session, so dropping the session releases them.
func TestPrefsDoNotOutliveTheirSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, store *Store[stubAdapter], clock *fakeClock, id string)
	}{
		{"logout", func(_ *testing.T, store *Store[stubAdapter], _ *fakeClock, id string) { store.Remove(id) }},
		{"expiry sweep", func(_ *testing.T, store *Store[stubAdapter], clock *fakeClock, _ string) {
			clock.Advance(2 * time.Hour)
			store.sweep()
		}},
		{"expired lookup", func(t *testing.T, store *Store[stubAdapter], clock *fakeClock, id string) {
			clock.Advance(2 * time.Hour)
			if store.Get(id) != nil {
				t.Fatal("expired session was returned")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Now()}
			store := newStoreWithClock[stubAdapter](time.Hour, 12*time.Hour, clock.Now)
			t.Cleanup(store.Close)
			id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "csrf-token")
			if rec := prefsRequest(t, store, id, http.MethodPut, `{"sort_by":"size"}`); rec.Code != http.StatusOK {
				t.Fatalf("set prefs -> %d", rec.Code)
			}
			prefs := weak.Make(store.Get(id).appPrefs)

			runtime.GC()
			if prefs.Value() == nil {
				t.Fatal("preferences were released while the session is alive")
			}

			tc.end(t, store, clock, id)
			runtime.GC()
			if prefs.Value() != nil {
				t.Fatal("preferences survived the session they belong to")
			}
		})
	}
}
