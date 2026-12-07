package reseller_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// testEncryptionKey is the fixed 32-byte hex key the cPanel migration tests
// run the panel keyring with, so a sealed credential blob written by the test
// is readable by the handler under test.
const testEncryptionKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// seedCpanelJob inserts one migration job owned by createdBy and registers
// cleanup. status and phase are the row's starting state; credentials, when
// non-nil, is sealed with the test keyring so a reveal can read it back.
func seedCpanelJob(t *testing.T, db *sql.DB, createdBy uuid.UUID, status, phase string, credentials []byte) uuid.UUID {
	t.Helper()
	id := uuid.New()

	var sealed []byte
	if credentials != nil {
		keyring, err := crypto.NewKeyring(testEncryptionKey, "")
		if err != nil {
			t.Fatalf("build test keyring: %v", err)
		}
		sealed, err = keyring.Encrypt(credentials)
		if err != nil {
			t.Fatalf("seal test credentials: %v", err)
		}
	}

	// The table's check constraint requires finished_at on a terminal status
	// and refuses it on the others.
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

// TestCpanelMigrationResellerIsolation pins the authorization rules of the
// reseller mount. A cPanel import creates an account, so every ownership rule
// the account-creation path enforces has to hold here too: a reseller that
// could name another operator, another operator's plan, or a node outside its
// allocation would use the importer to do what CreateAccount refuses.
func TestCpanelMigrationResellerIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("ENCRYPTION_KEY", testEncryptionKey)

	router, db, _ := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	attacker := seedReseller(t, db)
	victim := seedReseller(t, db)
	attackerTok := makeToken(t, attacker, "reseller")
	attackerPlan := seedResellerPlan(t, db, attacker).String()

	post := func(t *testing.T, path, tok string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest("POST", path, &buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	send := func(t *testing.T, method, path, tok string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	createdJobID := func(t *testing.T, rec *httptest.ResponseRecorder) uuid.UUID {
		t.Helper()
		var resp struct {
			Data models.CpanelMigration `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode create response: %v (%s)", err, rec.Body.String())
		}
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM cpanel_migrations WHERE id = $1", resp.Data.ID) })
		return resp.Data.ID
	}

	t.Run("reseller_id in the body is ignored", func(t *testing.T) {
		rec := post(t, "/cpanel-migrations", attackerTok, map[string]any{
			"source_kind": "upload",
			"plan_id":     attackerPlan,
			"reseller_id": victim.String(),
		})
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		id := createdJobID(t, rec)

		job, err := repo.NewCpanelMigrationRepo(db).FindByID(t.Context(), id)
		if err != nil {
			t.Fatalf("load created job: %v", err)
		}
		if job.ResellerID != attacker {
			t.Fatalf("reseller_id is %s, want the caller %s: the body set the owner", job.ResellerID, attacker)
		}
		if job.CreatedBy != attacker {
			t.Fatalf("created_by is %s, want the caller %s", job.CreatedBy, attacker)
		}
	})

	t.Run("a plan another operator owns is refused", func(t *testing.T) {
		planID := uuid.New()
		if _, err := db.Exec(`INSERT INTO plans (id, name, created_by) VALUES ($1, $2, $3)`,
			planID, "cpmig-"+uuid.NewString()[:8], victim); err != nil {
			t.Fatalf("seed plan: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", planID) })

		rec := post(t, "/cpanel-migrations", attackerTok, map[string]any{
			"source_kind": "upload",
			"plan_id":     planID.String(),
		})
		if rec.Code != 403 {
			t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(rec.Body.Bytes()); code != "plan_not_assignable" {
			t.Fatalf("expected plan_not_assignable, got %q", code)
		}
	})

	t.Run("an import without a plan is refused", func(t *testing.T) {
		// A plan-less account has no limits, so a reseller import must name one.
		rec := post(t, "/cpanel-migrations", attackerTok, map[string]any{"source_kind": "upload"})
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(rec.Body.Bytes()); code != "plan_required" {
			t.Fatalf("expected plan_required, got %q", code)
		}
	})

	t.Run("a node outside the allocation is refused", func(t *testing.T) {
		allowed := seedAllocNode(t, db, "10.0.0.70")
		outside := seedAllocNode(t, db, "10.0.0.71")
		if _, err := db.Exec("UPDATE users SET allowed_node_ids = $1 WHERE id = $2",
			"{"+allowed.String()+"}", attacker); err != nil {
			t.Fatalf("set allocation: %v", err)
		}
		t.Cleanup(func() {
			_, _ = db.Exec("UPDATE users SET allowed_node_ids = '{}' WHERE id = $1", attacker)
		})

		rec := post(t, "/cpanel-migrations", attackerTok, map[string]any{
			"source_kind": "upload",
			"plan_id":     attackerPlan,
			"node_id":     outside.String(),
		})
		if rec.Code != 403 {
			t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(rec.Body.Bytes()); code != "node_not_allowed" {
			t.Fatalf("expected node_not_allowed, got %q", code)
		}

		// The same allocation must still admit the node it names, or the
		// check is refusing everything rather than the right thing.
		ok := post(t, "/cpanel-migrations", attackerTok, map[string]any{
			"source_kind": "upload",
			"plan_id":     attackerPlan,
			"node_id":     allowed.String(),
		})
		if ok.Code != 201 {
			t.Fatalf("allowed node: expected 201, got %d: %s", ok.Code, ok.Body.String())
		}
		createdJobID(t, ok)
	})

	// The fail-closed case -- a configured allocation that parses to no usable
	// node -- cannot be produced here: allowed_node_ids is a uuid[] column, so
	// every stored entry parses. It is pinned instead against the parser
	// itself, in TestNodeAllocationFailsClosedOnAnUnusableAllocation
	// (core/internal/models), which is the code this mount and the account
	// create path both call.

	t.Run("another operator's job is not readable or actionable", func(t *testing.T) {
		// Scoped by created_by, and answered as absent rather than forbidden:
		// a job id is not otherwise enumerable, so a 403 would be the only
		// way for a stranger to learn the job exists.
		victimJob := seedCpanelJob(t, db, victim,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseAwaitingReview, nil).String()

		cases := []struct{ name, method, path string }{
			{"get", "GET", "/cpanel-migrations/" + victimJob},
			{"plan", "GET", "/cpanel-migrations/" + victimJob + "/plan"},
			{"apply", "POST", "/cpanel-migrations/" + victimJob + "/apply"},
			{"cancel", "POST", "/cpanel-migrations/" + victimJob + "/cancel"},
			{"credentials", "GET", "/cpanel-migrations/" + victimJob + "/credentials"},
			{"delete", "DELETE", "/cpanel-migrations/" + victimJob},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				rec := send(t, c.method, c.path, attackerTok)
				if rec.Code != 404 {
					t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
				}
				if code := errorCode(rec.Body.Bytes()); code != "migration_not_found" {
					t.Fatalf("expected migration_not_found, got %q", code)
				}
			})
		}

		// The listing must not carry it either.
		rec := send(t, "GET", "/cpanel-migrations", attackerTok)
		if rec.Code != 200 {
			t.Fatalf("list: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if bytes.Contains(rec.Body.Bytes(), []byte(victimJob)) {
			t.Fatalf("another operator's job appeared in the listing: %s", rec.Body.String())
		}
	})

	t.Run("credentials are revealed exactly once", func(t *testing.T) {
		blob, err := json.Marshal([]map[string]string{
			{"kind": "account", "identity": "migrated", "password": "s3cret-account"},
			{"kind": "database", "identity": "migrated_wp", "password": "s3cret-database"},
		})
		if err != nil {
			t.Fatalf("encode credentials: %v", err)
		}
		id := seedCpanelJob(t, db, attacker,
			models.CpanelMigrationStatusSuccess, models.CpanelMigrationPhaseCompleted, blob).String()

		first := send(t, "GET", "/cpanel-migrations/"+id+"/credentials", attackerTok)
		if first.Code != 200 {
			t.Fatalf("first reveal: expected 200, got %d: %s", first.Code, first.Body.String())
		}
		if !bytes.Contains(first.Body.Bytes(), []byte("s3cret-database")) {
			t.Fatalf("first reveal did not carry the sealed credentials: %s", first.Body.String())
		}

		second := send(t, "GET", "/cpanel-migrations/"+id+"/credentials", attackerTok)
		if second.Code != 410 {
			t.Fatalf("second reveal: expected 410, got %d: %s", second.Code, second.Body.String())
		}
		if bytes.Contains(second.Body.Bytes(), []byte("s3cret-database")) {
			t.Fatalf("second reveal handed the credentials over again: %s", second.Body.String())
		}

		// The row must record the reveal and hold nothing further to hand out.
		var revealed sql.NullTime
		var remaining []byte
		if err := db.QueryRow(
			"SELECT credentials_revealed_at, credentials_enc FROM cpanel_migrations WHERE id = $1", id,
		).Scan(&revealed, &remaining); err != nil {
			t.Fatalf("read back the job: %v", err)
		}
		if !revealed.Valid {
			t.Fatal("credentials_revealed_at was not set by the reveal")
		}
		if remaining != nil {
			t.Fatalf("credentials_enc still holds %d bytes after the reveal", len(remaining))
		}
	})

	t.Run("foreign job error paths match a missing job", func(t *testing.T) {
		for _, state := range []struct{ status, phase string }{
			{models.CpanelMigrationStatusPending, models.CpanelMigrationPhaseValidating},
			{models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseApplying},
			{models.CpanelMigrationStatusFailed, models.CpanelMigrationPhaseApplying},
			{models.CpanelMigrationStatusCanceled, models.CpanelMigrationPhaseStaging},
			{models.CpanelMigrationStatusSuccess, models.CpanelMigrationPhaseCompleted},
		} {
			t.Run(state.status, func(t *testing.T) {
				id := seedCpanelJob(t, db, victim, state.status, state.phase, []byte("invalid credential payload"))
				_, err := db.Exec("UPDATE cpanel_migrations SET plan_json = $1 WHERE id = $2", `{"main_domain":"private.example"}`, id)
				require.NoError(t, err)
				for _, route := range []struct{ method, suffix string }{
					{"GET", ""}, {"GET", "/plan"}, {"POST", "/apply"},
					{"POST", "/cancel"}, {"GET", "/credentials"}, {"DELETE", ""},
				} {
					foreign := send(t, route.method, "/cpanel-migrations/"+id.String()+route.suffix, attackerTok)
					missing := send(t, route.method, "/cpanel-migrations/"+uuid.NewString()+route.suffix, attackerTok)
					require.Equal(t, 404, foreign.Code, route.suffix)
					require.Equal(t, missing.Code, foreign.Code)
					require.JSONEq(t, missing.Body.String(), foreign.Body.String())
				}
				unchanged, err := repo.NewCpanelMigrationRepo(db).FindByID(t.Context(), id)
				require.NoError(t, err)
				require.Equal(t, state.status, unchanged.Status)
				require.Equal(t, state.phase, unchanged.Phase)
				require.NotEmpty(t, unchanged.CredentialsEnc)
				require.Nil(t, unchanged.CredentialsRevealedAt)
			})
		}
	})

	t.Run("prepared credentials wait for provisioning and are consumed by one concurrent reader", func(t *testing.T) {
		accountID := seedAccount(t, db, attacker)
		blob := []byte(`[{"kind":"account","identity":"migrated","password":"prepared-password"}]`)
		id := seedCpanelJob(t, db, attacker,
			models.CpanelMigrationStatusRunning, models.CpanelMigrationPhaseApplying, blob)
		path := "/cpanel-migrations/" + id.String() + "/credentials"
		jobs := repo.NewCpanelMigrationRepo(db)
		before, err := jobs.FindByID(t.Context(), id)
		require.NoError(t, err)

		waiting := send(t, "GET", path, attackerTok)
		require.Equal(t, 409, waiting.Code, waiting.Body.String())
		require.Equal(t, "credentials_not_ready", errorCode(waiting.Body.Bytes()))
		require.Equal(t, "no-store", waiting.Header().Get("Cache-Control"))
		prepared, err := jobs.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, before.CredentialsEnc, prepared.CredentialsEnc)
		require.Nil(t, prepared.CredentialsRevealedAt)
		_, err = db.Exec("UPDATE cpanel_migrations SET account_id = $1 WHERE id = $2", accountID, id)
		require.NoError(t, err)

		start := make(chan struct{})
		responses := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() {
				<-start
				responses <- send(t, "GET", path, attackerTok)
			}()
		}
		close(start)
		codes := make([]int, 0, 2)
		for range 2 {
			rec := <-responses
			codes = append(codes, rec.Code)
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			if rec.Code == 200 {
				require.Contains(t, rec.Body.String(), "prepared-password")
			} else {
				require.Equal(t, "credentials_already_revealed", errorCode(rec.Body.Bytes()))
				require.NotContains(t, rec.Body.String(), "prepared-password")
			}
		}
		require.ElementsMatch(t, []int{200, 410}, codes)
		consumed, err := jobs.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Empty(t, consumed.CredentialsEnc)
		require.NotNil(t, consumed.CredentialsRevealedAt)
		replay := send(t, "GET", path, attackerTok)
		require.Equal(t, 410, replay.Code)
		require.NotContains(t, replay.Body.String(), "prepared-password")
	})
}
