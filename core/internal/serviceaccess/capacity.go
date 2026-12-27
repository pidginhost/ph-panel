package serviceaccess

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// CheckCapacity quotes only a known destination. This read does not
// reserve a slot or replace placement and agent checks at provision time.
func (s *Accounts) CheckCapacity(ctx context.Context, c *models.ServiceClient, ref string, l Limits, selected *uuid.UUID) error {
	ids, plan, err := Allocation(ctx, s.DB, c)
	if err != nil {
		return err
	}
	if selected != nil {
		if err := checkPlan(ctx, s.DB, c, *selected, l); err != nil {
			return err
		}
	} else if !l.valid(plan) {
		return InvalidLimits
	}
	if len(ids) != 1 {
		return NoCapacity
	}
	if ref != "" {
		if !Identifier.MatchString(ref) {
			return Refusal("invalid_identifier")
		}
		var node uuid.UUID
		err := s.DB.QueryRowContext(ctx, `SELECT a.node_id FROM service_accounts s JOIN accounts a ON a.id=s.account_id
 WHERE s.client_id=$1 AND s.ref=$2 AND a.node_id IS NOT NULL`, c.ID, ref).Scan(&node)
		if errors.Is(err, sql.ErrNoRows) {
			return Missing
		}
		if err != nil {
			return err
		}
		if node != ids[0] {
			return NoCapacity
		}
	}
	n, err := repo.NewNodeRepo(s.DB).FindByID(ctx, ids[0])
	if err != nil {
		return err
	}
	if n == nil || !n.Hosts(models.KindStatic) {
		return NoCapacity
	}
	if ref != "" {
		// Upgrades occupy the account's existing slot.
		copyNode := *n
		copyNode.MaxAccounts = 0
		n = &copyNode
	}
	if err := service.CheckPlacement(ctx, s.DB, n, models.KindStatic); err != nil {
		if errors.Is(err, service.ErrNoEligibleNode) {
			return NoCapacity
		}
		return err
	}
	h, err := repo.NewNodeHealthRepo(s.DB).Get(ctx, n.ID)
	if err != nil {
		return err
	}
	if (ref == "" && h.StaticOrdersPaused()) || !fitsStaticStorage(h, l.DiskMB, time.Now()) {
		return NoCapacity
	}
	return nil
}

func fitsStaticStorage(h *models.NodeHealth, mb int64, now time.Time) bool {
	const reserve = 1 << 30
	if h == nil || h.StorageObservedAt == nil || h.StorageObservedAt.Before(h.ReceivedAt) || h.StorageObservedAt.After(now) || !h.StorageObservedAt.After(now.Add(-2*time.Minute)) || mb < 1 || mb > math.MaxInt64/(4<<20) {
		return false
	}
	disk := uint64(mb) << 20
	seen := map[string]bool{}
	// Earlier versions are in the homes there, and count as the customer's.
	inHomes := h.HasCapability(models.StaticRevisionsCapability)
	for _, v := range h.OrderVolumes() {
		if v.Unavailable || (v.UsedInodes > 0 && v.FreeInodes == 0) {
			return false
		}
		need := uint64(reserve)
		for _, role := range v.Roles {
			if seen[role] {
				return false
			}
			seen[role] = true
			switch role {
			case "releases":
				if inHomes {
					continue
				}
				if len(v.Roles) != 1 {
					return false
				}
				// Match the agent's checkReleaseSpace. Managed publishes serialize
				// per account. Only the candidate is bounded by the extraction
				// limit plus allocation overhead, as live files can be edited.
				const candidate = uint64(staticsite.MaxExtractedBytes) + (256 << 20)
				need += 2*disk + min(disk, candidate)
			case "homes":
				need += disk
			case "system", "uploads":
			default:
				return false
			}
		}
		if v.AvailableBytes < need {
			return false
		}
	}
	return seen["system"] && seen["homes"] && seen["uploads"] && (inHomes || seen["releases"])
}
