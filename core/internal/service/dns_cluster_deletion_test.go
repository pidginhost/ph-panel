package service

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// deletionHarness is a two-publisher cluster (p1 the primary of zone), an
// offline candidate c of a stage that is still being canceled, and an
// offline hosting node u with cluster history but no part in the zone.
type deletionHarness struct {
	*clusterHarness
	p1, p2, c, u uuid.UUID
	zone         string
	domain       *models.Domain

	mu      sync.Mutex
	pushes  []*agentv1.ChangeRequest
	pushErr error
	present map[string]bool // node address + zone still served
	probeOK bool            // false: the node does not answer
}

func newDeletionHarness(t *testing.T) *deletionHarness {
	t.Helper()
	db := clusterTestDB(t)
	clearStages(t, db)
	p1, p2, m := twoPublishers(t, db)
	h := &deletionHarness{p1: p1, p2: p2, present: map[string]bool{}, probeOK: true}
	h.c = seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.13", enrolled: 4})
	h.u = seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.15", enrolled: 7})
	seedGuardStage(t, db, models.NSStagePhaseCanceling, h.c)
	useClusterFleet(t, db, 1, p1, p2)
	h.zone = uniqueZoneName("gone")
	h.domain = seedClusterDomain(t, db, p1, h.zone, "active")
	var zoneID uuid.UUID
	require.NoError(t, db.QueryRow(`INSERT INTO dns_zones (domain_id) VALUES ($1) RETURNING id`, h.domain.ID).Scan(&zoneID))
	confirmClusterZone(t, db, zoneID, 1, p1)
	h.clusterHarness = newClusterHarness(t, db, m, p1, p2)
	h.wire(h.r)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_cluster_tombstones WHERE node_id IN ($1, $2, $3, $4)`, p1, p2, h.c, h.u)
	})
	for _, id := range []uuid.UUID{p1, p2} {
		require.NoError(t, h.r.ReconcileNode(t.Context(), id))
	}
	require.Contains(t, zoneNames(h.applied(t, p2)), h.zone, "the publisher holds the zone before the deletion")
	return h
}

// wire points r's primary pushes and absence checks at the harness.
func (h *deletionHarness) wire(r *DNSClusterReconciler) {
	r.pushChange = func(_ context.Context, node uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.pushErr != nil {
			return nil, h.pushErr
		}
		h.pushes = append(h.pushes, req)
		return &agentv1.ChangeResult{Success: true}, nil
	}
	r.absent = func(_ context.Context, server netip.AddrPort, zone string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case !h.probeOK:
			return errors.New("no answer")
		case h.present[server.Addr().String()+" "+zone]:
			return errors.New("still answers authoritatively")
		}
		return nil
	}
}

func (h *deletionHarness) applied(t *testing.T, id uuid.UUID) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	req, err := appliedRequest(clusterState(t, h.db, id))
	require.NoError(t, err)
	return req
}

func (h *deletionHarness) deleteDomain(t *testing.T) {
	t.Helper()
	tx := mustTx(t, h.db)
	require.NoError(t, repo.NewDomainRepo(tx).Delete(t.Context(), h.domain.ID))
	require.NoError(t, tx.Commit())
}

type tombstoneRow struct {
	deletion      uuid.UUID
	primary       bool
	primaryDelete string
	attempts      int
	acked         bool
	targetGen     sql.NullInt64
	lastError     string
}

func (h *deletionHarness) tombstones(t *testing.T) map[uuid.UUID]tombstoneRow {
	t.Helper()
	rows, err := h.db.Query(`SELECT node_id, deletion_id, is_primary, primary_delete, attempts, acked_at IS NOT NULL,
		target_generation, last_error FROM dns_cluster_tombstones WHERE zone = $1`, h.zone)
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	out := map[uuid.UUID]tombstoneRow{}
	for rows.Next() {
		var id uuid.UUID
		var r tombstoneRow
		require.NoError(t, rows.Scan(&id, &r.deletion, &r.primary, &r.primaryDelete, &r.attempts, &r.acked, &r.targetGen, &r.lastError))
		out[id] = r
	}
	require.NoError(t, rows.Err())
	return out
}

// settleDeletions makes every tombstone due and runs one deletion pass.
func (h *deletionHarness) settleDeletions(t *testing.T) {
	t.Helper()
	_, err := h.db.Exec(`UPDATE dns_cluster_tombstones SET retry_at = NOW() WHERE zone = $1`, h.zone)
	require.NoError(t, err)
	require.NoError(t, h.r.settleDeletions(t.Context()))
}

func TestClusterDeletionRecordsEveryHolderWithTheRemoval(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)

	var zones int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM dns_zones WHERE domain_id = $1`, h.domain.ID).Scan(&zones))
	assert.Zero(t, zones, "the zone row goes in the same transaction as the domain")
	got := h.tombstones(t)
	require.Len(t, got, 3, "primary, publisher and the offline canceling candidate")
	assert.NotContains(t, got, h.u, "an unrelated node with cluster history holds nothing")
	assert.True(t, got[h.p1].primary)
	assert.Equal(t, "pending", got[h.p1].primaryDelete)
	assert.Equal(t, "none", got[h.p2].primaryDelete)
	assert.Equal(t, "none", got[h.c].primaryDelete)
	assert.Equal(t, got[h.p1].deletion, got[h.c].deletion, "one deletion id for every holder")

	// No event was delivered; a new process still finds the deletion.
	restarted := h.reconciler(h.r.agent.dial)
	h.wire(restarted)
	h.r = restarted
	h.settleDeletions(t)
	h.mu.Lock()
	require.Len(t, h.pushes, 1)
	assert.Equal(t, agentv1.ChangeType_DELETE, h.pushes[0].GetType())
	assert.Equal(t, h.zone, h.pushes[0].GetDomain().GetName())
	assert.Equal(t, h.domain.AccountID.String(), h.pushes[0].GetTenantId())
	h.mu.Unlock()
}

