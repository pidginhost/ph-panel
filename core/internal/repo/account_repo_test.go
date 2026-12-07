package repo_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountRepo_RedisQuota(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	ownerID := uuid.New()
	userID := uuid.New()
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "rq-o-"+uuid.NewString()[:8], "rq-o-"+uuid.NewString()[:8]+"@rq.test"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "rq-u-"+uuid.NewString()[:8], "rq-u-"+uuid.NewString()[:8]+"@rq.test"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()

	ar := repo.NewAccountRepo(db)
	acct := &models.Account{
		UserID:     userID,
		ResellerID: ownerID,
		NodeID:     &nodeID,
		MainDomain: "rq-" + uuid.NewString()[:8] + ".test",
		HomeDir:    "/home/rq",
		Status:     models.StatusActive,
	}
	if err := ar.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID) }()

	// --- OverrideRedisMaxMemoryMB round-trip ---
	got, err := ar.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find account: %v", err)
	}
	if got.OverrideRedisMaxMemoryMB != nil {
		t.Fatalf("expected nil override_redis_max_memory_mb, got %v", *got.OverrideRedisMaxMemoryMB)
	}
	if got.RedisUsedMB != 0 {
		t.Fatalf("expected redis_used_mb = 0, got %d", got.RedisUsedMB)
	}

	// Set override via Update
	mb := 256
	got.OverrideRedisMaxMemoryMB = &mb
	if err := ar.Update(t.Context(), got); err != nil {
		t.Fatalf("update account: %v", err)
	}
	got2, err := ar.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after update: %v", err)
	}
	if got2.OverrideRedisMaxMemoryMB == nil || *got2.OverrideRedisMaxMemoryMB != 256 {
		t.Fatalf("override_redis_max_memory_mb not persisted: %v", got2.OverrideRedisMaxMemoryMB)
	}

	// Clear override
	got2.OverrideRedisMaxMemoryMB = nil
	if err := ar.Update(t.Context(), got2); err != nil {
		t.Fatalf("clear update: %v", err)
	}
	got3, err := ar.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after clear: %v", err)
	}
	if got3.OverrideRedisMaxMemoryMB != nil {
		t.Fatalf("expected nil after clear, got %v", *got3.OverrideRedisMaxMemoryMB)
	}

	// --- UpdateRedisUsed ---
	if err := ar.UpdateRedisUsed(t.Context(), nodeID, acct.ID, 42); err != nil {
		t.Fatalf("UpdateRedisUsed: %v", err)
	}
	got4, err := ar.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after UpdateRedisUsed: %v", err)
	}
	if got4.RedisUsedMB != 42 {
		t.Fatalf("redis_used_mb: want 42, got %d", got4.RedisUsedMB)
	}
}

func TestAccountRepo_MemoryUsage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	ownerID := uuid.New()
	userID := uuid.New()
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "mem-o-"+uuid.NewString()[:8], "mem-o-"+uuid.NewString()[:8]+"@mem.test"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "mem-u-"+uuid.NewString()[:8], "mem-u-"+uuid.NewString()[:8]+"@mem.test"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()

	accounts := repo.NewAccountRepo(db)
	acct := &models.Account{
		UserID:     userID,
		ResellerID: ownerID,
		NodeID:     &nodeID,
		MainDomain: "mem-" + uuid.NewString()[:8] + ".test",
		HomeDir:    "/home/mem",
		Status:     models.StatusActive,
	}
	if err := accounts.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID) }()

	if err := accounts.UpdateMemoryUsage(t.Context(), nodeID, acct.ID, 256, 512); err != nil {
		t.Fatalf("write memory usage: %v", err)
	}
	got, err := accounts.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after memory update: %v", err)
	}
	if got.MemoryUsedMB != 256 || got.MemoryLimitMB != 512 {
		t.Fatalf("memory usage: want 256/512, got %d/%d", got.MemoryUsedMB, got.MemoryLimitMB)
	}

	if err := accounts.UpdateMemoryUsage(t.Context(), nodeID, acct.ID, 384, -1); err != nil {
		t.Fatalf("write used-only memory usage: %v", err)
	}
	got, err = accounts.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after used-only update: %v", err)
	}
	if got.MemoryUsedMB != 384 || got.MemoryLimitMB != 512 {
		t.Fatalf("used-only update: want 384/512, got %d/%d", got.MemoryUsedMB, got.MemoryLimitMB)
	}

	if err := accounts.UpdateMemoryUsage(t.Context(), nodeID, acct.ID, -1, 0); err != nil {
		t.Fatalf("write unlimited memory limit: %v", err)
	}
	got, err = accounts.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find after unlimited update: %v", err)
	}
	if got.MemoryUsedMB != 384 || got.MemoryLimitMB != 0 {
		t.Fatalf("limit-only update: want 384/0, got %d/%d", got.MemoryUsedMB, got.MemoryLimitMB)
	}
}

// The account-created event carries the model Create filled in, and the
// agent builds the tenant's runtime from it. It must hold the runtime the
// row stores, not an empty value the push layer has to guess.
func TestAccountRepo_CreateReturnsStoredRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	ownerID := uuid.New()
	userID := uuid.New()
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "rt-o-"+uuid.NewString()[:8], "rt-o-"+uuid.NewString()[:8]+"@example.com"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "rt-u-"+uuid.NewString()[:8], "rt-u-"+uuid.NewString()[:8]+"@example.com"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}()

	accounts := repo.NewAccountRepo(db)
	acct := &models.Account{
		UserID:     userID,
		ResellerID: ownerID,
		MainDomain: "rt-" + uuid.NewString()[:8] + ".example.com",
		HomeDir:    "/home/rt",
		Status:     models.StatusActive,
	}
	if err := accounts.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID) }()

	if acct.RuntimeName != "php" || acct.RuntimeVersion != "8.5" {
		t.Fatalf("created runtime = %q/%q, want php/8.5", acct.RuntimeName, acct.RuntimeVersion)
	}
	stored, err := accounts.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find account: %v", err)
	}
	if stored.RuntimeName != acct.RuntimeName || stored.RuntimeVersion != acct.RuntimeVersion {
		t.Fatalf("stored runtime = %s/%s, created model has %s/%s",
			stored.RuntimeName, stored.RuntimeVersion, acct.RuntimeName, acct.RuntimeVersion)
	}
}
