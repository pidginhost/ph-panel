package admin_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// adminTestEncryptionKey matches the key setupTestRouterFull builds the panel
// keyring with, so a blob this test seals is readable by the handler.
const adminTestEncryptionKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// seedAdminReseller inserts a reseller user and registers cleanup.
func seedAdminReseller(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
		id, "cpm-"+uuid.NewString()[:8], "cpm-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed reseller: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", id) })
	return id
}

// seedAdminCpanelJob inserts one migration job and registers cleanup.
func seedAdminCpanelJob(t *testing.T, db *sql.DB, createdBy uuid.UUID, status, phase string, credentials []byte) uuid.UUID {
	t.Helper()
	id := uuid.New()

	var sealed []byte
	if credentials != nil {
		keyring, err := crypto.NewKeyring(adminTestEncryptionKey, "")
		if err != nil {
			t.Fatalf("build test keyring: %v", err)
		}
		sealed, err = keyring.Encrypt(credentials)
		if err != nil {
			t.Fatalf("seal test credentials: %v", err)
		}
	}
	terminal := status != models.CpanelMigrationStatusPending && status != models.CpanelMigrationStatusRunning
	_, err := db.Exec(`INSERT INTO cpanel_migrations
		    (id, created_by, reseller_id, source_kind, status, phase, credentials_enc, finished_at)
		VALUES ($1, $2, $2, 'upload', $3, $4, $5, CASE WHEN $6 THEN NOW() ELSE NULL END)`,
		id, createdBy, status, phase, sealed, terminal)
	if err != nil {
		t.Fatalf("seed cpanel migration: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM cpanel_migrations WHERE id = $1", id) })
	return id
}

