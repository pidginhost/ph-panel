package account_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainWAFEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)
	nodeID := accountNodeID(t, db, acctID)
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, Capabilities: []string{"waf"},
	}); err != nil {
		t.Fatalf("report WAF capability: %v", err)
	}

	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "waf-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeMain,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	if err := repo.NewDomainRepo(db).Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck
	base := "/domains/" + domain.ID.String() + "/waf"

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	decodeMode := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var resp struct {
			WAFMode string `json:"waf_mode"`
		}
		decodeData(t, rec.Body.Bytes(), &resp)
		return resp.WAFMode
	}

	t.Run("get defaults to off", func(t *testing.T) {
		rec := do("GET", base, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, body %s", rec.Code, rec.Body.String())
		}
		if mode := decodeMode(t, rec); mode != "off" {
			t.Fatalf("waf_mode = %q, want off", mode)
		}
	})

	t.Run("enable blocking and read back", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"on"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT on = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := do("GET", base, "")
		if mode := decodeMode(t, rec); mode != "on" {
			t.Fatalf("waf_mode = %q, want on", mode)
		}
		fresh, err := repo.NewDomainRepo(db).FindByID(t.Context(), domain.ID)
		if err != nil || fresh == nil {
			t.Fatalf("reload domain: %v", err)
		}
		if fresh.WAFMode != "on" {
			t.Fatalf("stored waf_mode = %q, want on", fresh.WAFMode)
		}
	})

	t.Run("detect mode", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"detect"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT detect = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := do("GET", base, "")
		if mode := decodeMode(t, rec); mode != "detect" {
			t.Fatalf("waf_mode = %q, want detect", mode)
		}
	})

	t.Run("disable", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"off"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT off = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := do("GET", base, "")
		if mode := decodeMode(t, rec); mode != "off" {
			t.Fatalf("waf_mode = %q, want off", mode)
		}
	})

	t.Run("unknown mode rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"block"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT block = %d, want 422", rec.Code)
		}
	})

	t.Run("missing mode rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT without mode = %d, want 422", rec.Code)
		}
	})

	t.Run("empty mode rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"   "}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT empty mode = %d, want 422", rec.Code)
		}
	})

	t.Run("injection-shaped mode rejected", func(t *testing.T) {
		if rec := do("PUT", base, `{"waf_mode":"on; include /etc/passwd"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT injection = %d, want 422", rec.Code)
		}
	})

	t.Run("unknown domain is 404", func(t *testing.T) {
		if rec := do("GET", "/domains/"+uuid.NewString()+"/waf", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("GET unknown = %d, want 404", rec.Code)
		}
	})
}
