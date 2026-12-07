package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestRuntimeMigration_MovesPinnedAccountsAndEmitsEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	suffix := uuid.NewString()[:8]
	sourceID := seedRuntimeRow(t, db, "php", "mig"+suffix, nil)
	nodeID := seedRuntimeNode(t, db, "runtime-migrate-"+suffix, []string{"edge"})
	accountA := seedRuntimeAccount(t, db, ownerID, nodeID, "mig-a-"+suffix, "php", "mig"+suffix)
	accountB := seedRuntimeAccount(t, db, ownerID, nodeID, "mig-b-"+suffix, "php", "mig"+suffix)

	var emitted []uuid.UUID
	events.On(service.EventAccountUpdated, func(_ctx context.Context, e service.Event) {
		emitted = append(emitted, e.AccountID)
		if e.Account == nil {
			t.Errorf("EventAccountUpdated missing account payload")
			return
		}
		if e.Account.RuntimeName != "php" || e.Account.RuntimeVersion != "8.4" {
			t.Errorf("event runtime = %s/%s, want php/8.4", e.Account.RuntimeName, e.Account.RuntimeVersion)
		}
	})

	body := bytes.NewBufferString(`{"target_name":"php","target_version":"8.4","mode":"all"}`)
	req := httptest.NewRequest("POST", "/runtimes/"+sourceID.String()+"/migrate", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data struct {
			Matched  int `json:"matched"`
			Migrated int `json:"migrated"`
			Accounts []struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.Matched != 2 || resp.Data.Migrated != 2 {
		t.Fatalf("migration counts = matched %d migrated %d, want 2/2", resp.Data.Matched, resp.Data.Migrated)
	}
	if len(resp.Data.Accounts) != 2 {
		t.Fatalf("response accounts = %d, want 2", len(resp.Data.Accounts))
	}

	accounts := repo.NewAccountRepo(db)
	for _, id := range []uuid.UUID{accountA, accountB} {
		acct, err := accounts.FindByID(t.Context(), id)
		if err != nil {
			t.Fatalf("load migrated account %s: %v", id, err)
		}
		if acct.RuntimeName != "php" || acct.RuntimeVersion != "8.4" {
			t.Fatalf("account %s runtime = %s/%s, want php/8.4", id, acct.RuntimeName, acct.RuntimeVersion)
		}
	}
	if len(emitted) != 2 {
		t.Fatalf("EventAccountUpdated count = %d, want 2", len(emitted))
	}
}

// TestRuntimeMigration_EmitsFullCommittedAccount pins that the account
// update pushed after a runtime migration carries the whole stored account.
// The push rebuilds the tenant's limits and spam policy from it, so a missing
// Redis override or spam setting reset them on the agent.
func TestRuntimeMigration_EmitsFullCommittedAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	suffix := uuid.NewString()[:8]
	sourceID := seedRuntimeRow(t, db, "php", "full"+suffix, nil)
	nodeID := seedRuntimeNode(t, db, "runtime-full-"+suffix, []string{"edge"})
	accountID := seedRuntimeAccount(t, db, ownerID, nodeID, "full-"+suffix, "php", "full"+suffix)
	if _, err := db.Exec(`UPDATE accounts SET override_redis_max_memory_mb = 64, spam_filter_mode = 'strict',
		spam_subject_prefix = '[JUNK]', status = 'suspended', suspension_reason = 'bandwidth' WHERE id = $1`, accountID); err != nil {
		t.Fatalf("set account fields: %v", err)
	}

	var pushed *models.Account
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		if e.AccountID == accountID {
			pushed = e.Account
		}
	})

	body := bytes.NewBufferString(`{"target_name":"php","target_version":"8.4","mode":"all"}`)
	req := httptest.NewRequest("POST", "/runtimes/"+sourceID.String()+"/migrate", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	stored, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil || stored == nil {
		t.Fatalf("load account: %v", err)
	}
	if pushed == nil {
		t.Fatal("no EventAccountUpdated for the migrated account")
	}
	if pushed.OverrideRedisMaxMemoryMB == nil || *pushed.OverrideRedisMaxMemoryMB != 64 {
		t.Errorf("pushed redis override = %v, want 64", pushed.OverrideRedisMaxMemoryMB)
	}
	if pushed.SpamFilterMode != "strict" || pushed.SpamSubjectPrefix != "[JUNK]" {
		t.Errorf("pushed spam policy = %q %q, want strict [JUNK]", pushed.SpamFilterMode, pushed.SpamSubjectPrefix)
	}
	if pushed.SuspensionReason != "bandwidth" {
		t.Errorf("pushed suspension reason = %q, want bandwidth", pushed.SuspensionReason)
	}
	// The migration's own write moves updated_at, so an account read before
	// it carries the older value.
	if !pushed.UpdatedAt.Equal(stored.UpdatedAt) || pushed.RuntimeVersion != "8.4" {
		t.Errorf("pushed account is not the committed row: updated_at %v runtime %s, stored %v",
			pushed.UpdatedAt, pushed.RuntimeVersion, stored.UpdatedAt)
	}
}

