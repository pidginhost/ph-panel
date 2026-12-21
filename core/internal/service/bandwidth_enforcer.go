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

// BandwidthEnforcingUsageWriter preserves the normal tenant_usage
// column updates and suspends active accounts once their monthly
// bandwidth counter exceeds the effective plan or account override. It
// lifts that suspension once a report is back under the cap, which
// happens when the agent's monthly counter resets or the cap is raised.
type BandwidthEnforcingUsageWriter struct {
	db       *sql.DB
	accounts *repo.AccountRepo
	events   *EventDispatcher
	logger   *slog.Logger
}

func NewBandwidthEnforcingUsageWriter(db *sql.DB, events *EventDispatcher, logger *slog.Logger) *BandwidthEnforcingUsageWriter {
	if logger == nil {
		logger = slog.Default()
	}
	return &BandwidthEnforcingUsageWriter{
		db:       db,
		accounts: repo.NewAccountRepo(db),
		events:   events,
		logger:   logger,
	}
}

// AccountHome places accountID relative to the reporting node so the
// control channel can drop figures about tenants homed elsewhere.
func (w *BandwidthEnforcingUsageWriter) AccountHome(ctx context.Context, nodeID, accountID uuid.UUID) (models.ResourceHome, error) {
	return w.accounts.AccountHome(ctx, nodeID, accountID)
}

func (w *BandwidthEnforcingUsageWriter) UpdateDiskUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	return w.accounts.UpdateDiskUsed(ctx, nodeID, accountID, mb)
}

func (w *BandwidthEnforcingUsageWriter) UpdateRedisUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	return w.accounts.UpdateRedisUsed(ctx, nodeID, accountID, mb)
}

// UpdateBandwidthUsed records the figure the agent on nodeID reported
// and suspends the account when it is over its cap, or lifts the
// enforcer's own suspension when it is no longer over. Every step is
// bound to nodeID: a node can only move the counter, and so change the
// account's status, for an account homed on it.
func (w *BandwidthEnforcingUsageWriter) UpdateBandwidthUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	return w.updateBandwidth(ctx, nodeID, accountID, mb, nil)
}

// The integer MiB column remains the comparison key for older quota and
// downgrade checks. Rounding up makes > cap equivalent to testing bytes.
func (w *BandwidthEnforcingUsageWriter) UpdateTraffic(ctx context.Context, nodeID, accountID uuid.UUID, t models.Traffic) error {
	mb := t.Bytes >> 20
	if t.Bytes%(1<<20) != 0 {
		mb++
	}
	return w.updateBandwidth(ctx, nodeID, accountID, mb, &t)
}

func (w *BandwidthEnforcingUsageWriter) updateBandwidth(ctx context.Context, nodeID, accountID uuid.UUID, mb int64, sample *models.Traffic) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bandwidth update: %w", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			w.logger.ErrorContext(ctx, "roll back bandwidth update", "error", err)
		}
	}()
	// The scoped counter write locks the account until enforcement commits.
	// A separate read/check followed by SuspendAccount can suspend an account
	// that moved to another node between those operations.
	accounts := repo.NewAccountRepo(tx)
	// Serialize all meter formats against the same placement and account.
	var locked uuid.UUID
	if err := tx.QueryRowContext(ctx, "SELECT id FROM accounts WHERE id=$1 AND node_id=$2 AND status!='deleted' FOR UPDATE", accountID, nodeID).Scan(&locked); err != nil {
		return err
	}
	apply, err := recordTraffic(ctx, tx, accountID, sample)
	if err != nil {
		return err
	}
	if !apply {
		return commitBandwidthUpdate(tx)
	}
	if err := accounts.UpdateBandwidthUsed(ctx, nodeID, accountID, mb); err != nil {
		return err
	}
	account, err := accounts.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("load bandwidth account: %w", err)
	}
	// Any other status belongs to whoever set it.
	ownSuspension := account.Status == models.StatusSuspended && account.SuspensionReason == models.SuspensionReasonBandwidth
	if account.Status != models.StatusActive && !ownSuspension {
		return commitBandwidthUpdate(tx)
	}
	limit, err := effectiveBandwidthLimit(ctx, tx, account)
	if err != nil {
		return err
	}
	over := limit > 0 && mb > limit
	var changed bool
	switch {
	case account.Status == models.StatusActive && over:
		changed, err = suspendForBandwidth(ctx, tx, account)
	case ownSuspension && !over:
		changed, err = LiftBandwidthSuspension(ctx, tx, account)
	}
	if err != nil {
		return err
	}
	if !changed {
		return commitBandwidthUpdate(tx)
	}
	user, err := repo.NewUserRepo(tx).FindByID(ctx, account.UserID)
	if err != nil {
		return fmt.Errorf("load bandwidth user: %w", err)
	}
	if err := commitBandwidthUpdate(tx); err != nil {
		return err
	}
	if w.events != nil {
		w.events.Emit(ctx, Event{
			Type: EventTenantStatusChanged, AccountID: account.ID, NodeID: &nodeID,
			Account: account, User: user,
		})
	}
	if account.Status == models.StatusSuspended {
		w.logger.Info("account suspended after bandwidth cap exceeded",
			"account_id", accountID, "node_id", nodeID, "used_mb", mb, "limit_mb", limit)
	} else {
		w.logger.Info("bandwidth suspension lifted",
			"account_id", accountID, "node_id", nodeID, "used_mb", mb, "limit_mb", limit)
	}
	return nil
}