func TestClusterDeletionOfAccountAndSuspension(t *testing.T) {
	h := newDeletionHarness(t)
	svc := NewAccountService(h.db, nil, nil)
	require.NoError(t, svc.SuspendAccount(t.Context(), h.domain.AccountID))
	assert.Empty(t, h.tombstones(t), "suspension removes nothing")

	require.NoError(t, svc.TerminateAccount(t.Context(), h.domain.AccountID))
	got := h.tombstones(t)
	require.Len(t, got, 3)
	h.settleDeletions(t)
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Len(t, h.pushes, 1)
	assert.NotNil(t, h.pushes[0].GetTenant(), "a removed account deletes the tenant on its primary")
	assert.Equal(t, h.domain.AccountID.String(), h.pushes[0].GetTenant().GetId())
}

func TestClusterDeletionWaitsForWholeTenantRemoval(t *testing.T) {
	h := newDeletionHarness(t)
	other := uniqueZoneName("other")
	var domain uuid.UUID
	require.NoError(t, h.db.QueryRow(`INSERT INTO domains (account_id, name, document_root)
		VALUES ($1, $2, '/home/test/other') RETURNING id`, h.domain.AccountID, other).Scan(&domain))
	_, err := h.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, domain)
	require.NoError(t, err)
	require.NoError(t, NewAccountService(h.db, nil, nil).TerminateAccount(t.Context(), h.domain.AccountID))
	// The first zone finished, but the other zone can still send a
	// tenant-wide DELETE. Reusing the first name now is premature.
	_, err = h.db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE zone = $1`, h.zone)
	require.NoError(t, err)
	pending, err := repo.ZoneDeletionPending(t.Context(), h.db, h.zone)
	require.NoError(t, err)
	assert.True(t, pending, "another zone's tenant delete still covers this name")
	_, err = h.db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW()
		WHERE account_id = $1 AND acked_at IS NULL`, h.domain.AccountID)
	require.NoError(t, err)
	pending, err = repo.ZoneDeletionPending(t.Context(), h.db, h.zone)
	require.NoError(t, err)
	assert.False(t, pending)
}

