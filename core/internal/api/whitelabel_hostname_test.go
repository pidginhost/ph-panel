package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
)

func accessTokenFor(t *testing.T, cfg *config.Config, userID uuid.UUID, role string) string {
	t.Helper()
	token, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, userID, "", "", role, 0)
	if err != nil {
		t.Fatalf("generate access token: %v", err)
	}
	return token
}

func putWhitelabel(t *testing.T, router http.Handler, path, token string, body map[string]string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := serveJSON(t, router, http.MethodPut, path, token, bytes.NewReader(raw))
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s response %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, resp.Error
}

func storedClientHostname(t *testing.T, db *sql.DB, userID uuid.UUID) (string, bool) {
	t.Helper()
	var host string
	err := db.QueryRow(`SELECT client_hostname FROM whitelabel_settings WHERE user_id = $1`, userID).Scan(&host)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("load whitelabel for %s: %v", userID, err)
	}
	return host, true
}

func brandingNameForHost(t *testing.T, router http.Handler, host string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/branding", nil)
	req.Host = host
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/branding for %s: status %d", host, rec.Code)
	}
	var resp struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode branding: %v", err)
	}
	return resp.Data.Name
}

// A whitelabel client hostname decides whose branding the panel shows to
// anyone who opens that hostname. Only owners and resellers may set one,
// it must be a real hostname, it may not be one of the panel's own
// hostnames or a name under them, and two owners may not claim the same
// name in any letter case.
func TestWhitelabelClientHostnameClaims_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
		if err := redis.Close(); err != nil {
			t.Errorf("close test redis: %v", err)
		}
	})

	cfg := config.Load()
	suffix := uuid.NewString()[:8]
	panelHost := "panel-" + suffix + ".example.test"
	accountHost := "my-" + suffix + ".example.test"
	cfg.PublicURL = "https://" + panelHost
	cfg.AccountPublicURL = "https://" + accountHost + ":8443"
	idnHost := "xn--bcher-kva." + suffix + ".example.test"
	cfg.AdminPublicURL = "https://bücher." + suffix + ".example.test"
	numericHost := "123panel-" + suffix + ".example.test"
	cfg.AppURLs["webmail"] = numericHost + ":7979"
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	ownerID, _ := seedUser(t, db, "owner")
	resellerA, _ := seedUser(t, db, "reseller")
	resellerB, _ := seedUser(t, db, "reseller")
	tenantID, _ := seedUser(t, db, "account")
	seedAccount(t, db, tenantID, resellerA)
	for _, id := range []uuid.UUID{ownerID, resellerA, resellerB, tenantID} {
		userID := id
		t.Cleanup(func() {
			db.Exec(`DELETE FROM whitelabel_settings WHERE user_id = $1`, userID) //nolint:errcheck
		})
	}
	ownerToken := accessTokenFor(t, cfg, ownerID, "owner")
	tokenA := accessTokenFor(t, cfg, resellerA, "reseller")
	tokenB := accessTokenFor(t, cfg, resellerB, "reseller")
	tenantToken := accessTokenFor(t, cfg, tenantID, "account")
	brandHost := "brand-" + suffix + ".example.test"

	t.Run("tenants cannot own whitelabel settings", func(t *testing.T) {
		for _, host := range []string{"tenant-" + suffix + ".example.test", panelHost} {
			code, _ := putWhitelabel(t, router, "/api/whitelabel", tenantToken,
				map[string]string{"brand_name": "Phish", "client_hostname": host})
			if code != http.StatusForbidden {
				t.Fatalf("tenant PUT with %s: status %d, want 403", host, code)
			}
		}
		if _, ok := storedClientHostname(t, db, tenantID); ok {
			t.Fatal("a refused tenant write created a whitelabel row")
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/whitelabel", tenantToken, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("tenant GET own whitelabel: status %d, want 403", rec.Code)
		}
		if rec := serveJSON(t, router, http.MethodGet, "/api/whitelabel/effective", tenantToken, nil); rec.Code != http.StatusOK {
			t.Fatalf("tenant GET effective branding: status %d, want 200", rec.Code)
		}
	})

	t.Run("malformed hostnames are refused", func(t *testing.T) {
		for _, host := range []string{
			"not a hostname", "https://" + brandHost, brandHost + ":443", brandHost + "/path",
			"203.0.113.5", "[2001:db8::1]", "localhost", "-bad.example.test", "bad-.example.test",
			"a..example.test", "*.example.test", "under_score.example.test", "example.123",
			"0x7f.0x1", "127.0.0.0x",
		} {
			code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenA,
				map[string]string{"brand_name": "A", "client_hostname": host})
			if code != http.StatusUnprocessableEntity || errCode != "invalid_client_hostname" {
				t.Fatalf("PUT %q: status %d error %q, want 422 invalid_client_hostname", host, code, errCode)
			}
		}
		if _, ok := storedClientHostname(t, db, resellerA); ok {
			t.Fatal("a refused write created a whitelabel row")
		}
	})

	t.Run("the panel's own hostnames are refused", func(t *testing.T) {
		for _, host := range []string{
			panelHost, "PANEL-" + suffix + ".Example.Test.", "portal." + panelHost, accountHost, "x.y." + accountHost,
			idnHost, "portal." + idnHost, numericHost,
		} {
			code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenA,
				map[string]string{"brand_name": "A", "client_hostname": host})
			if code != http.StatusUnprocessableEntity || errCode != "client_hostname_reserved" {
				t.Fatalf("PUT %q: status %d error %q, want 422 client_hostname_reserved", host, code, errCode)
			}
			code, errCode = putWhitelabel(t, router, "/api/admin/resellers/"+resellerB.String()+"/whitelabel", ownerToken,
				map[string]string{"brand_name": "B", "client_hostname": host})
			if code != http.StatusUnprocessableEntity || errCode != "client_hostname_reserved" {
				t.Fatalf("owner PUT %q for a reseller: status %d error %q, want 422 client_hostname_reserved", host, code, errCode)
			}
		}
		// A name that only ends with the panel's name is a different host.
		code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenA,
			map[string]string{"brand_name": "A", "client_hostname": "not" + panelHost})
		if code != http.StatusOK {
			t.Fatalf("PUT not%s: status %d error %q, want 200", panelHost, code, errCode)
		}
	})

	t.Run("a claimed hostname is unique across owners in any case", func(t *testing.T) {
		code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenA,
			map[string]string{"brand_name": "Brand A", "client_hostname": "Brand-" + suffix + ".Example.Test."})
		if code != http.StatusOK {
			t.Fatalf("reseller A claim: status %d error %q, want 200", code, errCode)
		}
		if host, _ := storedClientHostname(t, db, resellerA); host != brandHost {
			t.Fatalf("stored hostname %q, want normalized %q", host, brandHost)
		}

		code, errCode = putWhitelabel(t, router, "/api/whitelabel", tokenB,
			map[string]string{"brand_name": "Brand B", "client_hostname": "BRAND-" + suffix + ".example.test"})
		if code != http.StatusConflict || errCode != "client_hostname_taken" {
			t.Fatalf("reseller B claim: status %d error %q, want 409 client_hostname_taken", code, errCode)
		}
		code, errCode = putWhitelabel(t, router, "/api/admin/resellers/"+resellerB.String()+"/whitelabel", ownerToken,
			map[string]string{"brand_name": "Brand B", "client_hostname": brandHost})
		if code != http.StatusConflict || errCode != "client_hostname_taken" {
			t.Fatalf("owner claim for reseller B: status %d error %q, want 409 client_hostname_taken", code, errCode)
		}
		if host, _ := storedClientHostname(t, db, resellerB); host != "" {
			t.Fatalf("reseller B holds %q after refused claims", host)
		}

		// Re-saving your own claim is not a conflict.
		code, errCode = putWhitelabel(t, router, "/api/whitelabel", tokenA,
			map[string]string{"brand_name": "Brand A2", "client_hostname": brandHost})
		if code != http.StatusOK {
			t.Fatalf("reseller A re-save: status %d error %q, want 200", code, errCode)
		}
		if got := brandingNameForHost(t, router, "BRAND-"+suffix+".example.test:8443"); got != "Brand A2" {
			t.Fatalf("branding for the claimed host = %q, want Brand A2", got)
		}

		// Releasing the name lets another owner claim it.
		if code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenA,
			map[string]string{"brand_name": "Brand A2", "client_hostname": ""}); code != http.StatusOK {
			t.Fatalf("reseller A release: status %d error %q", code, errCode)
		}
		if code, errCode := putWhitelabel(t, router, "/api/whitelabel", tokenB,
			map[string]string{"brand_name": "Brand B", "client_hostname": brandHost}); code != http.StatusOK {
			t.Fatalf("reseller B claim after release: status %d error %q, want 200", code, errCode)
		}
	})

	t.Run("a stored claim on a panel hostname is never served", func(t *testing.T) {
		// Rows written before these checks existed may still name a panel
		// hostname, and the panel's hostnames can change after a claim.
		legacyID, _ := seedUser(t, db, "reseller")
		t.Cleanup(func() {
			db.Exec(`DELETE FROM whitelabel_settings WHERE user_id = $1`, legacyID) //nolint:errcheck
		})
		for _, host := range []string{panelHost, idnHost, "portal." + idnHost, numericHost} {
			if _, err := db.Exec(
				`INSERT INTO whitelabel_settings (user_id, brand_name, client_hostname) VALUES ($1, 'Phish', $2)
				 ON CONFLICT (user_id) DO UPDATE SET client_hostname = EXCLUDED.client_hostname`,
				legacyID, host); err != nil {
				t.Fatalf("seed legacy claim: %v", err)
			}
			if got := brandingNameForHost(t, router, host+".:8443"); got == "Phish" {
				t.Fatalf("the panel's own hostname %s served a stored claim's branding", host)
			}
		}
	})
}
