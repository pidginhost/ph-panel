package account_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestErrorPageEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "ep-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeMain,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	if err := repo.NewDomainRepo(db).Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck
	base := "/domains/" + domain.ID.String() + "/error-pages"

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Upsert a 404 page.
	if rec := do("PUT", base+"/404", `{"content_html":"<h1>gone</h1>"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 404 = %d, body %s", rec.Code, rec.Body.String())
	}
	// Overwrite the same code.
	if rec := do("PUT", base+"/404", `{"content_html":"<h1>still gone</h1>"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT 404 overwrite = %d", rec.Code)
	}

	// List returns the single override.
	rec := do("GET", base, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	var pages []models.DomainErrorPage
	decodeData(t, rec.Body.Bytes(), &pages)
	if len(pages) != 1 || pages[0].StatusCode != 404 || pages[0].ContentHTML != "<h1>still gone</h1>" {
		t.Fatalf("unexpected list: %+v", pages)
	}

	// Unsupported status code.
	if rec := do("PUT", base+"/418", `{"content_html":"<h1>teapot</h1>"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT 418 = %d, want 422", rec.Code)
	}
	// Empty content.
	if rec := do("PUT", base+"/500", `{"content_html":""}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT empty = %d, want 422", rec.Code)
	}
	// Oversized stored content is rejected before it can reach the agent push payload.
	tooLargeContent := `{"content_html":"` + strings.Repeat("x", models.DomainErrorPageMaxContentBytes+1) + `"}`
	if rec := do("PUT", base+"/500", tooLargeContent); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT too large = %d, want 422", rec.Code)
	}
	// A much larger request body is rejected by the bounded decoder.
	if rec := do("PUT", base+"/500", strings.Repeat(" ", models.DomainErrorPageMaxContentBytes*6+2048)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT huge request = %d, want 413", rec.Code)
	}

	// Delete the override, then a second delete 404s.
	if rec := do("DELETE", base+"/404", ""); rec.Code != http.StatusOK {
		t.Fatalf("DELETE 404 = %d", rec.Code)
	}
	if rec := do("DELETE", base+"/404", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE 404 again = %d, want 404", rec.Code)
	}

	// A token that does not own this domain cannot read its pages.
	otherToken := accountToken(t, uuid.New())
	req := httptest.NewRequest("GET", base, nil)
	req.Header.Set("Authorization", "Bearer "+otherToken)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("cross-account GET = %d, want non-200", rec.Code)
	}
}
