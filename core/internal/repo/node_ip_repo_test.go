package repo_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func nodeIPFixture(t *testing.T) (*sql.DB, uuid.UUID, *repo.NodeIPRepo) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	return db, nodeID, repo.NewNodeIPRepo(db)
}

func TestNodeIPRepoAddRefusesDuplicates(t *testing.T) {
	db, nodeID, ips := nodeIPFixture(t)
	ctx := t.Context()
	a, err := ips.Add(ctx, nodeID, "198.51.100.10", "mx1.example.com")
	require.NoError(t, err)
	assert.Equal(t, "198.51.100.10", a.Address)
	assert.Nil(t, a.AccountID)

	_, err = ips.Add(ctx, nodeID, "198.51.100.10", "")
	assert.ErrorIs(t, err, repo.ErrIPAddressExists)

	var nodeIP string
	require.NoError(t, db.QueryRow(`SELECT ip_address FROM nodes WHERE id=$1`, nodeID).Scan(&nodeIP))
	_, err = ips.Add(ctx, nodeID, nodeIP, "")
	assert.ErrorIs(t, err, repo.ErrIPAddressExists, "a node's own address is not a pool address")

	list, err := ips.List(ctx, nodeID)
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

func TestNodeIPRepoAllocationOrder(t *testing.T) {
	db, nodeID, ips := nodeIPFixture(t)
	ctx := t.Context()
	acct1, c1 := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(c1)
	acct2, c2 := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(c2)

	old, err := ips.Add(ctx, nodeID, "198.51.100.11", "")
	require.NoError(t, err)
	recent, err := ips.Add(ctx, nodeID, "198.51.100.12", "")
	require.NoError(t, err)
	fresh, err := ips.Add(ctx, nodeID, "198.51.100.13", "")
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE node_ip_addresses SET released_at=$2 WHERE id=$1`, old.ID, time.Now().Add(-48*time.Hour))
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE node_ip_addresses SET released_at=$2, last_account_id=$3 WHERE id=$1`, recent.ID, time.Now().Add(-time.Hour), acct2)
	require.NoError(t, err)

	got, err := ips.Allocate(ctx, nodeID, acct1, 4)
	require.NoError(t, err)
	assert.Equal(t, fresh.ID, got.ID, "a never-used address goes first")
	require.NoError(t, ips.Release(ctx, got.ID))

	got, err = ips.Allocate(ctx, nodeID, acct2, 4)
	require.NoError(t, err)
	assert.Equal(t, recent.ID, got.ID, "an account gets back the address it held last")

	acct3, c3 := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(c3)
	got, err = ips.Allocate(ctx, nodeID, acct3, 4)
	require.NoError(t, err)
	assert.Equal(t, old.ID, got.ID, "then the address released longest ago")

	got, err = ips.Allocate(ctx, nodeID, acct1, 4)
	require.NoError(t, err)
	assert.Equal(t, fresh.ID, got.ID)
	_, err = ips.Add(ctx, nodeID, "198.51.100.14", "")
	require.NoError(t, err)
	_, err = ips.Allocate(ctx, nodeID, acct1, 4)
	assert.Error(t, err, "an account holds one address per family")

	none, err := ips.Allocate(ctx, nodeID, acct1, 6)
	require.NoError(t, err)
	assert.Nil(t, none)
}

func TestNodeIPRepoConcurrentAllocationSkipsLockedRows(t *testing.T) {
	db, nodeID, ips := nodeIPFixture(t)
	ctx := t.Context()
	acct1, c1 := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(c1)
	acct2, c2 := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(c2)
	_, err := ips.Add(ctx, nodeID, "198.51.100.21", "")
	require.NoError(t, err)
	_, err = ips.Add(ctx, nodeID, "198.51.100.22", "")
	require.NoError(t, err)

	tx1, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx1.Rollback() //nolint:errcheck
	tx2, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx2.Rollback() //nolint:errcheck

	a1, err := repo.NewNodeIPRepo(tx1).Allocate(ctx, nodeID, acct1, 4)
	require.NoError(t, err)
	a2, err := repo.NewNodeIPRepo(tx2).Allocate(ctx, nodeID, acct2, 4)
	require.NoError(t, err)
	require.NotNil(t, a1)
	require.NotNil(t, a2, "the second transaction must not wait for or reuse the first one's row")
	assert.NotEqual(t, a1.ID, a2.ID)
	require.NoError(t, tx1.Commit())
	require.NoError(t, tx2.Commit())
}

func TestNodeIPRepoAccountDeleteReleasesAddress(t *testing.T) {
	db, nodeID, ips := nodeIPFixture(t)
	ctx := t.Context()
	acct, cleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(cleanup)
	a, err := ips.Add(ctx, nodeID, "198.51.100.31", "")
	require.NoError(t, err)
	_, err = ips.Allocate(ctx, nodeID, acct, 4)
	require.NoError(t, err)

	err = ips.Delete(ctx, nodeID, a.ID)
	assert.ErrorIs(t, err, repo.ErrIPAddressAssigned)

	_, err = db.Exec(`DELETE FROM accounts WHERE id=$1`, acct)
	require.NoError(t, err)
	list, err := ips.List(ctx, nodeID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Nil(t, list[0].AccountID)
	assert.NotNil(t, list[0].ReleasedAt, "the delete records the release")
	var last uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT last_account_id FROM node_ip_addresses WHERE id=$1`, a.ID).Scan(&last))
	assert.Equal(t, acct, last)

	require.NoError(t, ips.Delete(ctx, nodeID, a.ID))
	assert.ErrorIs(t, ips.Delete(ctx, nodeID, a.ID), repo.ErrIPAddressNotFound)
}

func TestNodeIPRepoHeldAddressBlocksNodeChange(t *testing.T) {
	db, nodeID, ips := nodeIPFixture(t)
	otherNode, cleanupOther := createTestNode(t, db)
	t.Cleanup(cleanupOther)
	ctx := t.Context()
	acct, cleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(cleanup)
	_, err := ips.Add(ctx, nodeID, "198.51.100.41", "")
	require.NoError(t, err)
	_, err = ips.Allocate(ctx, nodeID, acct, 4)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, acct, otherNode)
	require.NoError(t, err)
	assert.Error(t, tx.Commit(), "moving an account that still holds an address fails")
}

func TestNodeIPRepoRejectsNodeTakingPoolAddress(t *testing.T) {
	db, id, ips := nodeIPFixture(t)
	_, err := ips.Add(t.Context(), id, "198.51.100.51", "")
	require.NoError(t, err)
	nodes := repo.NewNodeRepo(db)
	n, err := nodes.FindByID(t.Context(), id)
	require.NoError(t, err)
	n.IPAddress = "198.51.100.51"
	require.ErrorIs(t, nodes.Update(t.Context(), n), repo.ErrIPAddressExists)
	require.ErrorIs(t, nodes.SetProviderVMID(t.Context(), id, "vm", n.IPAddress, ""), repo.ErrIPAddressExists)
	n.Name = "pool-" + uuid.NewString()[:8]
	n.Hostname = n.Name + ".example.com"
	require.ErrorIs(t, nodes.Create(t.Context(), n), repo.ErrIPAddressExists)
}
