package service

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedGuardStage records an unfinished stage job in phase with candidates.
func seedGuardStage(t *testing.T, db *sql.DB, phase string, candidates ...uuid.UUID) {
	t.Helper()
	clearStages(t, db)
	entries := `[{"name":"ns9.example.com","node_id":"` + candidates[0].String() + `"}]`
	cancel := "NULL"
	if phase == models.NSStagePhaseCanceling {
		cancel = "NOW()"
	}
	_, err := db.Exec(`INSERT INTO dns_ns_stage_jobs (base_revision, entries, candidates, phase, cancel_requested_at)
		VALUES (1, $1, $2, $3, `+cancel+`)`, entries, pq.Array(candidates), phase)
	require.NoError(t, err)
}

func guardActive(t *testing.T, db *sql.DB) (bool, error) {
	t.Helper()
	tx := mustTx(t, db)
	defer tx.Rollback() //nolint:errcheck
	return (&DNSClusterGuard{}).Active(t.Context(), tx)
}

func TestClusterGuardActive(t *testing.T) {
	db := clusterTestDB(t)
	clearStages(t, db)
	a := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.71"})
	b := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.72"})

	t.Run("unset fleet", func(t *testing.T) {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
		useClusterFleet(t, db, 1, a)
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
		active, err := guardActive(t, db)
		require.NoError(t, err)
		assert.False(t, active)
	})
	t.Run("one publisher", func(t *testing.T) {
		useClusterFleet(t, db, 1, a)
		active, err := guardActive(t, db)
		require.NoError(t, err)
		assert.False(t, active)
	})
	t.Run("two publishers", func(t *testing.T) {
		useClusterFleet(t, db, 1, a, b)
		active, err := guardActive(t, db)
		require.NoError(t, err)
		assert.True(t, active)
	})
	t.Run("one publisher and a staging candidate", func(t *testing.T) {
		useClusterFleet(t, db, 1, a)
		seedGuardStage(t, db, models.NSStagePhaseStaging, b)
		active, err := guardActive(t, db)
		require.NoError(t, err)
		assert.True(t, active)
	})
	t.Run("one publisher and a canceling candidate still cleaning up", func(t *testing.T) {
		useClusterFleet(t, db, 1, a)
		seedGuardStage(t, db, models.NSStagePhaseCanceling, b)
		active, err := guardActive(t, db)
		require.NoError(t, err)
		assert.True(t, active)
	})
	t.Run("read failure denies", func(t *testing.T) {
		useClusterFleet(t, db, 1, a)
		tx := mustTx(t, db)
		require.NoError(t, tx.Rollback())
		_, err := (&DNSClusterGuard{}).Active(t.Context(), tx)
		require.Error(t, err)
	})
}

// nodeEdit returns a copy of n changed by edit.
func nodeEdit(n *models.Node, edit func(*models.Node)) *models.Node {
	c := *n
	edit(&c)
	return &c
}

func checkNodeChange(t *testing.T, db *sql.DB, id uuid.UUID, edit func(*models.Node)) error {
	t.Helper()
	before, err := repo.NewNodeRepo(db).FindByID(t.Context(), id)
	require.NoError(t, err)
	tx := mustTx(t, db)
	defer tx.Rollback() //nolint:errcheck
	return (&DNSClusterGuard{}).CheckNodeChange(t.Context(), tx, before, nodeEdit(before, edit))
}

func TestClusterGuardProtectedNodeEdits(t *testing.T) {
	db := clusterTestDB(t)
	clearStages(t, db)
	p1 := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.73"})
	p2 := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.74"})
	hosting := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.75"})
	spare := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.76"})
	cand := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.77"})
	seedClusterZone(t, db, hosting, uniqueZoneName("guard"), "active")
	useClusterFleet(t, db, 1, p1, p2)

	protected := map[string]func(*models.Node){
		"ipv4":         func(n *models.Node) { n.IPAddress = "198.51.100.99" },
		"ipv4 removed": func(n *models.Node) { n.IPAddress = "" },
		"ipv6":         func(n *models.Node) { n.IPv6Address = "2001:db8::99" },
		"dns off":      func(n *models.Node) { n.DNSEnabled = false },
		"type":         func(n *models.Node) { n.NodeType = models.NodeTypeDNSOnly },
	}
	for name, edit := range protected {
		t.Run("publisher "+name, func(t *testing.T) {
			require.ErrorIs(t, checkNodeChange(t, db, p1, edit), ErrClusterNodeInUse)
		})
		t.Run("primary "+name, func(t *testing.T) {
			require.ErrorIs(t, checkNodeChange(t, db, hosting, edit), ErrClusterNodeInUse)
		})
		t.Run("unrelated node "+name, func(t *testing.T) {
			require.NoError(t, checkNodeChange(t, db, spare, edit))
		})
	}
	t.Run("other publisher edits stay allowed", func(t *testing.T) {
		require.NoError(t, checkNodeChange(t, db, p1, func(n *models.Node) {
			n.Name, n.Notes, n.MailEnabled = "renamed", "note", !n.MailEnabled
		}))
	})
	t.Run("staging and canceling candidates are publishers", func(t *testing.T) {
		for _, phase := range []string{models.NSStagePhaseStaging, models.NSStagePhaseCanceling} {
			seedGuardStage(t, db, phase, cand)
			require.ErrorIs(t, checkNodeChange(t, db, cand, protected["ipv4"]), ErrClusterNodeInUse, phase)
		}
	})
	t.Run("standalone publisher edits stay allowed", func(t *testing.T) {
		clearStages(t, db)
		useClusterFleet(t, db, 2, p1)
		require.NoError(t, checkNodeChange(t, db, p1, protected["ipv4"]))
	})
	t.Run("a confirmed primary stays protected while standalone", func(t *testing.T) {
		clearStages(t, db)
		useClusterFleet(t, db, 2, p1)
		z := seedClusterZone(t, db, spare, uniqueZoneName("guard-confirmed"), "active")
		confirmClusterZone(t, db, z, 1, spare)
		require.ErrorIs(t, checkNodeChange(t, db, spare, protected["ipv4"]), ErrClusterNodeInUse)
	})
}