func TestClusterDeletionPrimaryRetriesUntilAbsent(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)

	h.pushErr = errors.New("agent unreachable")
	h.settleDeletions(t)
	p1 := h.tombstones(t)[h.p1]
	assert.Equal(t, "pending", p1.primaryDelete, "an unknown outcome stays pending")
	assert.Equal(t, 1, p1.attempts)
	assert.Contains(t, p1.lastError, "agent unreachable")

	h.pushErr = nil
	h.present["198.51.100.11 "+h.zone] = true
	h.settleDeletions(t)
	p1 = h.tombstones(t)[h.p1]
	assert.Equal(t, "deleted", p1.primaryDelete)
	assert.False(t, p1.acked, "the primary still answers for the zone")

	h.present["198.51.100.11 "+h.zone] = false
	h.probeOK = false
	h.settleDeletions(t)
	assert.False(t, h.tombstones(t)[h.p1].acked, "an offline primary stays pending")

	h.probeOK = true
	h.settleDeletions(t)
	assert.True(t, h.tombstones(t)[h.p1].acked)
	assert.Len(t, h.pushes, 1, "the delete is not sent again once applied")
}

// A holder whose agent stopped sending heartbeats is not contacted: the
// delete would wait out the call timeout while holding the tenant's
// account row. The deletion stays pending until the node is back.
func TestClusterDeletionWaitsForOfflineHolder(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	_, err := h.db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour' WHERE node_id = $1`, h.p1)
	require.NoError(t, err)

	// A resource push already owns the account. The offline primary must
	// not wait behind it or keep this pass from settling the secondary.
	require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
	tx := mustTx(t, h.db)
	_, err = tx.Exec(`SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, h.domain.AccountID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = h.r.settleDeletions(ctx)
	require.NoError(t, tx.Rollback())
	require.NoError(t, err)
	require.True(t, h.tombstones(t)[h.p2].acked, "the online secondary confirmed removal in the same pass")
	p1 := h.tombstones(t)[h.p1]
	assert.Empty(t, h.pushes, "no delete is sent to an offline primary")
	assert.Equal(t, "pending", p1.primaryDelete)
	assert.False(t, p1.acked)
	assert.Contains(t, p1.lastError, "agent offline")

	_, err = h.db.Exec(`UPDATE node_health SET received_at = NOW() WHERE node_id = $1`, h.p1)
	require.NoError(t, err)
	h.settleDeletions(t)
	assert.Len(t, h.pushes, 1, "the delete is sent once the primary is back")
	assert.True(t, h.tombstones(t)[h.p1].acked)
}

func TestClusterDeletionWaitsToProbeSecondaryWithoutHeartbeat(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
	require.NotContains(t, zoneNames(h.applied(t, h.p2)), h.zone)

	ctx := t.Context()
	health, err := h.r.health.Get(ctx, h.p2)
	require.NoError(t, err)
	require.NotNil(t, health)
	require.NoError(t, h.r.health.Delete(ctx, h.p2))

	var probes []netip.Addr
	absent := h.r.absent
	h.r.absent = func(ctx context.Context, server netip.AddrPort, zone string) error {
		probes = append(probes, server.Addr())
		return absent(ctx, server, zone)
	}
	h.settleDeletions(t)
	secondary := netip.MustParseAddr("198.51.100.12")
	assert.NotContains(t, probes, secondary)
	row := h.tombstones(t)[h.p2]
	assert.False(t, row.acked)
	assert.Contains(t, row.lastError, "agent offline")

	health.ReceivedAt = time.Now()
	require.NoError(t, h.r.health.Upsert(ctx, health))
	h.settleDeletions(t)
	assert.Contains(t, probes, secondary)
	assert.True(t, h.tombstones(t)[h.p2].acked)
}

func TestClusterDeletionSecondaryAcksOnlyTheExactRemoval(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	before := clusterState(t, h.db, h.p2)

	h.settleDeletions(t)
	assert.False(t, h.tombstones(t)[h.p2].acked, "the applied snapshot still lists the zone")

	// The removal snapshot fails to purge.
	h.stubs[h.p2].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: "purge failed", FailedZones: 1}, nil
		}
	})
	require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
	h.settleDeletions(t)
	p2 := h.tombstones(t)[h.p2]
	assert.False(t, p2.acked, "a failed purge stays pending")
	removal := clusterState(t, h.db, h.p2)
	require.Greater(t, removal.DesiredGeneration, before.DesiredGeneration)
	assert.Equal(t, removal.DesiredGeneration, p2.targetGen.Int64, "the removal snapshot is the target")

	// An unrelated newer generation is no acknowledgement.
	_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET applied_generation = desired_generation + 5,
		applied_digest = sha256('unrelated'::bytea), last_state = 'applied', failed_zones = 0 WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	h.settleDeletions(t)
	assert.False(t, h.tombstones(t)[h.p2].acked)

	h.stubs[h.p2].set(func(s *clusterStub) { s.onApply = nil })
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'failed', applied_generation = $2 WHERE node_id = $1`,
		h.p2, before.AppliedGeneration)
	require.NoError(t, err)
	makeDue(t, h.db, h.p2)
	require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
	assert.NotContains(t, zoneNames(h.applied(t, h.p2)), h.zone)
	h.present["198.51.100.12 "+h.zone] = true
	h.settleDeletions(t)
	assert.False(t, h.tombstones(t)[h.p2].acked, "applied, but the publisher still answers")
	h.present["198.51.100.12 "+h.zone] = false
	h.settleDeletions(t)
	p2 = h.tombstones(t)[h.p2]
	assert.True(t, p2.acked)
	assert.Equal(t, clusterState(t, h.db, h.p2).AppliedGeneration, p2.targetGen.Int64)
	assert.False(t, h.tombstones(t)[h.c].acked, "the offline former candidate keeps it pending")
}