func TestRuntimeMigration_EmitsWithoutPostCommitReads(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	var handler *admin.Handler
	router, db, ownerID, events, audit := setupTestRouterWith(t, func(h *admin.Handler) {
		handler = h
	})
	t.Cleanup(audit.Flush)
	suffix := uuid.NewString()[:8]
	sourceID := seedRuntimeRow(t, db, "php", "read"+suffix, nil)
	nodeID := seedRuntimeNode(t, db, "runtime-read-"+suffix, []string{})
	accountID := seedRuntimeAccount(t, db, ownerID, nodeID, "read-"+suffix, "php", "read"+suffix)
	accountDB := &runtimeMigrationAccountDB{DBTX: db, rejectReads: true}
	handler.WithAccountDB(accountDB)

	var pushed []models.Account
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		if assert.NotNil(t, e.Account) {
			pushed = append(pushed, *e.Account)
		}
	})
	req := httptest.NewRequest("POST", "/runtimes/"+sourceID.String()+"/migrate",
		bytes.NewBufferString(`{"target_name":"php","target_version":"8.4"}`))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Len(t, pushed, 1, "a failed reload must not drop a committed account's event")
	stored, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, *stored, pushed[0])
	assert.Equal(t, "8.4", pushed[0].RuntimeVersion)
}

func TestRuntimeMigration_EmitsOnlyUpdatedAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	var handler *admin.Handler
	router, db, ownerID, events, audit := setupTestRouterWith(t, func(h *admin.Handler) {
		handler = h
	})
	t.Cleanup(audit.Flush)
	suffix := uuid.NewString()[:8]
	sourceVersion := "skip" + suffix
	sourceID := seedRuntimeRow(t, db, "php", sourceVersion, nil)
	nodeID := seedRuntimeNode(t, db, "runtime-skip-"+suffix, []string{})
	keptID := seedRuntimeAccount(t, db, ownerID, nodeID, "kept-"+suffix, "php", sourceVersion)
	deletedID := seedRuntimeAccount(t, db, ownerID, nodeID, "gone-"+suffix, "php", sourceVersion)
	handler.WithAccountDB(&runtimeMigrationAccountDB{DBTX: db, beforeWrite: func() {
		_, err := db.ExecContext(t.Context(), `UPDATE accounts SET status='deleted' WHERE id=$1`, deletedID)
		require.NoError(t, err)
	}})

	var emitted []uuid.UUID
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		emitted = append(emitted, e.AccountID)
	})
	req := httptest.NewRequest("POST", "/runtimes/"+sourceID.String()+"/migrate",
		bytes.NewBufferString(`{"target_name":"php","target_version":"8.4"}`))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 200, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Matched  int `json:"matched"`
			Migrated int `json:"migrated"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, 2, resp.Data.Matched)
	assert.Equal(t, 1, resp.Data.Migrated)
	assert.Equal(t, []uuid.UUID{keptID}, emitted)
	deleted, err := repo.NewAccountRepo(db).FindByID(t.Context(), deletedID)
	require.NoError(t, err)
	require.NotNil(t, deleted)
	assert.Equal(t, sourceVersion, deleted.RuntimeVersion)
}

// The DBTX seam can fail reloads or interleave a deletion after selection
// without timing a second connection against the handler.
type runtimeMigrationAccountDB struct {
	repo.DBTX
	rejectReads bool
	beforeWrite func()
}

func (db *runtimeMigrationAccountDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if db.beforeWrite != nil {
		db.beforeWrite()
		db.beforeWrite = nil
	}
	return db.DBTX.ExecContext(ctx, query, args...)
}

func (db *runtimeMigrationAccountDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if db.beforeWrite != nil {
		db.beforeWrite()
		db.beforeWrite = nil
	}
	return db.DBTX.QueryContext(ctx, query, args...)
}

func (db *runtimeMigrationAccountDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if db.rejectReads {
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return db.DBTX.QueryRowContext(failed, query, args...)
	}
	return db.DBTX.QueryRowContext(ctx, query, args...)
}

func seedRuntimeRow(t *testing.T, db *sql.DB, name, version string, scope []string) uuid.UUID {
	t.Helper()
	// scope is NOT NULL; a nil slice would insert SQL NULL (the column
	// default only applies when the column is omitted, not when an
	// explicit NULL is passed).
	if scope == nil {
		scope = []string{}
	}
	var id uuid.UUID
	err := db.QueryRowContext(t.Context(),
		`INSERT INTO runtimes (name, version, socket_type, health_check, scope)
		 VALUES ($1, $2, 'unix', '{"type":"socket_connect","timeout":"5s"}'::jsonb, $3)
		 RETURNING id`,
		name, version, pq.StringArray(scope),
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed runtime: %v", err)
	}
	// The runtime catalog is installation-wide: a row left behind turns up in
	// every other suite's view of the available versions.
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM runtimes WHERE id = $1`, id); err != nil {
			t.Errorf("clean up runtime %s: %v", id, err)
		}
	})
	return id
}

