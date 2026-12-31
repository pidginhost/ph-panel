// Package serviceaccess maps billing references to static accounts.
package serviceaccess

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var Identifier = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

type Refusal string

func (r Refusal) Error() string { return string(r) }

const (
	Missing       Refusal = "account_not_found"
	NoCapacity    Refusal = "no_capacity"
	InvalidLimits Refusal = "invalid_limits"
	RefUsed       Refusal = "ref_used"
	Mismatch      Refusal = "owner_mismatch"
	RemovalLimit  Refusal = "removal_limit"
	Busy          Refusal = "busy"
	// HoldsNameservers refuses removing the zone of the fleet nameservers.
	HoldsNameservers Refusal = "zone_holds_nameservers"
)

type Limits struct {
	Sites       int64 `json:"sites"`
	DiskMB      int64 `json:"disk_mb"`
	BandwidthMB int64 `json:"bandwidth_mb"`
}

func (l Limits) valid(p *models.Plan) bool {
	if l.Sites < 1 || l.Sites > math.MaxInt32 || l.DiskMB < 1 || l.BandwidthMB < 1 || l.DiskMB > math.MaxInt64/(1<<20) {
		return false
	}
	return p == nil || (p.MaxDomains == 0 || l.Sites <= int64(p.MaxDomains)) && (p.DiskSpaceMB == 0 || l.DiskMB <= p.DiskSpaceMB) && (p.BandwidthMB == 0 || l.BandwidthMB <= p.BandwidthMB)
}

type Node struct {
	Hostname string  `json:"hostname"`
	IPv4     *string `json:"ipv4"`
	IPv6     *string `json:"ipv6"`
}
type Operation struct {
	Name      string    `json:"name"`
	Started   time.Time `json:"started_at"`
	LastError string    `json:"last_error"`
}
type View struct {
	Traffic       []models.Traffic `json:"traffic,omitempty"`
	PlanID        uuid.UUID        `json:"plan_id,omitzero"`
	DefaultPlanID uuid.UUID        `json:"default_plan_id,omitzero"`
	Ref           string           `json:"ref"`
	State         string           `json:"state"`
	Operation     *Operation       `json:"operation"`
	Suspension    *string          `json:"suspension"`
	Limits        Limits           `json:"limits"`
	Usage         Limits           `json:"usage"`
	Node          *Node            `json:"node"`
	ID            uuid.UUID        `json:"-"`
	Owner         string           `json:"-"`
}
type Accounts struct {
	DB   *sql.DB
	Wake func()
}

func (s *Accounts) wake() {
	if s.Wake != nil {
		s.Wake()
	}
}
func Rollback(tx *sql.Tx) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		slog.Error("service rollback", "error", err)
	}
}