// A conflict on an unrelated zone does not hold back a removal the node
// applied; a conflict on the removed zone itself does.
func TestClusterDeletionAcksDespiteUnrelatedConflict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		conflict func(h *deletionHarness) string
		acked    bool
	}{
		{"unrelated zone", func(*deletionHarness) string { return "other.example.com" }, true},
		{"removed zone", func(h *deletionHarness) string { return h.zone }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDeletionHarness(t)
			conflict := tc.conflict(h)
			h.stubs[h.p2].set(func(s *clusterStub) {
				s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
						State:         agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
						Reason:        "1 zone conflicts with a tenant zone",
						ConflictCount: 1,
						Conflicts:     []*agentv1.DNSClusterConflict{{Zone: conflict, Reason: "tenant zone exists"}}}, nil
				}
			})
			h.deleteDomain(t)
			require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
			st := clusterState(t, h.db, h.p2)
			require.Equal(t, repo.DNSClusterStateConflicts, st.LastState)
			require.Equal(t, st.DesiredGeneration, st.AppliedGeneration)
			assert.NotContains(t, zoneNames(h.applied(t, h.p2)), h.zone)

			h.settleDeletions(t)
			assert.Equal(t, tc.acked, h.tombstones(t)[h.p2].acked)
		})
	}
}

