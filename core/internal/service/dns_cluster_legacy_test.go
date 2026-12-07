package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
)

func TestClusterLegacyZoneUsesLiveOwner(t *testing.T) {
	h := newHealthHarness(t)
	ctx := t.Context()
	stored := strings.ToUpper(h.zone1)
	_, err := h.db.Exec(`UPDATE domains SET name = $2 WHERE id = (SELECT domain_id FROM dns_zones WHERE id = $1)`, h.z1, stored)
	require.NoError(t, err)

	// Migration 163 retired case duplicates without removing their zone rows.
	retired := seedClusterZone(t, h.db, h.p2, uniqueZoneName("retired"), "active")
	_, err = h.db.Exec(`UPDATE domains SET status = 'deleted', name = $2
		WHERE id = (SELECT domain_id FROM dns_zones WHERE id = $1)`, retired, h.zone1)
	require.NoError(t, err)
	_, err = h.db.Exec(`UPDATE dns_zones SET serial = serial + 1, publication_last_error = 'probe failed'
		WHERE id IN ($1, $2)`, h.z1, retired)
	require.NoError(t, err)

	view := readView(t, h.db, h.svc.builder, ClusterMembership{Active: []uuid.UUID{h.p1, h.p2}})
	var owners []uuid.UUID
	for _, z := range view.Zones {
		if z.Name == h.zone1 {
			owners = append(owners, z.PrimaryNodeID)
		}
	}
	assert.Equal(t, []uuid.UUID{h.p1}, owners)

	h.poll(t)
	report, err := h.svc.Report(ctx)
	require.NoError(t, err)
	roles := map[uuid.UUID]string{}
	for _, z := range report.Zones {
		if z.Zone == h.zone1 {
			roles[z.NodeID] = z.Type
		}
	}
	assert.Equal(t, map[uuid.UUID]string{h.p1: "master", h.p2: "slave"}, roles)
	var pending []string
	for _, p := range report.Publications {
		if strings.EqualFold(p.Zone, stored) {
			require.NotNil(t, p.PrimaryNodeID)
			assert.Equal(t, h.p1, *p.PrimaryNodeID)
			pending = append(pending, p.Zone)
		}
	}
	assert.Equal(t, []string{h.zone1}, pending)

	// The harness may still hold z1's lease, and rows other packages left
	// due can fill the batch: make z1 the oldest due publication.
	_, err = h.db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = '-infinity' WHERE id = $1`, h.z1)
	require.NoError(t, err)
	claims, err := h.cluster.r.state.ClaimDuePublications(ctx, time.Minute, clusterBatch)
	require.NoError(t, err)
	names := map[uuid.UUID]string{}
	for _, p := range claims {
		names[p.ZoneID] = p.Domain.Name
	}
	assert.Equal(t, stored, names[h.z1], "tenant updates use the primary's original spelling")
	assert.NotContains(t, names, retired)

	// Until the next poll, the report can still serve the previous panel's sample.
	_, err = h.db.Exec(`UPDATE dns_cluster_zone_health SET zone = $3 WHERE node_id = $1 AND zone = $2`,
		h.p1, h.zone1, stored)
	require.NoError(t, err)
	report, err = h.svc.Report(ctx)
	require.NoError(t, err)
	var legacyRole string
	for _, z := range report.Zones {
		if z.NodeID == h.p1 && z.Zone == stored {
			legacyRole = z.Type
		}
	}
	assert.Equal(t, "master", legacyRole)
}

// The unknown alert marks a legacy mixed-case zone's primary copy as the
// primary, so an outage there is an error, not a warning.
func TestClusterLegacyZoneUnknownAlertSeesPrimary(t *testing.T) {
	h := newHealthHarness(t)
	_, err := h.db.Exec(`UPDATE domains SET name = $2 WHERE id = (SELECT domain_id FROM dns_zones WHERE id = $1)`, h.z1, strings.ToUpper(h.zone1))
	require.NoError(t, err)
	h.set(func() { h.errs[h.p1] = errors.New("knotc: connection refused") })
	h.poll(t)

	rows, err := alerts.NewDNSClusterAdapter(h.db).DNSClusterZoneProblems(t.Context(), "unknown")
	require.NoError(t, err)
	primary := map[uuid.UUID]bool{}
	for _, r := range rows {
		if r.Zone == h.zone1 {
			primary[r.NodeID] = r.Primary
		}
	}
	assert.Equal(t, map[uuid.UUID]bool{h.p1: true, h.p2: false}, primary)
}
