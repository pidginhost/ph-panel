package repo

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

// ErrDNSPinNotPending means the pin an operator asked to approve is not
// the node's current pending pin: nothing is pending, or a later
// heartbeat replaced it.
var ErrDNSPinNotPending = errors.New("transfer identity is not pending approval")

// Bounds on agent-supplied text. The agent caps its reason at 1024 bytes;
// the rest only limit how much a faulty agent can store.
const (
	maxDNSReasonBytes      = 1024
	maxDNSVersionBytes     = 64
	maxDNSWarnings         = 32
	maxDNSWarningBytes     = 256
	maxDNSListenAddresses  = 2
	dnsPinBytes            = 32
	dnsPinApprovalAudit    = "node_dns_pin"
	dnsIdentityColumnsList = `node_id, reported_pin, approved_pin, pending_pin, knot_version, knot_tls,
		csm_tcp_in_allow, csm_firewall_active, csm_ipv6_filtering, state, reason,
		desired_generation, applied_generation, tls_listen_addresses, csm_warnings,
		reported_at, pin_approved_at, pin_approved_by`
)

var dnsClusterStates = map[panelv1.DNSClusterNodeState]string{
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_STANDALONE:            models.DNSIdentityStateStandalone,
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_PREREQUISITES_MISSING: models.DNSIdentityStatePrerequisitesMissing,
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_CONFIGURING:           models.DNSIdentityStateConfiguring,
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_READY:                 models.DNSIdentityStateReady,
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_DEGRADED:              models.DNSIdentityStateDegraded,
	panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_BLOCKED:               models.DNSIdentityStateBlocked,
}

// ReconcileTrigger marks a node's DNS cluster configuration for
// reconciliation. tx is the transaction that changed the pins and holds
// the node's identity row lock; writes must go through it so they commit
// with the pin change, and an error rolls the change back.
type ReconcileTrigger func(ctx context.Context, tx DBTX, nodeID uuid.UUID) error

// NodeDNSIdentityRepo stores each node's DNS identity snapshot and pin
// approval.
type NodeDNSIdentityRepo struct {
	db        *sql.DB
	reconcile ReconcileTrigger
}

func NewNodeDNSIdentityRepo(db *sql.DB) *NodeDNSIdentityRepo {
	return &NodeDNSIdentityRepo{db: db}
}

// WithReconcileTrigger sets the hook run when a node's approved or
// pending pin changes. Without one nothing is triggered.
func (r *NodeDNSIdentityRepo) WithReconcileTrigger(fn ReconcileTrigger) *NodeDNSIdentityRepo {
	r.reconcile = fn
	return r
}

// Get returns the node's identity, or nil when it has never reported.
func (r *NodeDNSIdentityRepo) Get(ctx context.Context, nodeID uuid.UUID) (*models.NodeDNSIdentity, error) {
	return r.GetTx(ctx, r.db, nodeID)
}