func commitBandwidthUpdate(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit bandwidth update: %w", err)
	}
	return nil
}

// suspendForBandwidth suspends the account and its user, recording the
// enforcer as the reason so only the enforcer lifts it.
func suspendForBandwidth(ctx context.Context, tx *sql.Tx, account *models.Account) (bool, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET status='suspended', suspension_reason=$2, updated_at=NOW()
		WHERE id=$1`, account.ID, models.SuspensionReasonBandwidth); err != nil {
		return false, fmt.Errorf("suspend bandwidth account: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET status='suspended', updated_at=NOW() WHERE id=$1`, account.UserID); err != nil {
		return false, fmt.Errorf("suspend bandwidth user: %w", err)
	}
	account.Status = models.StatusSuspended
	account.SuspensionReason = models.SuspensionReasonBandwidth
	return true, nil
}

// LiftBandwidthSuspension reactivates an account the enforcer suspended,
// as ActivateAccount would. A restore or migration that holds the tenant
// keeps it suspended until the job ends: those jobs need the tenant
// suspended while they rewrite its data.
func LiftBandwidthSuspension(ctx context.Context, tx *sql.Tx, account *models.Account) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE accounts SET status='active', suspension_reason='', updated_at=NOW()
		WHERE id=$1
		  AND NOT EXISTS (SELECT 1 FROM backup_restores WHERE tenant_id=$1 AND status='running')
		  AND NOT EXISTS (SELECT 1 FROM account_migrations WHERE account_id=$1 AND status='running')
		  AND NOT EXISTS (SELECT 1 FROM db_cluster_migrations WHERE account_id=$1 AND status='running')`,
		account.ID)
	if err != nil {
		return false, fmt.Errorf("lift bandwidth suspension: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET status='active', updated_at=NOW()
		WHERE id=$1 AND status='suspended'`, account.UserID); err != nil {
		return false, fmt.Errorf("lift bandwidth user suspension: %w", err)
	}
	account.Status = models.StatusActive
	account.SuspensionReason = ""
	return true, nil
}

func (w *BandwidthEnforcingUsageWriter) UpdateRuntimeUsage(ctx context.Context, nodeID, accountID uuid.UUID, cpuPct float64, procs int, errorCount int) error {
	return w.accounts.UpdateRuntimeUsage(ctx, nodeID, accountID, cpuPct, procs, errorCount)
}

func (w *BandwidthEnforcingUsageWriter) UpdateMemoryUsage(ctx context.Context, nodeID, accountID uuid.UUID, usedMB, limitMB int64) error {
	return w.accounts.UpdateMemoryUsage(ctx, nodeID, accountID, usedMB, limitMB)
}

func effectiveBandwidthLimit(ctx context.Context, tx *sql.Tx, account *models.Account) (int64, error) {
	if account.OverrideBandwidthMB != nil {
		return *account.OverrideBandwidthMB, nil
	}
	if account.PlanID == nil {
		return 0, nil
	}
	var limit int64
	if err := tx.QueryRowContext(ctx, `SELECT bandwidth_mb FROM plans WHERE id=$1`, *account.PlanID).Scan(&limit); err != nil {
		return 0, fmt.Errorf("load bandwidth limit: %w", err)
	}
	return limit, nil
}
