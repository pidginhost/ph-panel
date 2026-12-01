package service

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// errZoneAddedAgain stops an old delete from reaching a zone that exists
// again, which the guards should have made impossible.
var errZoneAddedAgain = errors.New("the zone was added again; this removal waits for the operator")

// settleDeletions works through due zone deletions. Each holder is
// acknowledged only on proof: the primary applied the durable delete and
// no longer answers for the zone; a secondary applied the exact snapshot
// that removes it, without failures, and no longer answers for it.
// Anything else stays pending and is retried with backoff.
func (r *DNSClusterReconciler) settleDeletions(ctx context.Context) error {
	due, err := r.tombstones.ClaimDue(ctx, r.lease, clusterBatch)
	if err != nil {
		return err
	}
	var errs []error
	for i := range due {
		t := &due[i]
		if reason := r.settleDeletion(ctx, t); reason != nil {
			errs = append(errs, r.tombstones.Fail(ctx, t, reason.Error(), clusterRetryDelay(t.Attempts)))
		}
	}
	return errors.Join(errs...)
}

// settleDeletion advances t and returns why it is still pending; nil
// means it was acknowledged.
func (r *DNSClusterReconciler) settleDeletion(ctx context.Context, t *repo.DNSClusterTombstone) error {
	// Either network call can stall the pass. On a pending primary
	// delete, the account row would also stay locked until timeout.
	health, err := r.health.Get(ctx, t.NodeID)
	if err != nil {
		return fmt.Errorf("read heartbeat of node %s: %w", t.NodeID, err)
	}
	if health.IsStale(time.Now(), r.staleAfter) {
		return fmt.Errorf("waiting for node %s: agent offline", t.NodeID)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin zone deletion: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	tombstones := repo.NewDNSClusterTombstoneRepo(tx)
	pending, err := tombstones.LockPending(ctx, t)
	if err != nil || !pending {
		return err
	}
	err = r.settleLockedDeletion(ctx, tx, tombstones, t)
	// Keep successful primary deletes and removal targets even when the
	// absence probe fails. No successor may act until these writes commit.
	return errors.Join(err, tx.Commit())
}

func (r *DNSClusterReconciler) settleLockedDeletion(ctx context.Context, tx *sql.Tx, tombstones *repo.DNSClusterTombstoneRepo, t *repo.DNSClusterTombstone) error {
	if t.Primary {
		if t.PrimaryDelete == repo.TombstonePrimaryPending {
			if err := r.deleteOnPrimary(ctx, tx, t); err != nil {
				return err
			}
			if err := tombstones.MarkPrimaryDeleted(ctx, t); err != nil {
				return err
			}
		}
	} else if err := r.removalApplied(ctx, tombstones, t); err != nil {
		return err
	}
	if err := r.verifyAbsent(ctx, t); err != nil {
		return err
	}
	return tombstones.Ack(ctx, t)
}

// deleteOnPrimary sends the durable delete to the primary: the domain,
// or the whole tenant when the account was removed. It holds the
// account's row lock, which the account's resource pushes also hold, and
// rechecks under it that the deletion is pending and the zone has not
// come back, so a delayed delete cannot remove a new zone. A delete the
// agent answers with "not found" was already applied.
func (r *DNSClusterReconciler) deleteOnPrimary(ctx context.Context, tx *sql.Tx, t *repo.DNSClusterTombstone) error {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, t.AccountID); err != nil {
		return fmt.Errorf("lock account of zone deletion: %w", err)
	}
	var live bool
	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM domains WHERE lower(name) = $1 AND status <> 'deleted') OR
		EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id WHERE lower(d.name) = $1)`,
		t.Zone).Scan(&live); err != nil {
		return fmt.Errorf("check zone before deletion: %w", err)
	}
	if live {
		return errZoneAddedAgain
	}
	req := &agentv1.ChangeRequest{TenantId: t.AccountID.String(), Type: agentv1.ChangeType_DELETE}
	if t.TenantDeleted {
		req.Change = &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{Id: t.AccountID.String()}}
	} else {
		req.Change = &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: t.Zone}}
	}
	callCtx, cancel := context.WithTimeout(ctx, r.applyTimeout)
	defer cancel()
	result, err := r.push(callCtx, t.NodeID, req)
	switch {
	case err != nil:
		return fmt.Errorf("delete %s on its primary: %w", t.Zone, err)
	case result == nil:
		return fmt.Errorf("delete %s on its primary: no result", t.Zone)
	case !result.GetSuccess() && !alreadyDeleted(result.GetMessage()):
		return fmt.Errorf("delete %s on its primary: %s", t.Zone, result.GetMessage())
	}
	return nil
}

func (r *DNSClusterReconciler) push(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if r.pushChange != nil {
		return r.pushChange(ctx, nodeID, req)
	}
	return r.agent.PushWithRetry(ctx, nodeID, req, DefaultRetryPolicy())
}

// alreadyDeleted recognises the agent's answers for a domain or tenant it
// no longer has.
func alreadyDeleted(message string) bool {
	return strings.HasPrefix(message, "domain not found for delete") || strings.HasPrefix(message, "tenant not found")
}

// removalApplied checks that a secondary applied, without failures, the
// node's latest snapshot and that this snapshot no longer lists the zone.
// The guards keep the zone from coming back while its deletion is
// pending, so every later snapshot omits it as well; the target follows
// the latest one. A generation the panel did not build for this content
// never counts.
func (r *DNSClusterReconciler) removalApplied(ctx context.Context, tombstones *repo.DNSClusterTombstoneRepo, t *repo.DNSClusterTombstone) error {
	st, err := r.state.Get(ctx, t.NodeID)
	if err != nil {
		return err
	}
	if st == nil || st.DesiredGeneration == 0 || len(st.DesiredRequest) == 0 {
		return errors.New("waiting for the node's removal snapshot")
	}
	req := &agentv1.ApplyDNSClusterRequest{}
	if err := proto.Unmarshal(st.DesiredRequest, req); err != nil {
		return fmt.Errorf("read the node's latest snapshot: %w", err)
	}
	for _, s := range req.GetSecondaries() {
		if strings.EqualFold(strings.TrimSuffix(s.GetZone(), "."), t.Zone) {
			return errors.New("the node's latest snapshot still lists the zone")
		}
	}
	if t.TargetGeneration != st.DesiredGeneration || !bytes.Equal(t.TargetDigest, st.DesiredDigest) {
		if err := tombstones.Target(ctx, t, st.DesiredGeneration, st.DesiredDigest); err != nil {
			return err
		}
		t.TargetGeneration, t.TargetDigest = st.DesiredGeneration, st.DesiredDigest
	}
	// A conflict on another zone does not stop this removal: the node
	// applied the snapshot and kept only the conflicting zones aside. A
	// partial conflict list cannot rule out a conflict on the removed zone.
	applied := st.LastState == repo.DNSClusterStateApplied ||
		(st.LastState == repo.DNSClusterStateConflicts && st.ConflictCount > 0 &&
			int64(len(st.Conflicts)) == st.ConflictCount && !conflictsWith(st.Conflicts, t.Zone))
	if !applied || st.FailedZones > 0 ||
		st.AppliedGeneration != t.TargetGeneration || !bytes.Equal(st.AppliedDigest, t.TargetDigest) {
		return fmt.Errorf("waiting for the node to apply removal snapshot %d", t.TargetGeneration)
	}
	return nil
}

func conflictsWith(conflicts []repo.DNSClusterConflict, zone string) bool {
	return slices.ContainsFunc(conflicts, func(c repo.DNSClusterConflict) bool {
		return strings.EqualFold(strings.TrimSuffix(c.Zone, "."), zone)
	})
}

// verifyAbsent requires every operator-entered address of the holder to
// answer that it is not authoritative for the zone. An unreachable node
// stays pending: its stale answers are not proof of removal.
func (r *DNSClusterReconciler) verifyAbsent(ctx context.Context, t *repo.DNSClusterTombstone) error {
	node, err := r.nodes.FindByID(ctx, t.NodeID)
	if err != nil {
		return err
	}
	if node == nil {
		return errors.New("the node is gone; its copy cannot be checked")
	}
	var addrs []netip.Addr
	if v4, err := models.ValidateNodeIPv4(node.IPAddress); err == nil && v4 != "" {
		addrs = append(addrs, netip.MustParseAddr(v4))
	}
	if node.IPv6Address != "" {
		if a, err := netip.ParseAddr(node.IPv6Address); err == nil {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return errors.New("the node has no address to check the removal on")
	}
	for _, a := range addrs {
		if err := r.absent(ctx, netip.AddrPortFrom(a, 53), t.Zone); err != nil {
			return fmt.Errorf("removal not confirmed: %w", err)
		}
	}
	return nil
}