// GetTx is Get through q.
func (r *NodeDNSIdentityRepo) GetTx(ctx context.Context, q DBTX, nodeID uuid.UUID) (*models.NodeDNSIdentity, error) {
	id, err := scanDNSIdentity(q.QueryRowContext(ctx,
		`SELECT `+dnsIdentityColumnsList+` FROM node_dns_identity WHERE node_id = $1`, nodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get dns identity %s: %w", nodeID, err)
	}
	return id, nil
}

// ReplaceFromHeartbeat replaces the node's identity snapshot with what
// the heartbeat carried. nodeID must be the heartbeat's authenticated
// node. An absent message stores "unavailable" and an invalid one
// "invalid_identity", neither keeping earlier readiness. Pins move only
// on a valid report: the first pin is approved (the channel is mTLS
// authenticated), a different later pin waits for approval, and the
// approved pin reappearing clears that wait. pinChanged reports whether
// the approved or pending pin moved; the reconcile trigger then runs. A
// changed applied generation or state marks the node dirty in the same
// transaction.
func (r *NodeDNSIdentityRepo) ReplaceFromHeartbeat(ctx context.Context, nodeID uuid.UUID, id *panelv1.DNSClusterIdentity) (pinChanged bool, err error) {
	err = inTx(ctx, r.db, func(tx DBTX) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO node_dns_identity (node_id) VALUES ($1) ON CONFLICT (node_id) DO NOTHING`, nodeID); err != nil {
			return fmt.Errorf("create dns identity row: %w", err)
		}
		cur, err := scanDNSIdentity(tx.QueryRowContext(ctx,
			`SELECT `+dnsIdentityColumnsList+` FROM node_dns_identity WHERE node_id = $1 FOR UPDATE`, nodeID))
		if err != nil {
			return fmt.Errorf("lock dns identity: %w", err)
		}
		var v4, v6 string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(ip_address, ''), ipv6_address FROM nodes WHERE id = $1`, nodeID).Scan(&v4, &v6); err != nil {
			return fmt.Errorf("read node addresses: %w", err)
		}

		next := snapshotFromHeartbeat(id, v4, v6)
		next.ApprovedPin, next.PendingPin = cur.ApprovedPin, cur.PendingPin
		if pin := next.ReportedPin; pin != nil {
			switch {
			case cur.ApprovedPin == nil:
				next.ApprovedPin, next.PendingPin = pin, nil
			case bytes.Equal(pin, cur.ApprovedPin):
				next.PendingPin = nil
			default:
				next.PendingPin = pin
			}
		}
		pinChanged = !bytes.Equal(next.ApprovedPin, cur.ApprovedPin) || !bytes.Equal(next.PendingPin, cur.PendingPin)
		enrolled := cur.ApprovedPin == nil && next.ApprovedPin != nil

		if _, err := tx.ExecContext(ctx, `UPDATE node_dns_identity SET
				reported_pin = $2, approved_pin = $3, pending_pin = $4, knot_version = $5, knot_tls = $6,
				csm_tcp_in_allow = $7, csm_firewall_active = $8, csm_ipv6_filtering = $9, state = $10, reason = $11,
				desired_generation = $12, applied_generation = $13, tls_listen_addresses = $14, csm_warnings = $15,
				reported_at = NOW(),
				pin_approved_at = CASE WHEN $16 THEN NOW() ELSE pin_approved_at END,
				pin_approved_by = CASE WHEN $16 THEN NULL ELSE pin_approved_by END
			WHERE node_id = $1`,
			nodeID, next.ReportedPin, next.ApprovedPin, next.PendingPin, next.KnotVersion, next.KnotTLS,
			next.CSMTCPInAllow, next.CSMFirewallActive, next.CSMIPv6Filtering, next.State, next.Reason,
			next.DesiredGeneration, next.AppliedGeneration, pq.Array(nonNilStrings(next.TLSListenAddresses)),
			pq.Array(nonNilStrings(next.CSMWarnings)), enrolled,
		); err != nil {
			return fmt.Errorf("store dns identity: %w", err)
		}
		// An agent that restarted or lost its state reports another applied
		// generation or state; the reconciler then checks whether the stored
		// snapshot must go out again.
		if next.AppliedGeneration != cur.AppliedGeneration || next.State != cur.State {
			if err := MarkDNSClusterNodeDirty(ctx, tx, nodeID); err != nil {
				return err
			}
		}
		if pinChanged {
			return r.trigger(ctx, tx, nodeID)
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("replace dns identity %s: %w", nodeID, err)
	}
	return pinChanged, nil
}

// ApprovePendingPin makes the node's pending pin its approved pin. It is
// refused with ErrDNSPinNotPending unless expectedPin is still the
// pending pin under the row lock, so an operator never approves a pin
// they have not seen. The pin move, its audit record and the reconcile
// trigger commit together or not at all.
func (r *NodeDNSIdentityRepo) ApprovePendingPin(ctx context.Context, nodeID, adminID uuid.UUID, expectedPin []byte) error {
	err := inTx(ctx, r.db, func(tx DBTX) error {
		var approved, pending []byte
		err := tx.QueryRowContext(ctx,
			`SELECT approved_pin, pending_pin FROM node_dns_identity WHERE node_id = $1 FOR UPDATE`, nodeID).
			Scan(&approved, &pending)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDNSPinNotPending
		}
		if err != nil {
			return fmt.Errorf("lock dns identity: %w", err)
		}
		if pending == nil || !bytes.Equal(pending, expectedPin) {
			return ErrDNSPinNotPending
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_dns_identity
			SET approved_pin = pending_pin, pending_pin = NULL, pin_approved_at = NOW(), pin_approved_by = $2
			WHERE node_id = $1`, nodeID, adminID); err != nil {
			return fmt.Errorf("approve pin: %w", err)
		}
		details, err := json.Marshal(map[string]any{"previous_pin": approved, "approved_pin": pending})
		if err != nil {
			return fmt.Errorf("encode audit details: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO audit_logs (user_id, role, action, resource_type, resource_id, details)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			adminID, models.RoleOwner, models.AuditUpdate, dnsPinApprovalAudit, nodeID.String(), details); err != nil {
			return fmt.Errorf("audit pin approval: %w", err)
		}
		return r.trigger(ctx, tx, nodeID)
	})
	if err != nil {
		return fmt.Errorf("approve dns pin for %s: %w", nodeID, err)
	}
	return nil
}

func (r *NodeDNSIdentityRepo) trigger(ctx context.Context, tx DBTX, nodeID uuid.UUID) error {
	if r.reconcile == nil {
		return nil
	}
	if err := r.reconcile(ctx, tx, nodeID); err != nil {
		return fmt.Errorf("trigger dns reconcile: %w", err)
	}
	return nil
}

// snapshotFromHeartbeat turns a heartbeat's identity into the stored
// snapshot, minus the pin approval columns. ipv4 and ipv6 are the node's
// operator-entered addresses.
func snapshotFromHeartbeat(id *panelv1.DNSClusterIdentity, ipv4, ipv6 string) *models.NodeDNSIdentity {
	if id == nil {
		return &models.NodeDNSIdentity{State: models.DNSIdentityStateUnavailable}
	}
	s := &models.NodeDNSIdentity{
		KnotVersion:       boundText(id.GetKnotVersion(), maxDNSVersionBytes),
		KnotTLS:           id.GetKnotTls(),
		CSMTCPInAllow:     id.GetCsmTcpInAllow(),
		CSMFirewallActive: id.GetCsmFirewallActive(),
		CSMIPv6Filtering:  id.GetCsmIpv6Filtering(),
		Reason:            boundText(id.GetReason(), maxDNSReasonBytes),
	}
	for _, w := range id.GetCsmWarnings() {
		if len(s.CSMWarnings) == maxDNSWarnings {
			break
		}
		if w = boundText(w, maxDNSWarningBytes); w != "" {
			s.CSMWarnings = append(s.CSMWarnings, w)
		}
	}
	// Invalid data leaves only the agent's diagnostics: no readiness, no
	// pin and no addresses.
	invalid := func(reason string) *models.NodeDNSIdentity {
		return &models.NodeDNSIdentity{
			KnotVersion: s.KnotVersion, CSMWarnings: s.CSMWarnings,
			State: models.DNSIdentityStateInvalid, Reason: reason,
		}
	}

	state, ok := dnsClusterStates[id.GetState()]
	if !ok {
		return invalid("unknown DNS cluster state")
	}
	s.State = state
	if pin := id.GetTlsPin(); len(pin) != 0 {
		if len(pin) != dnsPinBytes {
			return invalid(fmt.Sprintf("reported transfer pin is %d bytes, not %d bytes", len(pin), dnsPinBytes))
		}
		s.ReportedPin = bytes.Clone(pin)
	}
	if id.GetDesiredGeneration() > math.MaxInt64 || id.GetAppliedGeneration() > math.MaxInt64 {
		return invalid("reported generation out of range")
	}
	s.DesiredGeneration = int64(id.GetDesiredGeneration()) // #nosec G115 -- bounded above
	s.AppliedGeneration = int64(id.GetAppliedGeneration()) // #nosec G115 -- bounded above

	listen := id.GetTlsListenAddresses()
	if len(listen) > maxDNSListenAddresses {
		return invalid("more listen addresses reported than the node has")
	}
	entered := map[string]bool{}
	if a, err := models.ValidateNodeIPv4(ipv4); err == nil && a != "" {
		entered[a] = true
	}
	if a, err := models.ValidateNodeIPv6(ipv6); err == nil && a != "" {
		entered[a] = true
	}
	for _, a := range listen {
		// Exact canonical match: the panel never infers or rewrites an
		// address the agent claims to listen on.
		if !entered[a] {
			return invalid("reported listen address is not one of the node's addresses")
		}
		if !slices.Contains(s.TLSListenAddresses, a) {
			s.TLSListenAddresses = append(s.TLSListenAddresses, a)
		}
	}
	return s
}

// boundText makes agent text safe to store and show: valid UTF-8, no
// control characters (PostgreSQL rejects NUL in text), at most max bytes.
func boundText(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func scanDNSIdentity(row *sql.Row) (*models.NodeDNSIdentity, error) {
	var id models.NodeDNSIdentity
	var approvedAt sql.NullTime
	var approvedBy uuid.NullUUID
	if err := row.Scan(&id.NodeID, &id.ReportedPin, &id.ApprovedPin, &id.PendingPin, &id.KnotVersion, &id.KnotTLS,
		&id.CSMTCPInAllow, &id.CSMFirewallActive, &id.CSMIPv6Filtering, &id.State, &id.Reason,
		&id.DesiredGeneration, &id.AppliedGeneration, pq.Array(&id.TLSListenAddresses), pq.Array(&id.CSMWarnings),
		&id.ReportedAt, &approvedAt, &approvedBy); err != nil {
		return nil, err
	}
	if approvedAt.Valid {
		id.PinApprovedAt = &approvedAt.Time
	}
	if approvedBy.Valid {
		id.PinApprovedBy = &approvedBy.UUID
	}
	return &id, nil
}
