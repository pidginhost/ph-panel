package repo_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// placedMailTenant is an account on a node (or on none when node is
// uuid.Nil) with one domain and one "info" mailbox.
type placedMailTenant struct {
	accountID uuid.UUID
	domainID  uuid.UUID
	domain    string
	mailbox   string
}

func seedPlacedMailTenant(t *testing.T, db *sql.DB, nodeID uuid.UUID, domain string) placedMailTenant {
	t.Helper()
	ctx := t.Context()
	suffix := uuid.NewString()[:8]
	ownerID, userID, accountID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "rh-o-"+suffix, "rh-o-"+suffix+"@home.test")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "rh-u-"+suffix, "rh-u-"+suffix+"@home.test")
	require.NoError(t, err)
	node := uuid.NullUUID{UUID: nodeID, Valid: nodeID != uuid.Nil}
	_, err = db.ExecContext(ctx, `INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, $4, 'active', $5)`, accountID, userID, ownerID, node, domain)
	require.NoError(t, err)
	var domainID uuid.UUID
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO domains (account_id, name, type, document_root, status)
		VALUES ($1, $2, 'main', 'public_html', 'active') RETURNING id`, accountID, domain).Scan(&domainID))
	_, err = db.ExecContext(ctx, `INSERT INTO email_accounts (account_id, domain_id, local_part, password_hash, quota_mb, status)
		VALUES ($1, $2, 'info', 'x', 250, 'active')`, accountID, domainID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})
	return placedMailTenant{accountID: accountID, domainID: domainID, domain: domain, mailbox: "info@" + domain}
}

func TestAccountRepoAccountHomeClassifiesPlacement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanupHome := createTestNode(t, db)
	t.Cleanup(cleanupHome)
	other, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)

	placed := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")
	unplaced := seedPlacedMailTenant(t, db, uuid.Nil, "rh-"+uuid.NewString()[:8]+".test")
	deleted := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")
	_, err := db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, deleted.accountID)
	require.NoError(t, err)

	accounts := repo.NewAccountRepo(db)
	for _, tc := range []struct {
		name    string
		node    uuid.UUID
		account uuid.UUID
		want    models.ResourceHome
	}{
		{"homed on reporter", home, placed.accountID, models.ResourceOnNode},
		{"homed elsewhere", other, placed.accountID, models.ResourceOnOtherNode},
		{"not placed", home, unplaced.accountID, models.ResourceOnOtherNode},
		{"deleted", home, deleted.accountID, models.ResourceUnknown},
		{"missing", home, uuid.New(), models.ResourceUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := accounts.AccountHome(t.Context(), tc.node, tc.account)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The usage writers carry the node in the WHERE clause, so a figure
// cannot land on an account that moved off the reporting node between
// the placement check and the write.
func TestAccountRepoUsageWritesAreScopedToTheNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanupHome := createTestNode(t, db)
	t.Cleanup(cleanupHome)
	other, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	tenant := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")

	accounts := repo.NewAccountRepo(db)
	ctx := t.Context()
	for name, write := range map[string]func(node uuid.UUID) error{
		"disk":      func(n uuid.UUID) error { return accounts.UpdateDiskUsed(ctx, n, tenant.accountID, 7) },
		"bandwidth": func(n uuid.UUID) error { return accounts.UpdateBandwidthUsed(ctx, n, tenant.accountID, 7) },
		"redis":     func(n uuid.UUID) error { return accounts.UpdateRedisUsed(ctx, n, tenant.accountID, 7) },
		"runtime":   func(n uuid.UUID) error { return accounts.UpdateRuntimeUsage(ctx, n, tenant.accountID, 7, 7, 7) },
		"memory":    func(n uuid.UUID) error { return accounts.UpdateMemoryUsage(ctx, n, tenant.accountID, 7, 7) },
	} {
		assert.ErrorIs(t, write(other), sql.ErrNoRows, "%s: write from another node must match no row", name)
	}

	var disk, bandwidth, redis, memUsed, memLimit int64
	var cpu float64
	var procs, errs int
	scan := func() {
		t.Helper()
		require.NoError(t, db.QueryRowContext(ctx, `SELECT disk_used_mb, bandwidth_used_mb, redis_used_mb,
			cpu_pct_5min, concurrent_procs, error_count_5min, memory_used_mb, memory_limit_mb
			FROM accounts WHERE id = $1`, tenant.accountID).
			Scan(&disk, &bandwidth, &redis, &cpu, &procs, &errs, &memUsed, &memLimit))
	}
	scan()
	assert.Equal(t, []int64{0, 0, 0, 0, 0}, []int64{disk, bandwidth, redis, memUsed, memLimit})
	assert.Zero(t, cpu)
	assert.Zero(t, procs)
	assert.Zero(t, errs)

	require.NoError(t, accounts.UpdateDiskUsed(ctx, home, tenant.accountID, 7))
	require.NoError(t, accounts.UpdateBandwidthUsed(ctx, home, tenant.accountID, 7))
	require.NoError(t, accounts.UpdateRedisUsed(ctx, home, tenant.accountID, 7))
	require.NoError(t, accounts.UpdateRuntimeUsage(ctx, home, tenant.accountID, 7, 7, 7))
	require.NoError(t, accounts.UpdateMemoryUsage(ctx, home, tenant.accountID, 7, 7))
	scan()
	assert.Equal(t, []int64{7, 7, 7, 7, 7}, []int64{disk, bandwidth, redis, memUsed, memLimit})
	assert.InDelta(t, 7.0, cpu, 0.0001)
	assert.Equal(t, 7, procs)
	assert.Equal(t, 7, errs)
}

func TestDomainRepoSSLStatusIsScopedToTheNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanupHome := createTestNode(t, db)
	t.Cleanup(cleanupHome)
	other, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	tenant := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")

	domains := repo.NewDomainRepo(db)
	ctx := t.Context()

	got, err := domains.DomainHome(ctx, home, tenant.domain)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceOnNode, got)
	got, err = domains.DomainHome(ctx, other, tenant.domain)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceOnOtherNode, got)
	got, err = domains.DomainHome(ctx, home, "missing-"+tenant.domain)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceUnknown, got)

	expires := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, domains.UpdateSSLStatus(ctx, other, tenant.domain, expires, "forged", "sha256:forged"))
	var issuer, fingerprint string
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT ssl_issuer, ssl_fingerprint FROM domains WHERE id = $1`, tenant.domainID).Scan(&issuer, &fingerprint))
	assert.Empty(t, issuer, "another node must not overwrite the SSL status")
	assert.Empty(t, fingerprint)

	require.NoError(t, domains.UpdateSSLStatus(ctx, home, tenant.domain, expires, "CA", "sha256:ok"))
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT ssl_issuer, ssl_fingerprint FROM domains WHERE id = $1`, tenant.domainID).Scan(&issuer, &fingerprint))
	assert.Equal(t, "CA", issuer)
	assert.Equal(t, "sha256:ok", fingerprint)
}

// A soft-deleted domain keeps its name and its mailboxes. When the name
// is re-added on another node, the address must resolve to the live
// mailbox only, and the old tenant's node must not reach either row.
func TestEmailAccountRepoMailboxUsageIsScopedToTheNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	oldNode, cleanupOld := createTestNode(t, db)
	t.Cleanup(cleanupOld)
	newNode, cleanupNew := createTestNode(t, db)
	t.Cleanup(cleanupNew)

	name := "rh-" + uuid.NewString()[:8] + ".test"
	previous := seedPlacedMailTenant(t, db, oldNode, name)
	_, err := db.Exec(`UPDATE domains SET status = 'deleted' WHERE id = $1`, previous.domainID)
	require.NoError(t, err)
	current := seedPlacedMailTenant(t, db, newNode, name)

	emails := repo.NewEmailAccountRepo(db)
	ctx := t.Context()

	got, err := emails.MailboxHome(ctx, newNode, current.mailbox)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceOnNode, got)
	got, err = emails.MailboxHome(ctx, oldNode, current.mailbox)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceOnOtherNode, got)
	got, err = emails.MailboxHome(ctx, newNode, "nobody@"+name)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceUnknown, got)
	got, err = emails.MailboxHome(ctx, newNode, "not-an-address")
	require.NoError(t, err, "a malformed address names no mailbox; it is not a lookup failure")
	assert.Equal(t, models.ResourceUnknown, got)

	usedMB := func(accountID uuid.UUID) int {
		t.Helper()
		var used int
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT used_mb FROM email_accounts WHERE account_id = $1`, accountID).Scan(&used))
		return used
	}

	require.NoError(t, emails.UpdateUsageOnNode(ctx, oldNode, current.mailbox, 99))
	assert.Zero(t, usedMB(current.accountID), "the old tenant's node must not write the live mailbox")
	assert.Zero(t, usedMB(previous.accountID), "a mailbox under a deleted domain is not live")

	require.NoError(t, emails.UpdateUsageOnNode(ctx, newNode, current.mailbox, 12))
	assert.Equal(t, 12, usedMB(current.accountID))
	assert.Zero(t, usedMB(previous.accountID))
}

