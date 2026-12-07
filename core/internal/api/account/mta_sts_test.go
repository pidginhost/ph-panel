package account_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestSetDomainMTASTSMode covers the per-domain MTA-STS mode endpoint:
// invalid modes are rejected, valid modes persist, and a domain created
// without an explicit mode defaults to testing (the auto-rollout).
func TestSetDomainMTASTSMode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "sts-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeMain,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	if err := domains.Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck

	// Auto-rollout: a domain created without an explicit mode defaults
	// to testing.
	if domain.MTASTSMode != models.MTASTSModeTesting {
		t.Errorf("new domain MTASTSMode = %q, want testing", domain.MTASTSMode)
	}

	base := "/domains/" + domain.ID.String() + "/mta-sts"
	do := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PATCH", base, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Invalid mode is rejected.
	if rec := do(`{"mta_sts_mode":"bogus"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bogus mode = %d, want 422; body %s", rec.Code, rec.Body.String())
	}

	// Raise to enforce.
	if rec := do(`{"mta_sts_mode":"enforce"}`); rec.Code != http.StatusOK {
		t.Fatalf("enforce = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	got, err := domains.FindByID(t.Context(), domain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MTASTSMode != models.MTASTSModeEnforce {
		t.Errorf("persisted mode = %q, want enforce", got.MTASTSMode)
	}

	// Opt out -> none.
	if rec := do(`{"mta_sts_mode":"none"}`); rec.Code != http.StatusOK {
		t.Fatalf("none = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	got, _ = domains.FindByID(t.Context(), domain.ID)
	if got.MTASTSMode != models.MTASTSModeNone {
		t.Errorf("persisted mode = %q, want none", got.MTASTSMode)
	}
}

func TestSetDomainMTASTSModeRejectsRemoteMailRouting(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "remote-sts-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MailRouting:  models.DomainMailRoutingRemote,
		MTASTSMode:   models.MTASTSModeNone,
	}
	if err := domains.Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck

	req := httptest.NewRequest("PATCH", "/domains/"+domain.ID.String()+"/mta-sts", bytes.NewBufferString(`{"mta_sts_mode":"enforce"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("remote enforce = %d, want 422; body %s", rec.Code, rec.Body.String())
	}
	got, err := domains.FindByID(t.Context(), domain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MTASTSMode != models.MTASTSModeNone {
		t.Errorf("persisted mode = %q, want none", got.MTASTSMode)
	}
}

func TestSetDomainMailRoutingRemoteClearsMTASTSMode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "remote-clear-sts-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MailRouting:  models.DomainMailRoutingLocal,
		MTASTSMode:   models.MTASTSModeEnforce,
	}
	if err := domains.Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck

	req := httptest.NewRequest("PATCH", "/domains/"+domain.ID.String()+"/mail-routing", bytes.NewBufferString(`{"mail_routing":"remote"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("remote routing = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data models.Domain `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.MailRouting != models.DomainMailRoutingRemote {
		t.Errorf("response mail_routing = %q, want remote", resp.Data.MailRouting)
	}
	if resp.Data.MTASTSMode != models.MTASTSModeNone {
		t.Errorf("response mta_sts_mode = %q, want none", resp.Data.MTASTSMode)
	}

	got, err := domains.FindByID(t.Context(), domain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MailRouting != models.DomainMailRoutingRemote {
		t.Errorf("persisted mail_routing = %q, want remote", got.MailRouting)
	}
	if got.MTASTSMode != models.MTASTSModeNone {
		t.Errorf("persisted mta_sts_mode = %q, want none", got.MTASTSMode)
	}
}

func TestSetDomainMailRoutingRemoteRepairsStaleMTASTSMode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	domains := repo.NewDomainRepo(db)
	domain := &models.Domain{
		AccountID:    acctID,
		Name:         "remote-repair-sts-" + uuid.New().String()[:8] + ".test.local",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
		MailRouting:  models.DomainMailRoutingRemote,
		MTASTSMode:   models.MTASTSModeEnforce,
	}
	if err := domains.Create(t.Context(), domain); err != nil {
		t.Fatalf("create domain: %v", err)
	}
	defer db.Exec("DELETE FROM domains WHERE id=$1", domain.ID) //nolint:errcheck

	req := httptest.NewRequest("PATCH", "/domains/"+domain.ID.String()+"/mail-routing", bytes.NewBufferString(`{"mail_routing":"remote"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("remote routing = %d, want 200; body %s", rec.Code, rec.Body.String())
	}

	got, err := domains.FindByID(t.Context(), domain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.MailRouting != models.DomainMailRoutingRemote {
		t.Errorf("persisted mail_routing = %q, want remote", got.MailRouting)
	}
	if got.MTASTSMode != models.MTASTSModeNone {
		t.Errorf("persisted mta_sts_mode = %q, want none", got.MTASTSMode)
	}
}