// Allocation checks current ownership and returns the node scope and quota ceiling.
func Allocation(ctx context.Context, db repo.DBTX, c *models.ServiceClient) ([]uuid.UUID, *models.Plan, error) {
	direct := c.OwnerID != uuid.Nil
	hasNode, hasReseller := c.NodeID != uuid.Nil, c.ResellerID != uuid.Nil
	if direct != hasNode || direct == hasReseller {
		return nil, nil, Refusal("invalid_provider")
	}
	u, err := repo.NewUserRepo(db).FindByID(ctx, c.ProviderID())
	if err != nil {
		return nil, nil, err
	}
	if direct {
		if u == nil || u.Status != models.StatusActive || u.Role != models.RoleOwner {
			return nil, nil, Refusal("invalid_provider")
		}
	} else if u == nil || u.Status != models.StatusActive || u.Role != models.RoleReseller {
		return nil, nil, Refusal("reseller_unavailable")
	}
	p, err := repo.NewPlanRepo(db).FindByID(ctx, c.PlanID)
	if err != nil {
		return nil, nil, err
	}
	if p == nil || p.Kind != models.KindStatic || (p.CreatedBy == nil || *p.CreatedBy != u.ID) {
		return nil, nil, Refusal("plan_not_assignable")
	}

	if direct {
		// Never translate an absent node into an unrestricted allocation.
		// Placement also checks live capabilities, heartbeat and capacity.
		return []uuid.UUID{c.NodeID}, p, nil
	}
	ids, ok := u.NodeAllocation()
	if !ok {
		return nil, nil, NoCapacity
	}
	if u.PlanID == nil {
		return ids, nil, nil
	}
	ceiling, err := repo.NewPlanRepo(db).FindByID(ctx, *u.PlanID)
	if err != nil {
		return nil, nil, err
	}
	if ceiling == nil {
		return nil, nil, InvalidLimits
	}
	return ids, ceiling, nil
}
func (s *Accounts) Get(ctx context.Context, c *models.ServiceClient, ref string) (*View, error) {
	var v View
	var traffic []byte
	var op Operation
	var node Node
	var reason string
	err := s.DB.QueryRowContext(ctx, `SELECT s.ref,s.owner,s.original_id,a.plan_id,
 CASE WHEN s.removed_at IS NOT NULL THEN 'removed' WHEN s.wanted='removed' THEN 'removing'
 WHEN s.account_id IS NULL THEN 'removed' WHEN s.operation='create' THEN 'provisioning'
 WHEN a.billing_hold OR a.status='suspended' THEN 'suspended' ELSE 'active' END,
 s.operation,COALESCE(s.operation_started_at,s.created_at),s.operation_error,
 CASE WHEN a.status='suspended' THEN CASE
 WHEN EXISTS(SELECT 1 FROM backup_restores WHERE tenant_id=a.id AND status='running')
 OR EXISTS(SELECT 1 FROM account_migrations WHERE account_id=a.id AND status='running') THEN 'maintenance'
 ELSE COALESCE(NULLIF(a.suspension_reason,''),'owner') END ELSE '' END,
 COALESCE(a.override_max_domains,s.sites),COALESCE(a.override_disk_space_mb,s.disk_mb),COALESCE(a.override_bandwidth_mb,s.bandwidth_mb),
 (SELECT count(*) FROM static_sites x JOIN domains d ON d.id=x.domain_id WHERE d.account_id=a.id AND d.status!='deleted'),
 COALESCE(a.disk_used_mb,0),COALESCE(a.bandwidth_used_mb,0),
 COALESCE((SELECT jsonb_agg(jsonb_build_object('month',m.month,'bytes',m.used_bytes,'sites',
 CASE WHEN m.month=to_char(now() AT TIME ZONE 'UTC','YYYY-MM') THEN
 COALESCE((SELECT jsonb_object_agg(site.name,site.total) FROM (
 SELECT d.name,sum(t.value::bigint) AS total
 FROM jsonb_each_text(m.sites) t
 JOIN domains n ON n.name=t.key AND n.account_id=a.id AND n.status!='deleted'
 JOIN domains d ON d.id=COALESCE(n.alias_target_domain_id,n.id) AND d.account_id=a.id AND d.status!='deleted'
 JOIN static_sites x ON x.domain_id=d.id
 GROUP BY d.name) site),'{}'::jsonb)
 ELSE '{}'::jsonb END) ORDER BY m.month DESC)
 FROM account_traffic m WHERE m.account_id=a.id
 AND m.month>=to_char((now() AT TIME ZONE 'UTC')-interval '11 months','YYYY-MM')), '[]'::jsonb),
 COALESCE(n.hostname,''),NULLIF(n.ip_address,''),NULLIF(n.ipv6_address,'')
 FROM service_accounts s LEFT JOIN accounts a ON a.id=s.account_id LEFT JOIN nodes n ON n.id=a.node_id
 WHERE s.client_id=$1 AND s.ref=$2 AND (s.removed_at IS NULL OR s.removed_at>=now()-interval '30 days')`, c.ID, ref).Scan(
		&v.Ref, &v.Owner, &v.ID, &v.PlanID, &v.State, &op.Name, &op.Started, &op.LastError, &reason, &v.Limits.Sites, &v.Limits.DiskMB, &v.Limits.BandwidthMB, &v.Usage.Sites, &v.Usage.DiskMB, &v.Usage.BandwidthMB, &traffic, &node.Hostname, &node.IPv4, &node.IPv6)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Missing
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(traffic, &v.Traffic); err != nil {
		return nil, err
	}
	if c.OwnerID != uuid.Nil {
		v.DefaultPlanID = c.PlanID
	} else {
		v.PlanID = uuid.Nil
	}
	if node.Hostname != "" {
		v.Node = &node
	}
	if op.Name != "" {
		v.Operation = &op
	}
	if reason != "" {
		v.Suspension = &reason
	}
	return &v, nil
}
func (s *Accounts) existing(ctx context.Context, c *models.ServiceClient, ref, owner string) (*View, error) {
	v, err := s.Get(ctx, c, ref)
	if errors.Is(err, Missing) {
		var used bool
		if err := s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM service_accounts WHERE client_id=$1 AND ref=$2)", c.ID, ref).Scan(&used); err != nil {
			return nil, err
		}
		if !used {
			return nil, nil
		}
		v, err = s.Get(ctx, c, ref)
		if errors.Is(err, Missing) {
			return nil, RefUsed
		}
	}
	if err != nil {
		return nil, err
	}
	if v.State == "removing" || v.State == "removed" {
		return nil, RefUsed
	}
	if v.Owner != owner {
		return nil, Mismatch
	}
	return v, nil
}
func (s *Accounts) Ensure(ctx context.Context, c *models.ServiceClient, ref, owner string, l Limits) (*View, bool, error) {
	return s.EnsurePlan(ctx, c, ref, owner, l, nil)
}