// TestCpanelMigrationAdminMount pins what separates the owner mount from the
// reseller one: an owner may name another operator as the imported account's
// owner and may act on jobs they did not create. Everything else -- ownership
// scoping, the one-shot credential reveal -- is the same handler set and is
// pinned in the reseller package.
func TestCpanelMigrationAdminMount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	jobs := repo.NewCpanelMigrationRepo(db)

	send := func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("an owner may create a job for another operator", func(t *testing.T) {
		reseller := seedAdminReseller(t, db)
		rec := send(t, "POST", "/cpanel-migrations", map[string]any{
			"source_kind": "upload",
			"reseller_id": reseller.String(),
		})
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data models.CpanelMigration `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode create response: %v (%s)", err, rec.Body.String())
		}
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM cpanel_migrations WHERE id = $1", resp.Data.ID) })

		job, err := jobs.FindByID(t.Context(), resp.Data.ID)
		if err != nil {
			t.Fatalf("load created job: %v", err)
		}
		if job.ResellerID != reseller {
			t.Fatalf("reseller_id is %s, want the named operator %s", job.ResellerID, reseller)
		}
		if job.CreatedBy != ownerID {
			t.Fatalf("created_by is %s, want the acting owner %s", job.CreatedBy, ownerID)
		}
	})

	t.Run("a refused create answers with a reason code", func(t *testing.T) {
		remote := func(change func(map[string]any)) map[string]any {
			body := map[string]any{
				"source_kind": "remote", "source_host": "cpanel.example.test",
				"source_username": "bob", "source_token": "SECRETTOKEN",
			}
			change(body)
			return body
		}
		for code, body := range map[string]map[string]any{
			"source_incomplete":       remote(func(b map[string]any) { delete(b, "source_token") }),
			"source_username_invalid": remote(func(b map[string]any) { b["source_username"] = "root" }),
			"source_port_not_allowed": remote(func(b map[string]any) { b["source_port"] = 22 }),
			"source_kind_invalid":     {"source_kind": "carrier-pigeon"},
		} {
			rec := send(t, "POST", "/cpanel-migrations", body)
			if rec.Code != 422 {
				t.Fatalf("%s: expected 422, got %d: %s", code, rec.Code, rec.Body.String())
			}
			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("%s: decode: %v", code, err)
			}
			if len(resp) != 1 || resp["error"] != code {
				t.Fatalf("%s: body = %s, want only that code", code, rec.Body.String())
			}
		}
	})

	t.Run("an owner reads a job another operator created", func(t *testing.T) {
		other := seedAdminReseller(t, db)
		id := seedAdminCpanelJob(t, db, other,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil).String()

		rec := send(t, "GET", "/cpanel-migrations/"+id, nil)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		list := send(t, "GET", "/cpanel-migrations?per_page=100", nil)
		if list.Code != 200 {
			t.Fatalf("list: expected 200, got %d: %s", list.Code, list.Body.String())
		}
		if !bytes.Contains(list.Body.Bytes(), []byte(id)) {
			t.Fatal("the owner's listing did not carry another operator's job")
		}
	})

	t.Run("apply refuses a job that is not awaiting a review", func(t *testing.T) {
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil).String()
		rec := send(t, "POST", "/cpanel-migrations/"+id+"/apply", nil)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCodeOf(rec.Body.Bytes()); code != "migration_not_awaiting_review" {
			t.Fatalf("expected migration_not_awaiting_review, got %q", code)
		}
	})

	t.Run("apply moves a reviewed job on to applying", func(t *testing.T) {
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseAwaitingReview, nil)
		rec := send(t, "POST", "/cpanel-migrations/"+id.String()+"/apply", nil)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		job, err := jobs.FindByID(t.Context(), id)
		if err != nil {
			t.Fatalf("load job: %v", err)
		}
		if job.Phase != models.CpanelMigrationPhaseApplying {
			t.Fatalf("phase is %q, want applying", job.Phase)
		}
	})

	t.Run("a cancel cannot be undone by the phase that was running", func(t *testing.T) {
		// A phase already in flight when the operator cancels used to write
		// its next phase onto the finished row and hand the job back to the
		// runner, so the cancel silently did nothing.
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil)

		rec := send(t, "POST", "/cpanel-migrations/"+id.String()+"/cancel",
			map[string]string{"reason": "operator changed their mind"})
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		job, err := jobs.FindByID(t.Context(), id)
		if err != nil {
			t.Fatalf("load job: %v", err)
		}
		if job.Status != models.CpanelMigrationStatusCanceled {
			t.Fatalf("status is %q, want canceled", job.Status)
		}
		if job.Error != "operator changed their mind" {
			t.Fatalf("error is %q, want the operator's reason", job.Error)
		}

		if err := jobs.UpdatePhase(t.Context(), id, models.CpanelMigrationPhaseParsing); !errors.Is(err, repo.ErrCpanelMigrationFinished) {
			t.Fatalf("advancing a canceled job returned %v, want ErrCpanelMigrationFinished", err)
		}
		if err := jobs.MarkFailed(t.Context(), id, "the phase failed after the cancel"); !errors.Is(err, repo.ErrCpanelMigrationFinished) {
			t.Fatalf("failing a canceled job returned %v, want ErrCpanelMigrationFinished", err)
		}
		after, err := jobs.FindByID(t.Context(), id)
		if err != nil {
			t.Fatalf("reload job: %v", err)
		}
		if after.Status != models.CpanelMigrationStatusCanceled || after.Error != "operator changed their mind" {
			t.Fatalf("the cancel was overwritten: status %q error %q", after.Status, after.Error)
		}
	})

	t.Run("delete refuses a running job and takes a finished one", func(t *testing.T) {
		running := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil)
		rec := send(t, "DELETE", "/cpanel-migrations/"+running.String(), nil)
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCodeOf(rec.Body.Bytes()); code != "migration_running" {
			t.Fatalf("expected migration_running, got %q", code)
		}
		if _, err := jobs.FindByID(t.Context(), running); err != nil {
			t.Fatalf("the refused delete removed the job anyway: %v", err)
		}

		finished := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusFailed, models.CpanelMigrationPhaseStaging, nil)
		ok := send(t, "DELETE", "/cpanel-migrations/"+finished.String(), nil)
		if ok.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", ok.Code, ok.Body.String())
		}
		if _, err := jobs.FindByID(t.Context(), finished); !errors.Is(err, repo.ErrCpanelMigrationNotFound) {
			t.Fatalf("job survived the delete: %v", err)
		}
	})

	t.Run("unrevealed credentials are pruned after their window", func(t *testing.T) {
		// The blob holds every password the import generated, so a job whose
		// operator never opened the reveal must not keep them recoverable for
		// the life of the row.
		blob, err := json.Marshal([]map[string]string{{"kind": "account", "identity": "u", "password": "p"}})
		if err != nil {
			t.Fatalf("encode credentials: %v", err)
		}
		fresh := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusSuccess, models.CpanelMigrationPhaseCompleted, blob)
		stale := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusSuccess, models.CpanelMigrationPhaseCompleted, blob)
		if _, err := db.Exec("UPDATE cpanel_migrations SET finished_at = NOW() - INTERVAL '8 days' WHERE id = $1", stale); err != nil {
			t.Fatalf("age the stale job: %v", err)
		}

		pruned, err := jobs.PruneUnrevealedCredentials(t.Context(), timeDaysAgo(7))
		if err != nil {
			t.Fatalf("prune: %v", err)
		}
		if pruned < 1 {
			t.Fatal("the sweep cleared nothing")
		}
		staleRow, err := jobs.FindByID(t.Context(), stale)
		if err != nil {
			t.Fatalf("load stale job: %v", err)
		}
		if len(staleRow.CredentialsEnc) != 0 {
			t.Fatal("the stale job still holds its generated credentials")
		}
		freshRow, err := jobs.FindByID(t.Context(), fresh)
		if err != nil {
			t.Fatalf("load fresh job: %v", err)
		}
		if len(freshRow.CredentialsEnc) == 0 {
			t.Fatal("the sweep cleared a job still inside its window")
		}
	})
}

// errorCodeOf extracts the code from an httputil.RespondError body.
func errorCodeOf(body []byte) string {
	var resp struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &resp)
	return resp.Error
}

func timeDaysAgo(days int) time.Time {
	return time.Now().AddDate(0, 0, -days)
}

// TestCpanelMigrationArchiveUpload pins the guards the endpoint applies before
// it forwards anything. The streaming itself is covered against a fake node in
// core/internal/cpanel; what matters here is that a request which must not
// reach a node never gets that far.
func TestCpanelMigrationArchiveUpload(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	upload := func(t *testing.T, id, contentRange, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/cpanel-migrations/"+id+"/archive", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/octet-stream")
		if contentRange != "" {
			req.Header.Set("Content-Range", contentRange)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("a malformed content-range is refused", func(t *testing.T) {
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil).String()

		for _, header := range []string{"", "bytes 0-99/*", "0-99/100", "bytes 99-0/100", "chunks 0-9/10"} {
			rec := upload(t, id, header, "payload")
			if rec.Code != 400 {
				t.Fatalf("content-range %q: expected 400, got %d: %s", header, rec.Code, rec.Body.String())
			}
			if code := errorCodeOf(rec.Body.Bytes()); code != "invalid_content_range" {
				t.Fatalf("content-range %q: expected invalid_content_range, got %q", header, code)
			}
		}
	})

	t.Run("a remote-source job does not accept an upload", func(t *testing.T) {
		// The node fetches a remote job's archive itself. Accepting one here
		// would write a second archive over the slot it is filling.
		id := uuid.New()
		if _, err := db.Exec(`INSERT INTO cpanel_migrations
			    (id, created_by, reseller_id, source_kind, source_host, source_username, status, phase)
			VALUES ($1, $2, $2, 'remote', 'cpanel.example.test', 'bob', 'running', 'staging')`,
			id, ownerID); err != nil {
			t.Fatalf("seed remote job: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM cpanel_migrations WHERE id = $1", id) })

		rec := upload(t, id.String(), "bytes 0-6/7", "payload")
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCodeOf(rec.Body.Bytes()); code != "archive_upload_not_accepted" {
			t.Fatalf("expected archive_upload_not_accepted, got %q", code)
		}
	})

	t.Run("a job past staging does not accept an upload", func(t *testing.T) {
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseParsing, nil).String()

		rec := upload(t, id, "bytes 0-6/7", "payload")
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("a finished job does not accept an upload", func(t *testing.T) {
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusSuccess, models.CpanelMigrationPhaseCompleted, nil).String()

		rec := upload(t, id, "bytes 0-6/7", "payload")
		if rec.Code != 409 {
			t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("a job with nothing staged reports offset zero", func(t *testing.T) {
		// This is what a resuming browser asks for. A job with no slot has
		// staged nothing, and answering it must not require dialling a node.
		id := seedAdminCpanelJob(t, db, ownerID,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseStaging, nil).String()

		req := httptest.NewRequest("GET", "/cpanel-migrations/"+id+"/archive", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Offset int64 `json:"offset"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
		if resp.Data.Offset != 0 {
			t.Fatalf("offset = %d, want 0", resp.Data.Offset)
		}
	})
}