func TestClusterGuardNodeDelete(t *testing.T) {
	db := clusterTestDB(t)
	clearStages(t, db)
	p1 := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.81"})
	keyed := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.82"})
	cand := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.83"})
	free := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.84"})
	useClusterFleet(t, db, 1, p1)
	tx := mustTx(t, db)
	_, err := repo.NewDNSClusterTSIGRepo(clusterTestKeyring(t)).EnsureCurrent(t.Context(), tx, keyed)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	seedGuardStage(t, db, models.NSStagePhaseCanceling, cand)

	for name, id := range map[string]uuid.UUID{"publisher": p1, "former primary with a transfer key": keyed, "canceling candidate": cand} {
		t.Run(name, func(t *testing.T) {
			called := false
			err := repo.NewNodeRepo(db).DeleteWith(t.Context(), id, func(repo.DBTX, *models.Node) error {
				called = true
				return nil
			})
			require.ErrorIs(t, err, ErrClusterNodeInUse)
			assert.False(t, called, "nothing destructive runs before the refusal")
			n, err := repo.NewNodeRepo(db).FindByID(t.Context(), id)
			require.NoError(t, err)
			assert.NotNil(t, n)
		})
	}
	t.Run("unrelated node deletes", func(t *testing.T) {
		require.NoError(t, repo.NewNodeRepo(db).DeleteWith(t.Context(), free, nil))
	})
}

// ensure the guard compiles against the documented signature.
var _ func(context.Context, *sql.Tx) (bool, error) = (&DNSClusterGuard{}).Active

// A move or restore that started before the stage (for example before the
// upgrade) keeps activation waiting until it completes or is abandoned.
func TestNSStageWaitsForInFlightMovesAndRestores(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	var account uuid.UUID
	require.NoError(t, h.db.QueryRow(`SELECT d.account_id FROM dns_zones z JOIN domains d ON d.id = z.domain_id WHERE z.id = $1`, h.z1).Scan(&account))
	var migration, restore uuid.UUID
	require.NoError(t, h.db.QueryRow(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, heartbeat_at)
		VALUES ($1, $2, $3, NOW()) RETURNING id`, account, h.p1, h.p2).Scan(&migration))
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM account_migrations WHERE id = $1`, migration) })
	h.startStage(t)
	h.settle(t)

	require.NoError(t, h.stage.Pass(ctx))
	j := h.job(t)
	require.Equal(t, models.NSStagePhaseStaging, j.Phase)
	assert.Contains(t, j.BlockedReason, "account moves or restores in progress")

	_, err := h.db.Exec(`UPDATE account_migrations SET status = 'failed', finished_at = NOW() WHERE id = $1`, migration)
	require.NoError(t, err)
	require.NoError(t, h.db.QueryRow(`INSERT INTO backup_restores (tenant_id, snapshot_id, heartbeat_at)
		VALUES ($1, 'snap', NOW()) RETURNING id`, account).Scan(&restore))
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM backup_restores WHERE id = $1`, restore) })
	require.NoError(t, h.stage.Pass(ctx))
	j = h.job(t)
	require.Equal(t, models.NSStagePhaseStaging, j.Phase)
	assert.Contains(t, j.BlockedReason, "account moves or restores in progress")

	_, err = h.db.Exec(`UPDATE backup_restores SET status = 'success', finished_at = NOW() WHERE id = $1`, restore)
	require.NoError(t, err)
	require.NoError(t, h.stage.Pass(ctx))
	j = h.job(t)
	assert.Equal(t, models.NSStagePhaseActivated, j.Phase, j.BlockedReason)
}
