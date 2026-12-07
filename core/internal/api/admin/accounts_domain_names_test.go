package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname/domainnametest"
)

func TestAdminCreateAccountRefusesReservedMainDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	for name, want := range map[string]string{
		"localhost":     "reserved_domain_name",
		"db.internal":   "reserved_domain_name",
		"bad_name.test": "invalid_domain_name",
		domainnametest.OfLength("long-"+uuid.NewString()[:8], 235): "domain_name_too_long",
	} {
		suffix := uuid.NewString()[:8]
		body, _ := json.Marshal(map[string]interface{}{
			"username":    "adm-names-" + suffix,
			"email":       "adm-names-" + suffix + "@example.com",
			"password":    "testpass123",
			"main_domain": name,
		})
		req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		var resp struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if rec.Code != 422 || resp.Error != want {
			t.Fatalf("main_domain %q: got %d %s, want 422 %s", name, rec.Code, rec.Body.String(), want)
		}
		var users int
		if err := db.QueryRow(`SELECT count(*) FROM users WHERE username = $1`, "adm-names-"+suffix).Scan(&users); err != nil {
			t.Fatalf("count users: %v", err)
		}
		if users != 0 {
			t.Fatalf("main_domain %q: the account was created anyway", name)
		}
	}
}

// The longest domain a zone can serve is accepted as a main domain.
func TestAdminCreateAccountAcceptsLongestZoneName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	nodeID, cleanupNode := seedFleetNode(t, db, nil)
	defer cleanupNode()
	suffix := uuid.NewString()[:8]
	body, _ := json.Marshal(map[string]interface{}{
		"node_id":     nodeID.String(),
		"username":    "adm-long-" + suffix,
		"email":       "adm-long-" + suffix + "@example.com",
		"password":    "testpass123",
		"main_domain": domainnametest.OfLength("long-"+suffix, 234),
	})
	req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("234-character main domain: got %d %s, want 201", rec.Code, rec.Body.String())
	}
}
