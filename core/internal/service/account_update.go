package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type UpdateAccountInput struct {
	MainDomain               string
	Status                   string
	PlanID                   *uuid.UUID
	OverrideDiskSpaceMB      *int64
	OverrideBandwidthMB      *int64
	OverrideMaxDomains       *int
	OverrideMaxSubdomains    *int
	OverrideMaxEmailAccounts *int
	OverrideMaxDatabases     *int
}

// UpdateAccount commits settings, plan and status together so a refused
// activation cannot leave a partially applied account edit.
func (s *AccountService) UpdateAccount(ctx context.Context, accountID uuid.UUID, input UpdateAccountInput, owner bool) (*models.Account, error) {
	account, _, err := s.withAccountUpdate(ctx, accountID, LockAccountForChange, func(tx *sql.Tx, account *models.Account) ([]Event, error) {
		if input.MainDomain != "" {
			account.MainDomain = input.MainDomain
		}
		managed, err := repo.NewAccountRepo(tx).BillingManaged(ctx, account)
		if err != nil {
			return nil, err
		}
		if !managed {
			account.OverrideDiskSpaceMB = input.OverrideDiskSpaceMB
			account.OverrideBandwidthMB = input.OverrideBandwidthMB
			account.OverrideMaxDomains = input.OverrideMaxDomains
		}
		account.OverrideMaxSubdomains = input.OverrideMaxSubdomains
		account.OverrideMaxEmailAccounts = input.OverrideMaxEmailAccounts
		account.OverrideMaxDatabases = input.OverrideMaxDatabases
		if err := repo.NewAccountRepo(tx).Update(ctx, account); err != nil {
			return nil, fmt.Errorf("update account settings: %w", err)
		}
		events := []Event{{Type: EventAccountUpdated}}
		if input.PlanID != nil {
			_, addrs, err := changeAccountPlan(ctx, tx, account, *input.PlanID, owner)
			if err != nil {
				return nil, err
			}
			if addrs.Changed {
				events = append(events, Event{Type: EventAccountAddressChanged, PreviousIPs: addrs.Previous})
			}
		}
		if input.Status != "" {
			changed, err := setAccountStatus(ctx, tx, account, input.Status, owner)
			if err != nil {
				return nil, err
			}
			if changed {
				events = append(events, Event{Type: EventTenantStatusChanged})
			}
		}
		return events, nil
	})
	return account, err
}

// EditAccount applies edit to the locked account and emits the committed row
// as an account update. edit writes only the columns it changes. A running
// restore or migration refuses it with ErrAccountBusy.
func (s *AccountService) EditAccount(ctx context.Context, accountID uuid.UUID, edit func(*repo.AccountRepo, *models.Account) error) (*models.Account, error) {
	account, _, err := s.withAccountUpdate(ctx, accountID, LockAccountForChange, func(tx *sql.Tx, account *models.Account) ([]Event, error) {
		if err := edit(repo.NewAccountRepo(tx), account); err != nil {
			return nil, err
		}
		return []Event{{Type: EventAccountUpdated}}, nil
	})
	return account, err
}

