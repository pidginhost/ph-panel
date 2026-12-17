package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// UpdatePlan changes a plan and its members' allocations atomically. Only
// an explicit owner edit may change the dedicated IP setting.
func (s *AccountService) UpdatePlan(ctx context.Context, plan *models.Plan, dedicated *bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin plan update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// FOR UPDATE conflicts with the foreign key check when an account joins
	// the plan. A concurrent join either appears below or sees the new flag.
	var before bool
	err = tx.QueryRowContext(ctx, "SELECT dedicated_ip FROM plans WHERE id=$1 FOR UPDATE", plan.ID).Scan(&before)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPlanNotFound
	}
	if err != nil {
		return fmt.Errorf("lock plan: %w", err)
	}
	plan.DedicatedIP = before
	if dedicated != nil {
		plan.DedicatedIP = *dedicated
	}
	if err := repo.NewPlanRepo(tx).Update(ctx, plan); err != nil {
		return fmt.Errorf("update plan: %w", err)
	}

	var updates []Event
	if before != plan.DedicatedIP {
		updates, err = syncPlanAddresses(ctx, tx, plan.ID)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plan update: %w", err)
	}
	if s.events != nil {
		for _, e := range updates {
			s.events.Emit(ctx, Event{Type: EventAccountUpdated, AccountID: e.AccountID, Account: e.Account, User: e.User})
			s.events.Emit(ctx, e)
		}
	}
	return nil
}

func syncPlanAddresses(ctx context.Context, tx *sql.Tx, planID uuid.UUID) ([]Event, error) {
	// Account edits can hold the account while referencing the plan. Do
	// not wait in the opposite order.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM accounts WHERE plan_id=$1 AND status!='deleted' ORDER BY id FOR UPDATE NOWAIT`, planID)
	if err != nil {
		return nil, planLockError(err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read plan member: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, planLockError(err)
	}

	var updates []Event
	for _, id := range ids {
		account, err := LockAccountForChange(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		change, err := SyncDedicatedIPs(ctx, tx, account, true)
		if err != nil {
			return nil, err
		}
		if !change.Changed {
			continue
		}
		user, err := repo.NewUserRepo(tx).FindByID(ctx, account.UserID)
		if err != nil {
			return nil, fmt.Errorf("load plan member login: %w", err)
		}
		if user == nil {
			return nil, ErrAccountNotFound
		}
		updates = append(updates, Event{Type: EventAccountAddressChanged, AccountID: id, Account: account, User: user,
			NodeID: account.NodeID, PreviousNodeID: account.NodeID, PreviousIPs: change.Previous})
	}
	return updates, nil
}

func planLockError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return ErrAccountBusy
	}
	return fmt.Errorf("lock plan members: %w", err)
}
