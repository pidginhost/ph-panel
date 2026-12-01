package account_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestAddSubdomainDocumentRootStaysInTenantHome drives the real route: a
// subdomain root may be tenant-relative or an absolute path inside the
// caller's own home, and anything that would root the vhost elsewhere is
// refused without writing a row.
func TestAddSubdomainDocumentRootStaysInTenantHome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)

	var homeDir string
	if err := db.QueryRowContext(t.Context(), `SELECT home_dir FROM accounts WHERE id=$1`, accountID).Scan(&homeDir); err != nil {
		t.Fatalf("load account home: %v", err)
	}

	accepted := []struct {
		prefix, root, stored string
	}{
		{"rel", "public_html/rel", "public_html/rel"},
		{"abs", homeDir + "/public_html/abs", "public_html/abs"},
	}
	for _, tc := range accepted {
		t.Run("accepts "+tc.prefix, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"prefix": tc.prefix, "document_root": tc.root})
			rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/subdomains", string(body))
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body.String())
			}
			var stored string
			if err := db.QueryRowContext(t.Context(),
				`SELECT document_root FROM subdomains WHERE domain_id=$1 AND prefix=$2`, domainID, tc.prefix,
			).Scan(&stored); err != nil {
				t.Fatalf("load subdomain: %v", err)
			}
			if stored != tc.stored {
				t.Fatalf("stored document_root = %q, want %q", stored, tc.stored)
			}
		})
	}

	rejected := []struct {
		prefix, root string
	}{
		{"etc", "/etc"},
		{"root", "/root"},
		{"other", "/home/other-tenant/public_html"},
		{"sibling", homeDir + "x/public_html"},
		{"home", homeDir},
		{"homeslash", homeDir + "/"},
		{"homedot", "."},
		{"homedotslash", "./"},
		{"abstrav", homeDir + "/../other-tenant/public_html"},
		{"reltrav", "../escape"},
		{"nested", "public_html/../../etc"},
		{"slash", "/public_html"},
		{"meta", homeDir + "/blog;curl evil"},
		{"empty", ""},
	}
	for _, tc := range rejected {
		t.Run("rejects "+tc.prefix, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"prefix": tc.prefix, "document_root": tc.root})
			rec := doJSON(t, router, token, "POST", "/domains/"+domainID+"/subdomains", string(body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil || resp.Error != "invalid_document_root" {
				t.Fatalf("error = %q (decode err %v), want invalid_document_root", resp.Error, err)
			}
			var count int
			if err := db.QueryRowContext(t.Context(),
				`SELECT COUNT(*) FROM subdomains WHERE domain_id=$1 AND prefix=$2`, domainID, tc.prefix,
			).Scan(&count); err != nil {
				t.Fatalf("count subdomains: %v", err)
			}
			if count != 0 {
				t.Fatalf("rejected subdomain %q was written", tc.prefix)
			}
		})
	}
}