func TestClusterDeletionWaitsForEveryConflictPage(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	page := func(gen uint64, total uint32, next string, zones ...string) *agentv1.ApplyDNSClusterResponse {
		resp := &agentv1.ApplyDNSClusterResponse{Generation: gen,
			State:         agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
			ConflictCount: total, NextCursor: next}
		for _, zone := range zones {
			resp.Conflicts = append(resp.Conflicts, &agentv1.DNSClusterConflict{Zone: zone})
		}
		return resp
	}
	const first = "first.example.test"
	const second = "second.example.test"
	var restart bool
	var lastZone string
	h.stubs[h.p2].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return page(req.GetGeneration(), 2, "original", first), nil
		}
		s.onResult = func(gen uint64, cursor string) (*agentv1.ApplyDNSClusterResponse, error) {
			switch cursor {
			case "original":
				if restart {
					return nil, status.Error(codes.FailedPrecondition, "result changed")
				}
			case "":
				return page(gen, 3, "replacement", first, second), nil
			case "replacement":
				if lastZone != "" {
					return page(gen, 3, "", lastZone), nil
				}
			default:
				t.Errorf("unexpected conflict cursor %q", cursor)
			}
			return nil, status.Error(codes.Unavailable, "next page unavailable")
		}
	})
	check := func(total int64, read int, acked bool) {
		t.Helper()
		require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
		st := clusterState(t, h.db, h.p2)
		assert.Equal(t, total, st.ConflictCount)
		require.Len(t, st.Conflicts, read)
		h.settleDeletions(t)
		holders := h.tombstones(t)
		require.Contains(t, holders, h.p2)
		require.Equal(t, acked, holders[h.p2].acked)
	}
	check(2, 1, false)
	restart = true
	check(3, 2, false)
	lastZone = strings.ToUpper(h.zone) + "."
	check(3, 3, false)
	lastZone = "third.example.test"
	check(3, 3, true)
}

func TestClusterDeletionBlocksRecreationUntilEveryHolderAcked(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	ctx := t.Context()

	again := seedClusterDomain(t, h.db, h.p1, h.zone+"-x", "active")
	again.Name = h.zone
	_, err := NewZoneCreator(h.db).EnsureZone(ctx, again)
	require.ErrorIs(t, err, ErrZoneDeletionPending)

	err = repo.NewDomainRepo(h.db).Create(ctx, &models.Domain{AccountID: again.AccountID, Name: h.zone, DocumentRoot: "/home/test/x"})
	require.ErrorIs(t, err, domainname.ErrTaken)
	require.ErrorIs(t, err, ErrZoneDeletionPending)

	useClusterFleet(t, h.db, 2, h.p1) // a standalone fleet would allow the move
	_, err = h.db.Exec(`DELETE FROM dns_ns_stage_jobs`)
	require.NoError(t, err)
	tx := mustTx(t, h.db)
	err = (&DNSClusterGuard{}).CheckAccountMove(ctx, tx, h.domain.AccountID)
	require.NoError(t, tx.Rollback())
	require.ErrorIs(t, err, ErrZoneDeletionPending, "an account with a pending removal does not move")

	// A live copy appeared outside the guards: the old delete is not sent.
	_, err = h.db.Exec(`UPDATE domains SET name = $2 WHERE id = $1`, again.ID, h.zone)
	require.NoError(t, err)
	h.settleDeletions(t)
	assert.Empty(t, h.pushes, "a delete never reaches a zone added again")
	assert.Contains(t, h.tombstones(t)[h.p1].lastError, "added again")
	_, err = h.db.Exec(`UPDATE domains SET name = $2 WHERE id = $1`, again.ID, h.zone+"-x")
	require.NoError(t, err)

	_, err = h.db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE zone = $1`, h.zone)
	require.NoError(t, err)
	zone, err := NewZoneCreator(h.db).EnsureZone(ctx, again)
	require.NoError(t, err)
	require.NotNil(t, zone)
	h.settleDeletions(t)
	assert.Empty(t, h.pushes, "an acknowledged deletion never runs again")
}

// A static account without a zone moves while the cluster is active, but not
// while the removal of a zone it once had is unconfirmed.
func TestStaticAccountMoveWaitsForZoneDeletion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := clusterTestDB(t)
	clearStages(t, db)
	p1, p2, _ := twoPublishers(t, db)
	useClusterFleet(t, db, 1, p1, p2)
	user, account := uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, user) })
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, main_domain, home_dir, status, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $2, $3, '/home/test', 'active', 'static', 'static', '')`, account, user, uniqueZoneName("static"))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, account) })
	_, err = db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, $2, $3, $4, false, false, 'none')`, uuid.New(), uniqueZoneName("held"), p2, account)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_cluster_tombstones WHERE account_id = $1`, account) })

	tx := mustTx(t, db)
	err = (&DNSClusterGuard{}).CheckAccountMove(t.Context(), tx, account)
	require.NoError(t, tx.Rollback())
	require.ErrorIs(t, err, ErrZoneDeletionPending)
}

