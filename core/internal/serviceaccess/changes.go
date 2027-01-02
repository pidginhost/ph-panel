package serviceaccess

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func (s *Accounts) SetLimits(ctx context.Context, c *models.ServiceClient, ref string, l Limits) (*View, error) {
	return s.SetLimitsInPlan(ctx, c, ref, l, nil)
}
func (s *Accounts) SetLimitsInPlan(ctx context.Context, c *models.ServiceClient, ref string, l Limits, selected *uuid.UUID) (*View, error) {
	_, p, err := Allocation(ctx, s.DB, c)
	if err != nil {
		return nil, err
	}
	if c.OwnerID == uuid.Nil && selected != nil {
		return nil, PlanNotAssignable
	}
	if c.OwnerID == uuid.Nil && !l.valid(p) {
		return nil, InvalidLimits
	}
	return s.change(ctx, c, ref, "limits", &l, selected)
}
func (s *Accounts) SetBillingHold(ctx context.Context, c *models.ServiceClient, ref string, held bool) (*View, error) {
	op := "activate"
	if held {
		op = "suspend"
	}
	return s.change(ctx, c, ref, op, nil, nil)
}
func (s *Accounts) Remove(ctx context.Context, c *models.ServiceClient, ref string) (*View, error) {
	return s.change(ctx, c, ref, "remove", nil, nil)
}

// CountRemoval serializes the rolling hour across workers, in the mutation's transaction.
func CountRemoval(ctx context.Context, tx *sql.Tx, id uuid.UUID, what string) error {
	var accounts, sites, count int
	if err := tx.QueryRowContext(ctx, "SELECT removals_per_hour,site_removals_per_hour FROM service_clients WHERE id=$1 FOR UPDATE", id).Scan(&accounts, &sites); err != nil {
		return err
	}
	limit := accounts
	if what == "site" {
		limit = sites
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM service_removals WHERE client_id=$1 AND what=$2 AND at>now()-interval '1 hour'", id, what).Scan(&count); err != nil {
		return err
	}
	if count >= limit {
		return RemovalLimit
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO service_removals(client_id,what) VALUES($1,$2)", id, what)
	return err
}
func (s *Accounts) change(ctx context.Context, c *models.ServiceClient, ref, op string, l *Limits, selected *uuid.UUID) (*View, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer Rollback(tx)
	var id uuid.UUID
	var wanted string
	err = tx.QueryRowContext(ctx, `SELECT original_id,wanted FROM service_accounts WHERE client_id=$1 AND ref=$2 AND (removed_at IS NULL OR removed_at>=now()-interval '30 days') FOR UPDATE`, c.ID, ref).Scan(&id, &wanted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Missing
	}
	if err != nil {
		return nil, err
	}
	if wanted == "removed" {
		if op != "remove" {
			return nil, RefUsed
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return s.Get(ctx, c, ref)
	}
	a, err := service.LockAccountForChange(ctx, tx, id)
	if errors.Is(err, service.ErrAccountBusy) {
		return nil, Busy
	}
	if err != nil {
		return nil, err
	}
	switch op {
	case "limits":
		if c.OwnerID != uuid.Nil {
			if selected == nil {
				selected = a.PlanID
			}
			if selected == nil {
				return nil, PlanNotAssignable
			}
			if err = checkPlan(ctx, tx, c, *selected, *l); err != nil {
				return nil, err
			}
			if a.PlanID == nil || *a.PlanID != *selected {
				if err = service.AssignStaticPlan(ctx, tx, a, *selected); err != nil {
					return nil, err
				}
			}
		}
		if err = saveLimits(ctx, tx, a, *l); err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE service_accounts SET sites=$2,disk_mb=$3,bandwidth_mb=$4 WHERE account_id=$1`, id, l.Sites, l.DiskMB, l.BandwidthMB)
		}
	case "remove":
		// The worker would refuse it on every attempt, with the account
		// already on hold.
		err = repo.CheckNameserverZones(ctx, tx, uuid.Nil, id)
		if errors.Is(err, repo.ErrZoneHoldsNameservers) {
			return nil, HoldsNameservers
		}
		if err != nil {
			return nil, err
		}
		if err = CountRemoval(ctx, tx, c.ID, "account"); err != nil {
			return nil, err
		}
		wanted = "removed"
		_, err = tx.ExecContext(ctx, "UPDATE accounts SET billing_hold=true WHERE id=$1", id)
	default:
		wanted = "active"
		if op == "suspend" {
			wanted = "suspended"
		}
		_, err = tx.ExecContext(ctx, "UPDATE accounts SET billing_hold=$2 WHERE id=$1", id, wanted == "suspended")
	}
	if err != nil {
		return nil, err
	}
	// A new generation invalidates completion of an in-flight call, without
	// letting a second worker race that call on the node.
	_, err = tx.ExecContext(ctx, `UPDATE service_accounts SET node_id=$2,wanted=$3,
 operation=CASE WHEN operation='create' AND $4!='remove' THEN 'create' ELSE $4 END,
 operation_started_at=clock_timestamp(),updated_at=clock_timestamp(),next_attempt_at=now(),
 attempts=0,operation_error='' WHERE account_id=$1`, id, a.NodeID, wanted, op)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.wake()
	return s.Get(ctx, c, ref)
}