func seedRuntimeNode(t *testing.T, db *sql.DB, name string, labels []string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := db.QueryRowContext(t.Context(),
		`INSERT INTO nodes (name, hostname, ip_address, labels)
		 VALUES ($1, $2, '127.0.0.1', $3)
		 RETURNING id`,
		name, name+".test.local", pq.StringArray(labels),
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed node: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM nodes WHERE id = $1`, id); err != nil {
			t.Errorf("clean up node %s: %v", id, err)
		}
	})
	return id
}

func seedRuntimeAccount(t *testing.T, db *sql.DB, ownerID, nodeID uuid.UUID, username, runtimeName, runtimeVersion string) uuid.UUID {
	t.Helper()
	var userID uuid.UUID
	err := db.QueryRowContext(t.Context(),
		`INSERT INTO users (email, username, password_hash, role, parent_id, display_name, status)
		 VALUES ($1, $2, 'test-hash', 'account', $3, $2, 'active')
		 RETURNING id`,
		fmt.Sprintf("%s@test.local", username), username, ownerID,
	).Scan(&userID)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}

	var accountID uuid.UUID
	err = db.QueryRowContext(t.Context(),
		`INSERT INTO accounts (user_id, reseller_id, node_id, main_domain, home_dir, status, runtime_name, runtime_version)
		 VALUES ($1, $2, $3, $4, $5, 'active', $6, $7)
		 RETURNING id`,
		userID, ownerID, nodeID, username+".test.local", "/home/"+username, runtimeName, runtimeVersion,
	).Scan(&accountID)
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID); err != nil {
			t.Errorf("clean up account %s: %v", accountID, err)
		}
		if _, err := db.Exec(`DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("clean up user %s: %v", userID, err)
		}
	})
	return accountID
}

// A migration target the account's node does not report installed blocks
// the migration instead of taking the account's site down.
func TestRuntimeMigration_BlocksNodesWithoutTargetRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	suffix := uuid.NewString()[:8]
	sourceID := seedRuntimeRow(t, db, "php", "mig"+suffix, nil)
	nodeID := seedRuntimeNode(t, db, "runtime-installed-"+suffix, []string{})
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, Capabilities: []string{"runtime-php-8_5"},
	}); err != nil {
		t.Fatalf("seed node health: %v", err)
	}
	accountID := seedRuntimeAccount(t, db, ownerID, nodeID, "mig-i-"+suffix, "php", "mig"+suffix)

	body := bytes.NewBufferString(`{"target_name":"php","target_version":"8.4","mode":"all"}`)
	req := httptest.NewRequest("POST", "/runtimes/"+sourceID.String()+"/migrate", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 409 {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Error string `json:"error"`
		Data  struct {
			Blocked []struct {
				ID          string `json:"id"`
				BlockReason string `json:"block_reason"`
			} `json:"blocked"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Error != "runtime_migration_blocked" {
		t.Fatalf("error = %q, want runtime_migration_blocked", resp.Error)
	}
	if len(resp.Data.Blocked) != 1 || resp.Data.Blocked[0].ID != accountID.String() ||
		resp.Data.Blocked[0].BlockReason != "target_runtime_not_installed_on_node" {
		t.Fatalf("blocked = %+v, want the account with target_runtime_not_installed_on_node", resp.Data.Blocked)
	}
	acct, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if acct.RuntimeVersion != "mig"+suffix {
		t.Fatalf("blocked account runtime changed to %s", acct.RuntimeVersion)
	}
}