func TestClusterDeletionKeepsHolderNodes(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	err := repo.NewNodeRepo(h.db).DeleteWith(t.Context(), h.c, nil)
	require.ErrorIs(t, err, ErrClusterNodeInUse, "a node with a pending removal is not deleted")
	n, err := repo.PendingZoneDeletions(t.Context(), h.db, h.c)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestClusterDeletionKeepsHolderAddresses(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	// After withdrawal the candidate is no longer a publisher, but its
	// original address must still be checked before removal can finish.
	clearStages(t, h.db)
	require.ErrorIs(t, checkNodeChange(t, h.db, h.c, func(n *models.Node) {
		n.IPAddress = "192.0.2.200"
	}), ErrNodeZoneDeletionPending)
}

func TestClusterDeletionSerializesReclaimedWork(t *testing.T) {
	for _, tenantDeleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "domain", true: "tenant"}[tenantDeleted], func(t *testing.T) {
			h := newDeletionHarness(t)
			if tenantDeleted {
				require.NoError(t, NewAccountService(h.db, nil, nil).TerminateAccount(t.Context(), h.domain.AccountID))
			} else {
				h.deleteDomain(t)
			}
			due, err := h.r.tombstones.ClaimDue(t.Context(), time.Minute, 100)
			require.NoError(t, err)
			var work repo.DNSClusterTombstone
			for _, row := range due {
				if row.Zone == h.zone && row.Primary {
					work = row
				}
			}
			require.NotEqual(t, uuid.Nil, work.DeletionID)
			entered, release := make(chan struct{}), make(chan struct{})
			var probes atomic.Int32
			h.r.absent = func(context.Context, netip.AddrPort, string) error {
				if probes.Add(1) == 1 {
					close(entered)
					<-release
				}
				return nil
			}
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { copy := work; first <- h.r.settleDeletion(t.Context(), &copy) }()
			<-entered
			go func() { copy := work; second <- h.r.settleDeletion(t.Context(), &copy) }()
			select {
			case err := <-second:
				assert.Fail(t, "a reclaimed worker acknowledged while the first worker was still verifying", "%v", err)
				second <- err
			case <-time.After(100 * time.Millisecond):
			}
			close(release)
			require.NoError(t, <-first)
			require.NoError(t, <-second)
			h.mu.Lock()
			assert.Len(t, h.pushes, 1, "a stale claim must not send another delete")
			h.mu.Unlock()
			assert.True(t, h.tombstones(t)[h.p1].acked)
		})
	}
}