// A plain UPDATE ... FROM reads the account's old placement while a
// migration is uncommitted. Waiting for the child row alone must not let
// that stale placement authorize a write after the migration commits.
func TestResourceUsageRechecksConcurrentPlacementChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanupHome := createTestNode(t, db)
	t.Cleanup(cleanupHome)
	other, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)

	for _, resource := range []string{"domain", "mailbox", "deleted mailbox domain"} {
		t.Run(resource, func(t *testing.T) {
			tenant := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")
			tx, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var blocker int
			require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&blocker))
			if resource == "deleted mailbox domain" {
				_, err = tx.Exec(`UPDATE domains SET status='deleted' WHERE id=$1`, tenant.domainID)
			} else {
				_, err = tx.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, tenant.accountID, other)
			}
			require.NoError(t, err)
			if resource == "domain" {
				_, err = tx.Exec(`SELECT id FROM domains WHERE id=$1 FOR UPDATE`, tenant.domainID)
			} else {
				_, err = tx.Exec(`SELECT id FROM email_accounts WHERE domain_id=$1 FOR UPDATE`, tenant.domainID)
			}
			require.NoError(t, err)

			done := make(chan error, 1)
			go func() {
				if resource == "domain" {
					done <- repo.NewDomainRepo(db).UpdateSSLStatus(t.Context(), home, tenant.domain, time.Now(), "stale", "stale")
				} else {
					done <- repo.NewEmailAccountRepo(db).UpdateUsageOnNode(t.Context(), home, tenant.mailbox, 99)
				}
			}()
			require.Eventually(t, func() bool {
				var blocked bool
				err := db.QueryRow(`SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond, "usage write must overlap the migration")
			require.NoError(t, tx.Commit())
			require.NoError(t, <-done)
			var issuer string
			var used int
			require.NoError(t, db.QueryRow(`SELECT ssl_issuer FROM domains WHERE id=$1`, tenant.domainID).Scan(&issuer))
			require.NoError(t, db.QueryRow(`SELECT used_mb FROM email_accounts WHERE domain_id=$1`, tenant.domainID).Scan(&used))
			assert.Empty(t, issuer, "the old node cannot update a domain after its account moves")
			assert.Zero(t, used, "the old node cannot update a moved or deleted mailbox")
		})
	}
}

func TestResourceHomesExcludeDeletedAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	node, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenant := seedPlacedMailTenant(t, db, node, "rh-"+uuid.NewString()[:8]+".test")
	_, err := db.Exec(`UPDATE accounts SET status='deleted' WHERE id=$1`, tenant.accountID)
	require.NoError(t, err)
	domains, mailboxes := repo.NewDomainRepo(db), repo.NewEmailAccountRepo(db)
	home, err := domains.DomainHome(t.Context(), node, tenant.domain)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceUnknown, home)
	home, err = mailboxes.MailboxHome(t.Context(), node, tenant.mailbox)
	require.NoError(t, err)
	assert.Equal(t, models.ResourceUnknown, home)
	require.NoError(t, domains.UpdateSSLStatus(t.Context(), node, tenant.domain, time.Now(), "stale", "stale"))
	require.NoError(t, mailboxes.UpdateUsageOnNode(t.Context(), node, tenant.mailbox, 99))
	var issuer string
	var used int
	require.NoError(t, db.QueryRow(`SELECT ssl_issuer FROM domains WHERE id=$1`, tenant.domainID).Scan(&issuer))
	require.NoError(t, db.QueryRow(`SELECT used_mb FROM email_accounts WHERE domain_id=$1`, tenant.domainID).Scan(&used))
	assert.Empty(t, issuer)
	assert.Zero(t, used)
}

func TestCountUpdatedOnNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanupHome := createTestNode(t, db)
	t.Cleanup(cleanupHome)
	other, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	tenant := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")

	emails := repo.NewEmailAccountRepo(db)
	since := time.Now().Add(-time.Minute)
	// Keep the same cutoff before and after the write, so creation alone
	// cannot satisfy the assertion that a usage update refreshes the row.
	_, err := db.ExecContext(t.Context(), `UPDATE email_accounts SET updated_at=$2 WHERE account_id=$1`,
		tenant.accountID, since.Add(-time.Minute))
	require.NoError(t, err)
	n, err := emails.CountUpdatedOnNode(t.Context(), home, since)
	require.NoError(t, err)
	assert.Zero(t, n, "old row activity must not count")

	// A zero-usage report still refreshes the row even if usage is unchanged.
	require.NoError(t, emails.UpdateUsageOnNode(t.Context(), home, tenant.mailbox, 0))
	n, err = emails.CountUpdatedOnNode(t.Context(), home, since)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = emails.CountUpdatedOnNode(t.Context(), other, since)
	require.NoError(t, err)
	assert.Zero(t, n, "mailboxes on another node do not count")
}

func TestCountUpdatedOnNodeExcludesRemovedResources(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	for _, tc := range []struct {
		name  string
		query string
	}{
		{"deleted domain", `UPDATE domains SET status='deleted' WHERE account_id=$1`},
		{"deleted mailbox", `UPDATE email_accounts SET status='deleted' WHERE account_id=$1`},
		{"deleted account", `UPDATE accounts SET status='deleted' WHERE id=$1`},
		{"unplaced account", `UPDATE accounts SET node_id=NULL WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant := seedPlacedMailTenant(t, db, home, "rh-"+uuid.NewString()[:8]+".test")
			emails := repo.NewEmailAccountRepo(db)
			since := time.Now().Add(-time.Minute)
			n, err := emails.CountUpdatedOnNode(t.Context(), home, since)
			require.NoError(t, err)
			require.Equal(t, 1, n, "the live mailbox must count before removal")

			_, err = db.ExecContext(t.Context(), tc.query, tenant.accountID)
			require.NoError(t, err)
			n, err = emails.CountUpdatedOnNode(t.Context(), home, since)
			require.NoError(t, err)
			assert.Zero(t, n, "removed resources must not provide mailbox activity evidence")
		})
	}
}