// LockAccountForChange locks the account row for an owner, reseller or tenant
// change, which a running full restore, node migration or database cluster
// migration refuses with ErrAccountBusy: the job suspended the tenant and is
// rewriting its data, so a change now is lost or undoes the suspension. The
// lock lasts until tx ends.
func LockAccountForChange(ctx context.Context, tx *sql.Tx, accountID uuid.UUID) (*models.Account, error) {
	account, err := lockAccount(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	// Job claims lock this row before inserting their running record. Read
	// them in a later statement so a lock wait cannot hide that job.
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM backup_restores WHERE tenant_id=$1 AND status='running') OR
		EXISTS (SELECT 1 FROM account_migrations WHERE account_id=$1 AND status='running') OR
		EXISTS (SELECT 1 FROM db_cluster_migrations WHERE account_id=$1 AND status='running')`, accountID).Scan(&busy); err != nil {
		return nil, fmt.Errorf("check account jobs: %w", err)
	}
	if busy {
		return nil, ErrAccountBusy
	}
	return account, nil
}

// lockAccount is LockAccountForChange without the job check, for the job
// that holds the account.
func lockAccount(ctx context.Context, tx *sql.Tx, accountID uuid.UUID) (*models.Account, error) {
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("lock account %s: %w", accountID, err)
	}
	if account == nil || account.Status == models.StatusDeleted {
		return nil, ErrAccountNotFound
	}
	return account, nil
}

func (s *AccountService) withAccountUpdate(ctx context.Context, accountID uuid.UUID,
	lock func(context.Context, *sql.Tx, uuid.UUID) (*models.Account, error),
	update func(*sql.Tx, *models.Account) ([]Event, error),
) (*models.Account, *models.User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin account update: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "roll back account update", "account_id", accountID, "error", err)
		}
	}()
	account, err := lock(ctx, tx, accountID)
	if err != nil {
		return nil, nil, err
	}
	events, err := update(tx, account)
	if err != nil {
		return nil, nil, err
	}
	// Reload before commit so a read failure rolls back the writes and
	// events carry the final persisted state, including database timestamps.
	account, err = repo.NewAccountRepo(tx).FindByID(ctx, accountID)
	if err != nil {
		return nil, nil, fmt.Errorf("reload account %s: %w", accountID, err)
	}
	user, err := repo.NewUserRepo(tx).FindByID(ctx, account.UserID)
	if err != nil {
		return nil, nil, fmt.Errorf("load account %s user: %w", accountID, err)
	}
	if user == nil {
		return nil, nil, ErrAccountNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit account update: %w", err)
	}
	if s.events != nil {
		for _, e := range events {
			e.AccountID, e.Account, e.User = accountID, account, user
			if e.Type == EventAccountAddressChanged {
				e.NodeID, e.PreviousNodeID = account.NodeID, account.NodeID
			}
			s.events.Emit(ctx, e)
		}
	}
	return account, user, nil
}

// AssignStaticPlan updates both plan references inside the billing transaction.
// The caller holds the account lock and validates the integration grant.
func AssignStaticPlan(ctx context.Context, tx *sql.Tx, a *models.Account, id uuid.UUID) error {
	if a.Kind != models.KindStatic {
		return ErrPlanKindMismatch
	}
	_, _, err := changeAccountPlan(ctx, tx, a, id, false)
	return err
}

// changeAccountPlan also reports whether the account's dedicated
// addresses changed with the plan.
func changeAccountPlan(ctx context.Context, tx *sql.Tx, account *models.Account, planID uuid.UUID, owner bool) (*models.Plan, DedicatedIPChange, error) {
	plan, err := repo.NewPlanRepo(tx).FindByID(ctx, planID)
	if err != nil {
		return nil, DedicatedIPChange{}, fmt.Errorf("load account plan: %w", err)
	}
	if plan == nil {
		return nil, DedicatedIPChange{}, ErrPlanNotFound
	}
	// Resellers may keep an owner-assigned plan, but cannot switch to one
	// they do not own. Decide from the locked row, not an earlier snapshot.
	change := account.PlanID == nil || *account.PlanID != planID
	if !owner && change && (plan.CreatedBy == nil || *plan.CreatedBy != account.ResellerID) {
		return nil, DedicatedIPChange{}, ErrPlanNotAssignable
	}
	if plan.Kind != account.Kind {
		return nil, DedicatedIPChange{}, ErrPlanKindMismatch
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET plan_id=$2, updated_at=NOW() WHERE id=$1`, account.ID, planID); err != nil {
		return nil, DedicatedIPChange{}, fmt.Errorf("set account plan: %w", repo.AccountPlacementError(err))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET plan_id=$2, updated_at=NOW() WHERE id=$1`, account.UserID, planID); err != nil {
		return nil, DedicatedIPChange{}, fmt.Errorf("set account user plan: %w", err)
	}
	account.PlanID = &planID
	// Moving to a dedicated-IP plan needs a free address. Keeping the plan
	// does not, so an account on it can still be edited while none is free.
	addrs, err := SyncDedicatedIPs(ctx, tx, account, change)
	if err != nil {
		return nil, DedicatedIPChange{}, err
	}
	return plan, addrs, nil
}

func setAccountStatus(ctx context.Context, tx *sql.Tx, account *models.Account, status string, owner bool) (bool, error) {
	reason := ""
	if !owner {
		if account.Status == status {
			return false, nil
		}
		if status == models.StatusActive {
			if account.Status != models.StatusSuspended || account.SuspensionReason != models.SuspensionReasonReseller {
				return false, ErrSuspensionNotOwned
			}
		} else {
			if account.Status != models.StatusActive {
				return false, ErrSuspensionNotOwned
			}
			reason = models.SuspensionReasonReseller
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET status=$2, suspension_reason=$3, updated_at=NOW()
		WHERE id=$1`, account.ID, status, reason); err != nil {
		return false, fmt.Errorf("set account status: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET status=$2, updated_at=NOW() WHERE id=$1`, account.UserID, status); err != nil {
		return false, fmt.Errorf("set account user status: %w", err)
	}
	account.Status, account.SuspensionReason = status, reason
	return true, nil
}
