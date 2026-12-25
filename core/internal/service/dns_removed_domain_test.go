package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// A request can load the domain just before its removal commits. It must
// not bring the zone back afterwards.
func TestEnsureZoneRefusesARemovedDomain(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	_, err := h.db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE zone = $1`, h.zone)
	require.NoError(t, err)

	// h.domain is the copy read before the removal.
	zone, err := NewZoneCreator(h.db).EnsureZone(t.Context(), h.domain)
	require.ErrorIs(t, err, ErrDomainRemoved)
	require.Nil(t, zone)
	var zones int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM dns_zones WHERE domain_id = $1`, h.domain.ID).Scan(&zones))
	assert.Zero(t, zones)
}

// An older panel could leave a zone row behind for a removed domain. The
// row is not a live zone: the name's next removal must still go through.
func TestLeftoverZoneOfARemovedDomainDoesNotBlockDeletion(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	_, err := h.db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE zone = $1`, h.zone)
	require.NoError(t, err)
	_, err = h.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, h.domain.ID)
	require.NoError(t, err)

	next := seedClusterDomain(t, h.db, h.p1, h.zone, "active")
	_, err = NewZoneCreator(h.db).EnsureZone(t.Context(), next)
	require.NoError(t, err)
	require.NoError(t, repo.NewDomainRepo(h.db).Delete(t.Context(), next.ID))
	h.settleDeletions(t)

	assert.Len(t, h.pushes, 1, "the primary is told to drop the zone")
	assert.Empty(t, h.tombstones(t)[h.p1].lastError)
}

func TestLeftoverZoneOfARemovedDomainDoesNotPinItsNode(t *testing.T) {
	db := clusterTestDB(t)
	clearStages(t, db)
	p1 := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.78"})
	p2 := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.79"})
	node := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.80"})
	useClusterFleet(t, db, 1, p1, p2)
	zoneID := seedClusterZone(t, db, node, uniqueZoneName("leftover"), "active")
	confirmClusterZone(t, db, zoneID, 1, node)
	readdress := func(n *models.Node) { n.IPAddress = "198.51.100.99" }
	require.ErrorIs(t, checkNodeChange(t, db, node, readdress), ErrClusterNodeInUse)

	var account uuid.UUID
	require.NoError(t, db.QueryRow(`UPDATE domains SET status = 'deleted'
		WHERE id = (SELECT domain_id FROM dns_zones WHERE id = $1) RETURNING account_id`, zoneID).Scan(&account))
	require.NoError(t, checkNodeChange(t, db, node, readdress))
	require.NoError(t, CheckSignedZones(t.Context(), db, nil, account, node), "a leftover zone has no signing state to move")

	useClusterFleet(t, db, 2, p1)
	tx := mustTx(t, db)
	defer tx.Rollback() //nolint:errcheck
	require.NoError(t, (&DNSClusterGuard{}).CheckAccountMove(t.Context(), tx, account))
}

func TestEnsureZoneRefusesLeftoverZone(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	_, err := h.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, h.domain.ID)
	require.NoError(t, err)
	zone, err := NewZoneCreator(h.db).EnsureZone(t.Context(), h.domain)
	require.ErrorIs(t, err, ErrDomainRemoved)
	require.Nil(t, zone)
}