func (s *Accounts) EnsurePlan(ctx context.Context, c *models.ServiceClient, ref, owner string, l Limits, selected *uuid.UUID) (*View, bool, error) {
	return s.EnsureContact(ctx, c, ref, owner, l, selected, nil)
}

func (s *Accounts) EnsureContact(ctx context.Context, c *models.ServiceClient, ref, owner string, l Limits, selected *uuid.UUID, contact *models.AccountContact) (*View, bool, error) {
	if contact != nil && !contact.Normalize(true) {
		return nil, false, Refusal("invalid_contact")
	}
	if !Identifier.MatchString(ref) || !Identifier.MatchString(owner) {
		return nil, false, Refusal("invalid_identifier")
	}
	if v, err := s.existing(ctx, c, ref, owner); err != nil || v != nil {
		return v, false, err
	}
	ids, p, err := Allocation(ctx, s.DB, c)
	if err != nil {
		return nil, false, err
	}
	planID := c.PlanID
	if selected != nil {
		planID = *selected
		if err := checkPlan(ctx, s.DB, c, planID, l); err != nil {
			return nil, false, err
		}
	} else if !l.valid(p) {
		return nil, false, InvalidLimits
	}
	for range 4 {
		// 55 random bits from a lowercase, username-safe alphabet.
		name := "s" + strings.ToLower(rand.Text()[:11])
		input := service.CreateAccountInput{Username: name, Email: name + "@service.invalid", Password: rand.Text(), PlanID: &planID, ResellerID: c.ProviderID(), AllowedNodeIDs: ids}
		if contact != nil {
			input.Contact = *contact
		}
		input.BeforeCommit = func(ctx context.Context, tx *sql.Tx, a *models.Account) error {
			if a.Kind != models.KindStatic || a.NodeID == nil {
				return NoCapacity
			}
			// The node may have crossed the threshold after checkout.
			// Replays of an existing reference return before account creation.
			health, err := repo.NewNodeHealthRepo(nil).GetTx(ctx, tx, *a.NodeID)
			if err != nil {
				return err
			}
			if health.StaticOrdersPaused() {
				return NoCapacity
			}
			if c.OwnerID != uuid.Nil {
				if err := checkPlan(ctx, tx, c, planID, l); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE users SET plan_id=$2 WHERE id=$1", a.UserID, planID); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_accounts(client_id,ref,owner,account_id,original_id,node_id,username,sites,disk_mb,bandwidth_mb,operation,operation_started_at,next_attempt_at)
   VALUES($1,$2,$3,$4,$4,$5,$6,$7,$8,$9,'create',now(),now())`, c.ID, ref, owner, a.ID, *a.NodeID, name, l.Sites, l.DiskMB, l.BandwidthMB); err != nil {
				return err
			}
			return saveLimits(ctx, tx, a, l)
		}
		_, _, err = service.NewAccountService(s.DB, nil, nil).CreateAccount(ctx, input)
		if err == nil {
			s.wake()
			v, e := s.Get(ctx, c, ref)
			return v, true, e
		}
		var pe *pq.Error
		collision := errors.As(err, &pe) && pe.Code == "23505"
		if !collision && !errors.Is(err, service.ErrNoEligibleNode) {
			return nil, false, err
		}
		if v, e := s.existing(ctx, c, ref, owner); v != nil || e != nil {
			return v, false, e
		}
		if !collision {
			return nil, false, NoCapacity
		}
	}
	return nil, false, fmt.Errorf("could not allocate service username")
}
func saveLimits(ctx context.Context, tx *sql.Tx, a *models.Account, l Limits) error {
	_, err := tx.ExecContext(ctx, `UPDATE accounts SET override_max_domains=$2,override_disk_space_mb=$3,override_bandwidth_mb=$4,updated_at=now() WHERE id=$1`, a.ID, l.Sites, l.DiskMB, l.BandwidthMB)
	if err == nil && a.Status == models.StatusSuspended && a.SuspensionReason == models.SuspensionReasonBandwidth && a.BandwidthUsedMB <= l.BandwidthMB {
		_, err = service.LiftBandwidthSuspension(ctx, tx, a)
	}
	return err
}
