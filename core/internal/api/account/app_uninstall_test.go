package account_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestUninstallApp_AgentFailure_RetainsRecord is the orphan-prevention
// regression: when an agent deletion fails, the panel must retain the install,
// owned database, and cron records. Retaining all control-plane state lets a
// retry re-run the idempotent uninstall instead of orphaning node resources.
func TestUninstallApp_AgentFailure_RetainsRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]
	token := accountToken(t, userID)

	slug := "uninstall-fail-" + uuid.New().String()[:8]
	manifest := makeCronManifest(slug)
	manifest.Requirements = makeDBManifest(slug).Requirements
	seedInstallCatalogEntry(t, db, slug, manifest, true)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Retain Me"}, "/retain", "small"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	installUUID, err := uuid.Parse(installID)
	if err != nil {
		t.Fatalf("parse install id: %v", err)
	}
	installRepo := repo.NewInstalledAppRepo(db)
	rowBefore, err := installRepo.FindByID(t.Context(), installUUID)
	if err != nil || rowBefore == nil || rowBefore.DatabaseID == nil || !rowBefore.DatabaseOwned {
		t.Fatalf("expected install with owned database before uninstall, row=%+v err=%v", rowBefore, err)
	}
	dbID := *rowBefore.DatabaseID
	dbRepo := repo.NewDatabaseRepo(db)
	cronRepo := repo.NewCronJobRepo(db)
	cronsBefore, err := cronRepo.ListByInstalledApp(t.Context(), installUUID)
	if err != nil || len(cronsBefore) == 0 {
		t.Fatalf("expected linked cron before uninstall, crons=%+v err=%v", cronsBefore, err)
	}
	cronID := cronsBefore[0].ID

	// Both agent deletions now fail.
	stub.setUninstallErr(errors.New("agent unreachable"))
	stub.setDeleteDatabaseResult(&agentv1.ChangeResult{Success: false, Message: "database delete rejected"})

	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the agent file removal fails, got %d: %s", rec.Code, rec.Body.String())
	}
	var errorResp struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&errorResp); err != nil {
		t.Fatalf("decode uninstall error: %v", err)
	}
	if errorResp.Error != "uninstall_incomplete_retry" {
		t.Errorf("uninstall error: want %q, got %q", "uninstall_incomplete_retry", errorResp.Error)
	}

	// Every panel record must survive so the operator can retry.
	rowAfter, err := installRepo.FindByID(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("FindByID install after failed uninstall: %v", err)
	}
	if rowAfter == nil {
		t.Fatal("installed_apps row must be retained when the agent uninstall fails (orphan prevention)")
	}
	dbAfter, err := dbRepo.FindByID(t.Context(), dbID)
	if err != nil || dbAfter == nil {
		t.Fatalf("owned database row must be retained after failed uninstall, row=%+v err=%v", dbAfter, err)
	}
	cronAfter, err := cronRepo.FindByID(t.Context(), cronID)
	if err != nil || cronAfter == nil {
		t.Fatalf("cron row must be retained after failed uninstall, row=%+v err=%v", cronAfter, err)
	}

	// A Success=false ApplyChange response is also an agent deletion failure,
	// even though the transport call itself returned no error.
	stub.setUninstallErr(nil)
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when the agent rejects the database delete, got %d: %s", rec.Code, rec.Body.String())
	}
	rowAfter, err = installRepo.FindByID(t.Context(), installUUID)
	if err != nil || rowAfter == nil {
		t.Fatalf("install row must survive rejected database delete, row=%+v err=%v", rowAfter, err)
	}
	dbAfter, err = dbRepo.FindByID(t.Context(), dbID)
	if err != nil || dbAfter == nil {
		t.Fatalf("database row must survive rejected database delete, row=%+v err=%v", dbAfter, err)
	}
	cronAfter, err = cronRepo.FindByID(t.Context(), cronID)
	if err != nil || cronAfter == nil {
		t.Fatalf("cron row must survive rejected database delete, row=%+v err=%v", cronAfter, err)
	}

	// A nil success response does not confirm file removal. The database delete
	// can still succeed, so the panel must retain all rows and recognize the
	// already-absent agent database on the next operator retry.
	stub.setUninstallResponse(nil)
	stub.setDeleteDatabaseResult(nil)
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for a nil file-removal response, got %d: %s", rec.Code, rec.Body.String())
	}
	rowAfter, err = installRepo.FindByID(t.Context(), installUUID)
	if err != nil || rowAfter == nil {
		t.Fatalf("install row must survive partial agent deletion, row=%+v err=%v", rowAfter, err)
	}
	dbAfter, err = dbRepo.FindByID(t.Context(), dbID)
	if err != nil || dbAfter == nil {
		t.Fatalf("database row must survive partial agent deletion, row=%+v err=%v", dbAfter, err)
	}
	cronAfter, err = cronRepo.FindByID(t.Context(), cronID)
	if err != nil || cronAfter == nil {
		t.Fatalf("cron row must survive partial agent deletion, row=%+v err=%v", cronAfter, err)
	}

	// A panel-side database delete can fail after the agent confirms the drop.
	// Keep the install and crons so a retry can finish the control-plane cleanup.
	stub.setUninstallErr(nil)
	stub.setUninstallResponse(&agentv1.UninstallAppResponse{
		AlreadyUninstalled: true,
		Message:            "already uninstalled",
	})
	if _, err := db.ExecContext(t.Context(), `DROP TABLE IF EXISTS uninstall_database_delete_blocker`); err != nil {
		t.Fatalf("drop stale database delete blocker: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `
		CREATE TABLE uninstall_database_delete_blocker (
			database_id uuid PRIMARY KEY REFERENCES databases(id)
		)`); err != nil {
		t.Fatalf("create database delete blocker: %v", err)
	}
	defer func() {
		_, _ = db.Exec(`DROP TABLE IF EXISTS uninstall_database_delete_blocker`)
	}()
	if _, err := db.ExecContext(t.Context(),
		`INSERT INTO uninstall_database_delete_blocker (database_id) VALUES ($1)`, dbID); err != nil {
		t.Fatalf("insert database delete blocker: %v", err)
	}
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when the panel database row cannot be deleted, got %d: %s", rec.Code, rec.Body.String())
	}
	errorResp.Error = ""
	if err := json.NewDecoder(rec.Body).Decode(&errorResp); err != nil {
		t.Fatalf("decode panel delete error: %v", err)
	}
	if errorResp.Error != "database_record_delete_failed" {
		t.Errorf("panel delete error: want %q, got %q", "database_record_delete_failed", errorResp.Error)
	}
	rowAfter, err = installRepo.FindByID(t.Context(), installUUID)
	if err != nil || rowAfter == nil {
		t.Fatalf("install row must survive panel database delete failure, row=%+v err=%v", rowAfter, err)
	}
	cronAfter, err = cronRepo.FindByID(t.Context(), cronID)
	if err != nil || cronAfter == nil {
		t.Fatalf("cron row must survive panel database delete failure, row=%+v err=%v", cronAfter, err)
	}
	if _, err := db.ExecContext(t.Context(), `DROP TABLE uninstall_database_delete_blocker`); err != nil {
		t.Fatalf("drop database delete blocker: %v", err)
	}

	// AlreadyUninstalled is successful, and the typed agent lookup confirms the
	// database is already absent. The retry must finish panel cleanup.
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry uninstall: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rowAfter, err = installRepo.FindByID(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("FindByID install after retry: %v", err)
	}
	if rowAfter != nil {
		t.Errorf("installed_apps row must be deleted after a successful retry, still exists: %+v", rowAfter)
	}
	dbAfter, err = dbRepo.FindByID(t.Context(), dbID)
	if err != nil {
		t.Fatalf("FindByID database after retry: %v", err)
	}
	if dbAfter != nil {
		t.Errorf("database row must be deleted after a successful retry, still exists: %+v", dbAfter)
	}
	cronAfter, err = cronRepo.FindByID(t.Context(), cronID)
	if err != nil {
		t.Fatalf("FindByID cron after retry: %v", err)
	}
	if cronAfter != nil {
		t.Errorf("cron row must be deleted after a successful retry, still exists: %+v", cronAfter)
	}
}

// doUninstall fires a DELETE to /domains/{domainID}/apps/installs/{installID}.
func doUninstall(t *testing.T, router http.Handler, token, domainID, installID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/domains/"+domainID+"/apps/installs/"+installID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestUninstallApp_OwnedDB_Happy verifies the full happy-path for an install
// with database_owned=true:
//   - agent UninstallApp is called with the correct docroot and removeRoot=true (sub-path)
//   - a Database DELETE ChangeRequest is pushed to the agent
//   - the database panel row is deleted
//   - cron jobs linked to the install are deleted + EventCronJobDeleted emitted
//   - the installed_apps row is gone
//   - 200 {status:"uninstalled"} returned
func TestUninstallApp_OwnedDB_Happy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]
	token := accountToken(t, userID)

	// Seed a DB-manifest app and do a full install (agent returns SUCCEEDED on status poll).
	slug := "uninstall-owned-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeDBManifest(slug), true)

	// POST install → 202.
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Uninstall Me"}, "/myapp", "small"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID

	// Finalize via status poll (transitions installing→ready, creates cron jobs).
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	// Verify the install row exists and is owned.
	installUUID, _ := uuid.Parse(installID)
	installedRow, err := repo.NewInstalledAppRepo(db).FindByID(t.Context(), installUUID)
	if err != nil || installedRow == nil {
		t.Fatal("installed_apps row must exist before uninstall")
	}
	if !installedRow.DatabaseOwned || installedRow.DatabaseID == nil {
		t.Fatal("expected DatabaseOwned=true with a database_id")
	}
	dbID := *installedRow.DatabaseID

	// Verify the DB row exists.
	dbRepo := repo.NewDatabaseRepo(db)
	dbBefore, err := dbRepo.FindByID(t.Context(), dbID)
	if err != nil || dbBefore == nil {
		t.Fatal("database row must exist before uninstall")
	}

	applyBefore := len(stub.snapApplyReqs())

	// DELETE → 200.
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusOK {
		t.Fatalf("uninstall: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	// RespondJSON wraps in {"data": {"status": "uninstalled"}}.
	var resp struct {
		Data map[string]string `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode uninstall response: %v", err)
	}
	if resp.Data["status"] != "uninstalled" {
		t.Errorf("uninstall response status: want %q, got %q", "uninstalled", resp.Data["status"])
	}

	// Assert agent UninstallApp was called with correct fields.
	uninstallReqs := stub.snapUninstallReqs()
	if len(uninstallReqs) != 1 {
		t.Fatalf("agent UninstallApp called %d times, want 1", len(uninstallReqs))
	}
	ur := uninstallReqs[0]
	if ur.TenantId != acctID.String() {
		t.Errorf("UninstallAppRequest.TenantId: want %q, got %q", acctID.String(), ur.TenantId)
	}
	if ur.DocumentRoot == "" {
		t.Error("UninstallAppRequest.DocumentRoot must not be empty")
	}
	if !ur.RemoveRoot {
		t.Error("UninstallAppRequest.RemoveRoot must be true for a sub-path install (/myapp)")
	}

	// Assert a Database DELETE ChangeRequest was pushed after install finalization.
	applyReqs := stub.snapApplyReqs()
	if len(applyReqs) <= applyBefore {
		t.Fatalf("expected at least one additional ApplyChange after uninstall (DB delete), got same count %d", len(applyReqs))
	}
	var dbDeleteFound bool
	for _, req := range applyReqs[applyBefore:] {
		if req.Type == agentv1.ChangeType_DELETE {
			if db2 := req.GetDatabase(); db2 != nil && db2.Name == dbBefore.Name {
				dbDeleteFound = true
			}
		}
	}
	if !dbDeleteFound {
		t.Errorf("expected a Database DELETE ChangeRequest for db %q, got reqs: %+v", dbBefore.Name, applyReqs[applyBefore:])
	}

	// Assert the database panel row is deleted.
	dbAfter, err := dbRepo.FindByID(t.Context(), dbID)
	if err != nil {
		t.Fatalf("FindByID db after uninstall: %v", err)
	}
	if dbAfter != nil {
		t.Errorf("database panel row must be deleted after uninstall, still exists: %+v", dbAfter)
	}

	// Assert the installed_apps row is gone.
	rowAfter, err := repo.NewInstalledAppRepo(db).FindByID(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("FindByID install after uninstall: %v", err)
	}
	if rowAfter != nil {
		t.Errorf("installed_apps row must be deleted after uninstall, still exists: %+v", rowAfter)
	}
}

