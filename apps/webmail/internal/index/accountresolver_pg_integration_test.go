//go:build integration

package index

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// TestPGAccountResolver_PrefersLiveMailboxOverDeletedNamesake covers a
// mailbox deleted and then created again under the same address: both rows
// exist, and events for the address must resolve to the live one rather
// than being dropped because the deleted row was read first.
func TestPGAccountResolver_PrefersLiveMailboxOverDeletedNamesake(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	nodeID, userID, tenantID, domainID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	deletedID, liveID := uuid.New(), uuid.New()
	domain := "resolver-" + suffix + ".example.com"

	t.Cleanup(func() {
		for _, q := range []struct {
			sql string
			arg uuid.UUID
		}{
			{`DELETE FROM email_accounts WHERE domain_id=$1`, domainID},
			{`DELETE FROM domains WHERE id=$1`, domainID},
			{`DELETE FROM accounts WHERE id=$1`, tenantID},
			{`DELETE FROM users WHERE id=$1`, userID},
			{`DELETE FROM nodes WHERE id=$1`, nodeID},
		} {
			if _, err := pool.Exec(ctx, q.sql, q.arg); err != nil {
				t.Errorf("cleanup %q: %v", q.sql, err)
			}
		}
	})

	mustExec(t, pool, `INSERT INTO nodes (id, name, hostname) VALUES ($1, $2, $2)`, nodeID, "resolver-"+suffix)
	mustExec(t, pool, `INSERT INTO users (id, email, username, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "resolver-"+suffix+"@example.com", "resolver-"+suffix)
	mustExec(t, pool, `INSERT INTO accounts (id, user_id, reseller_id, node_id) VALUES ($1, $2, $2, $3)`, tenantID, userID, nodeID)
	mustExec(t, pool, `INSERT INTO domains (id, account_id, name) VALUES ($1, $2, $3)`, domainID, tenantID, domain)
	mustExec(t, pool, `INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash)
		VALUES ($1, $2, $3, 'alice', 'x')`, deletedID, tenantID, domainID)
	mustExec(t, pool, `UPDATE email_accounts SET status='deleted' WHERE id=$1`, deletedID)
	mustExec(t, pool, `INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash)
		VALUES ($1, $2, $3, 'alice', 'x')`, liveID, tenantID, domainID)

	resolver, err := NewPGAccountResolver(pool)
	require.NoError(t, err)
	got, err := resolver.ResolveByMailbox(ctx, "alice@"+domain)
	require.NoError(t, err)
	require.Equal(t, liveID, got.AccountID)
	require.Equal(t, nodeID, got.NodeID)
	require.Equal(t, tenantID.String(), got.TenantID)
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