func TestClusterDeletionBlocksRestore(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	backupID := uuid.New()
	_, err := h.db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-b6', 'daily', 'success')`, backupID, h.domain.AccountID, h.p1)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM backups WHERE id = $1`, backupID) })
	svc := NewTenantRestoreService(h.db, NewBackupService(h.db, nil, nil, nil), NewAccountService(h.db, nil, nil), nil)
	_, err = svc.Start(t.Context(), TenantRestoreRequest{CatalogID: backupID, AutoSuspend: true})
	require.ErrorIs(t, err, ErrZoneDeletionPending)
	var n int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM backup_restores WHERE tenant_id = $1`, h.domain.AccountID).Scan(&n))
	assert.Zero(t, n)
}

// A restore on the same node republishes the account's zones with a new
// serial, so the primary serves a newer copy than any secondary holds and
// the publication is verified again before it counts as current.
func TestRestoreRepublishesZones(t *testing.T) {
	db := clusterTestDB(t)
	node := seedClusterNode(t, db, clusterNodeSeed{ipv4: "198.51.100.14"})
	zoneID := seedClusterZone(t, db, node, uniqueZoneName("restored"), "active")
	confirmClusterZone(t, db, zoneID, 1, node)
	_, err := db.Exec(`UPDATE dns_zones SET serial = 1, publication_next_attempt_at = NOW() + interval '1 hour' WHERE id = $1`, zoneID)
	require.NoError(t, err)
	var account uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT d.account_id FROM dns_zones z JOIN domains d ON d.id = z.domain_id WHERE z.id = $1`, zoneID).Scan(&account))
	events := NewEventDispatcher()
	var changed []string
	events.On(EventDomainDnsChanged, func(_ context.Context, e Event) { changed = append(changed, e.Domain.Name) })

	require.NoError(t, republishRestoredZones(t.Context(), db, events, account))
	var serial int64
	var due bool
	require.NoError(t, db.QueryRow(`SELECT serial, publication_next_attempt_at <= NOW() FROM dns_zones WHERE id = $1`, zoneID).Scan(&serial, &due))
	assert.Equal(t, int64(2), serial)
	assert.True(t, due, "the publication is verified again")
	assert.Len(t, changed, 1)
}

// Only nodes that may hold the zone block its deletion: an offline node
// that never held it does not keep it pending, a candidate that held it does.
func TestClusterDeletionWaitsOnlyForPossibleHolders(t *testing.T) {
	h := newDeletionHarness(t)
	h.deleteDomain(t)
	h.mu.Lock()
	h.probeOK = true
	h.mu.Unlock()
	require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
	h.settleDeletions(t)
	got := h.tombstones(t)
	assert.True(t, got[h.p1].acked)
	assert.True(t, got[h.p2].acked)
	assert.False(t, got[h.c].acked, "the offline candidate that held the zone keeps it pending")
	_, hasU := got[h.u]
	assert.False(t, hasU)
	pending, err := repo.ZoneDeletionPending(t.Context(), h.db, h.zone)
	require.NoError(t, err)
	assert.True(t, pending)
}

// A candidate that never received a snapshot cannot hold the zone, so its
// stage never keeps a deletion pending; a candidate that held it does.
func TestClusterDeletionSkipsNeverEnrolledCandidate(t *testing.T) {
	t.Run("only a never-ready candidate", func(t *testing.T) {
		h := newDeletionHarness(t)
		fresh := seedClusterNode(t, h.db, clusterNodeSeed{ipv4: "198.51.100.16"})
		seedGuardStage(t, h.db, models.NSStagePhaseCanceling, fresh)
		t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE node_id = $1`, fresh) })
		h.deleteDomain(t)
		assert.NotContains(t, h.tombstones(t), fresh)

		require.NoError(t, h.r.ReconcileNode(t.Context(), h.p2))
		h.settleDeletions(t)
		pending, err := repo.ZoneDeletionPending(t.Context(), h.db, h.zone)
		require.NoError(t, err)
		assert.False(t, pending, "the deletion completes")
	})
	t.Run("next to a candidate that held the zone", func(t *testing.T) {
		h := newDeletionHarness(t)
		fresh := seedClusterNode(t, h.db, clusterNodeSeed{ipv4: "198.51.100.17"})
		seedGuardStage(t, h.db, models.NSStagePhaseCanceling, h.c, fresh)
		t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE node_id = $1`, fresh) })
		h.deleteDomain(t)
		got := h.tombstones(t)
		assert.Contains(t, got, h.c, "the candidate that held the zone still holds it")
		assert.NotContains(t, got, fresh)
	})
}
