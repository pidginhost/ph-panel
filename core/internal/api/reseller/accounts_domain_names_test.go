package reseller_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
)

// The main domain of a new account goes through the same name rules as
// any other domain, and is stored in canonical form.
func TestResellerCreateAccountValidatesMainDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck
	token := makeToken(t, ownerID, "owner")

	create := func(mainDomain string) *httptest.ResponseRecorder {
		t.Helper()
		suffix := uuid.NewString()[:8]
		body, _ := json.Marshal(map[string]interface{}{
			"username":    "names-" + suffix,
			"email":       "names-" + suffix + "@example.com",
			"password":    "testpass123",
			"main_domain": mainDomain,
		})
		req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	errorCode := func(rec *httptest.ResponseRecorder) string {
		var resp struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.Error
	}

	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"localhost", 422, "reserved_domain_name"},
		{"intranet", 422, "invalid_domain_name"},
		{domainnametest.OfLength("long-"+uuid.NewString()[:8], 235), 422, "domain_name_too_long"},
	} {
		rec := create(tc.name)
		if rec.Code != tc.status || errorCode(rec) != tc.code {
			t.Fatalf("main_domain %q: got %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}

	label := uuid.NewString()[:8]
	rec := create("Main-" + strings.ToUpper(label) + ".Example.COM")
	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var stored string
	if err := db.QueryRow(`SELECT name FROM domains WHERE lower(name) = $1`, "main-"+label+".example.com").Scan(&stored); err != nil {
		t.Fatalf("load main domain: %v", err)
	}
	if stored != "main-"+label+".example.com" {
		t.Fatalf("stored main domain = %q, want the canonical lower-case name", stored)
	}

	if longest := create(domainnametest.OfLength("longest-"+label, 234)); longest.Code != 201 {
		t.Fatalf("234-character main domain: got %d %s, want 201", longest.Code, longest.Body.String())
	}

	rec = create("MAIN-" + label + ".example.com")
	if rec.Code != 409 || errorCode(rec) != "domain_already_exists" {
		t.Fatalf("case variant: got %d %s, want 409 domain_already_exists", rec.Code, rec.Body.String())
	}
}