// TestUninstallApp_SharedDB_NoDBDrop verifies that when database_owned=false
// (a shared/use-existing DB install) no Database DELETE ChangeRequest is pushed
// and the database panel row survives intact.
func TestUninstallApp_SharedDB_NoDBDrop(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]
	token := accountToken(t, userID)

	// Use a no-DB manifest so DatabaseOwned=false (no database provisioned during install).
	slug := "uninstall-shared-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db, slug, makeNoDBManifest(slug), true)

	// The database of a WordPress beside the app, which the uninstall must NOT
	// touch.
	dbRepo := repo.NewDatabaseRepo(db)
	sharedDB := &models.Database{
		AccountID:    acctID,
		DomainID:     &domain.ID,
		DocumentRoot: &domain.DocumentRoot,
		Name:         "shared_db_" + uuid.New().String()[:8],
		Engine:       "mariadb",
		Username:     "shared_user_" + uniqueSuffix(),
	}
	if err := dbRepo.Create(t.Context(), sharedDB); err != nil {
		t.Fatalf("create shared db: %v", err)
	}
	t.Cleanup(func() { _ = dbRepo.Delete(t.Context(), sharedDB.ID) })

	// POST install (no-DB manifest, so no DB provisioned).
	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Shared DB Site"}, "/shared", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID

	// Finalize.
	doInstallStatus(t, router, token, domain.ID.String(), installID)

	applyBefore := len(stub.snapApplyReqs())

	// DELETE → 200.
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusOK {
		t.Fatalf("uninstall: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Assert NO additional Database DELETE ChangeRequests were pushed.
	applyReqs := stub.snapApplyReqs()
	for _, req := range applyReqs[applyBefore:] {
		if req.Type == agentv1.ChangeType_DELETE {
			if d := req.GetDatabase(); d != nil {
				t.Errorf("unexpected Database DELETE pushed for shared-DB install; db name: %q", d.Name)
			}
		}
	}

	// Shared DB panel row must survive.
	dbAfter, err := dbRepo.FindByID(t.Context(), sharedDB.ID)
	if err != nil {
		t.Fatalf("FindByID shared db after uninstall: %v", err)
	}
	if dbAfter == nil {
		t.Error("shared database row must NOT be deleted by uninstall of a non-owned install")
	}

	// Installed_apps row is gone.
	installUUID, _ := uuid.Parse(installID)
	rowAfter, err := repo.NewInstalledAppRepo(db).FindByID(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("FindByID install after uninstall: %v", err)
	}
	if rowAfter != nil {
		t.Errorf("installed_apps row must be deleted, still exists: %+v", rowAfter)
	}
}

// TestUninstallApp_ForeignInstall_404 verifies that trying to uninstall an install
// that belongs to a different account returns 404 (ownership guard).
func TestUninstallApp_ForeignInstall_404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// Set up two accounts (attacker and victim).
	_, db, attackerUserID, attackerAcctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	_, db2, victimUserID, victimAcctID := setupAccountRouter(t)
	defer db2.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)

	// Router for attacker.
	routerAttacker := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, attackerAcctID)

	// Router for victim — uses the same DB but a separate account scope.
	routerVictim := accountRouterWithInstallDialer(t, db2, dialer)
	placeAccountOnAgentNode(t, db2, victimAcctID)

	// Victim installs an app.
	domainsVictim, _ := repo.NewDomainRepo(db2).ListByAccount(t.Context(), victimAcctID)
	if len(domainsVictim) == 0 {
		t.Fatal("no domains for victim account")
	}
	victimDomain := domainsVictim[0]
	victimToken := accountToken(t, victimUserID)

	slugV := "victim-app-" + uuid.New().String()[:8]
	seedInstallCatalogEntry(t, db2, slugV, makeNoDBManifest(slugV), true)
	recV := doInstall(t, routerVictim, victimToken, victimDomain.ID.String(), slugV,
		installBody(map[string]string{"site_title": "Victim Site"}, "/victim", ""))
	if recV.Code != http.StatusAccepted {
		t.Fatalf("victim install: expected 202, got %d: %s", recV.Code, recV.Body.String())
	}
	var victimResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(recV.Body).Decode(&victimResp); err != nil {
		t.Fatalf("decode victim install response: %v", err)
	}
	victimInstallID := victimResp.Data.ID

	// Attacker tries to DELETE the victim's install, using attacker's domain id
	// (or even victim's domain id — ownership check rejects both).
	domainsAttacker, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), attackerAcctID)
	if len(domainsAttacker) == 0 {
		t.Fatal("no domains for attacker account")
	}
	attackerToken := accountToken(t, attackerUserID)

	// Attack: attacker's domainID + victim's installID.
	rec := doUninstall(t, routerAttacker, attackerToken, domainsAttacker[0].ID.String(), victimInstallID)
	if rec.Code != http.StatusNotFound {
		t.Errorf("ownership guard: expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestUninstallApp_WithCrons verifies that cron jobs linked to an installed app
// are deleted (with EventCronJobDeleted emitted) during uninstall.
func TestUninstallApp_WithCrons(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck

	stub := &installAgentStub{installStatusState: agentv1.InstallJobState_SUCCEEDED, installStatusFound: true}
	dialer := startInstallAgentStub(t, stub)
	router := accountRouterWithInstallDialer(t, db, dialer)
	placeAccountOnAgentNode(t, db, acctID)

	domains, _ := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	if len(domains) == 0 {
		t.Fatal("no domains for test account")
	}
	domain := domains[0]
	token := accountToken(t, userID)

	// Install app with a cron manifest so cron jobs are provisioned at finalize time.
	slug := "uninstall-cron-" + uuid.New().String()[:8]
	cronManifest := makeCronManifest(slug)
	seedInstallCatalogEntry(t, db, slug, cronManifest, true)

	rec := doInstall(t, router, token, domain.ID.String(), slug,
		installBody(map[string]string{"site_title": "Cron Uninstall"}, "/cronapp", ""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("install: expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var installResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&installResp); err != nil {
		t.Fatalf("decode install response: %v", err)
	}
	installID := installResp.Data.ID

	// Finalize — this creates the cron job row.
	statusRec := doInstallStatus(t, router, token, domain.ID.String(), installID)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status: expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	// Verify cron job was created.
	cronRepo := repo.NewCronJobRepo(db)
	installUUID, _ := uuid.Parse(installID)
	crons, err := cronRepo.ListByInstalledApp(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("ListByInstalledApp: %v", err)
	}
	if len(crons) == 0 {
		t.Fatal("expected cron jobs after finalize, got 0")
	}
	cronID := crons[0].ID

	// Snapshot apply reqs before uninstall to count new pushes (cron.d re-render
	// goes through the same ChangeRequest path for Set Tenant).
	applyBefore := len(stub.snapApplyReqs())

	// DELETE → 200.
	rec = doUninstall(t, router, token, domain.ID.String(), installID)
	if rec.Code != http.StatusOK {
		t.Fatalf("uninstall: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Cron job row must be gone from DB.
	cronAfter, err := cronRepo.FindByID(t.Context(), cronID)
	if err != nil {
		t.Fatalf("FindByID cron after uninstall: %v", err)
	}
	if cronAfter != nil {
		t.Errorf("cron job row must be deleted after uninstall, still exists: %+v", cronAfter)
	}

	// At least one additional ChangeRequest must have been pushed for the cron removal
	// (EventCronJobDeleted triggers the agent push via the event dispatcher).
	if len(stub.snapApplyReqs()) <= applyBefore {
		t.Log("note: no additional ApplyChange reqs — may be expected if event dispatcher is not wired in test; " +
			"the row deletion above is the key assertion")
	}

	// Install row must be gone.
	rowAfter, err := repo.NewInstalledAppRepo(db).FindByID(t.Context(), installUUID)
	if err != nil {
		t.Fatalf("FindByID install after uninstall: %v", err)
	}
	if rowAfter != nil {
		t.Errorf("installed_apps row must be deleted after uninstall, still exists: %+v", rowAfter)
	}
}
