package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type TenantMigrationInput struct {
	AccountID uuid.UUID
	ToNodeID  uuid.UUID
}

type TenantMigrationBackupRunner interface {
	RunBackupForAccount(ctx context.Context, accountID uuid.UUID, retentionClass string) (*models.Backup, error)
	RunRestoreToNode(ctx context.Context, catalogID, targetNodeID uuid.UUID) error
}

type TenantMigrationNodePusher interface {
	PushAccountState(ctx context.Context, accountID uuid.UUID) error
}

// TenantMigrationService moves an account between nodes using the
// existing backup/restore substrate as the data plane. It requires
// source and destination nodes to point at the same restic repository
// before it starts, because the destination restore RPC receives the
// snapshot id produced on the source.
type TenantMigrationService struct {
	db            *sql.DB
	logger        *slog.Logger
	accounts      *repo.AccountRepo
	users         *repo.UserRepo
	nodes         *repo.NodeRepo
	backupConfigs *repo.BackupConfigRepo
	migrations    *repo.AccountMigrationRepo
	backup        TenantMigrationBackupRunner
	nodePush      TenantMigrationNodePusher
	accountSvc    *AccountService
	events        *EventDispatcher
	guard         DNSClusterGuard
	dnssec        DNSSECStatusReader
	staleAfter    time.Duration
}

func NewTenantMigrationService(
	db *sql.DB,
	backupConfigs *repo.BackupConfigRepo,
	backup TenantMigrationBackupRunner,
	nodePush TenantMigrationNodePusher,
	accountSvc *AccountService,
	events *EventDispatcher,
	logger *slog.Logger,
) *TenantMigrationService {
	if logger == nil {
		logger = slog.Default()
	}
	if accountSvc == nil {
		accountSvc = NewAccountService(db, nil, events)
	}
	return &TenantMigrationService{
		db:            db,
		logger:        logger,
		accounts:      repo.NewAccountRepo(db),
		users:         repo.NewUserRepo(db),
		nodes:         repo.NewNodeRepo(db),
		backupConfigs: backupConfigs,
		migrations:    repo.NewAccountMigrationRepo(db),
		backup:        backup,
		nodePush:      nodePush,
		accountSvc:    accountSvc,
		events:        events,
	}
}

// WithDNSSEC sets the reader that tells whether the account's zones are
// DNSSEC-signed on the source. Without one, an account with zones on a
// DNS node cannot move.
func (s *TenantMigrationService) WithDNSSEC(r DNSSECStatusReader) *TenantMigrationService {
	s.dnssec = r
	return s
}

// WithHeartbeatStaleAfter sets the heartbeat age after which what a node
// said it can serve no longer counts. Without it, an account with a live
// static site cannot move.
func (s *TenantMigrationService) WithHeartbeatStaleAfter(d time.Duration) *TenantMigrationService {
	s.staleAfter = d
	return s
}

// checkStaticSites refuses a destination that cannot serve the account's
// live static sites.
func (s *TenantMigrationService) checkStaticSites(ctx context.Context, acct *models.Account, destNodeID uuid.UUID) error {
	accountID := acct.ID
	if acct.Kind == models.KindStatic {
		dest, err := s.nodes.FindByID(ctx, destNodeID)
		if err != nil {
			return fmt.Errorf("migration: read destination: %w", err)
		}
		if err := CheckPlacement(ctx, s.db, dest, models.KindStatic); err != nil {
			return fmt.Errorf("migration: check static destination: %w", err)
		}
	}
	if err := CheckStaticSiteNode(ctx, s.db, accountID, destNodeID, s.staleAfter); err != nil {
		return fmt.Errorf("migration: %w", err)
	}
	return nil
}

// checkDedicatedIP refuses a destination without a free IPv4 address for
// an account whose plan has a dedicated IP.
func (s *TenantMigrationService) checkDedicatedIP(ctx context.Context, acct *models.Account, destNodeID uuid.UUID) error {
	if err := CheckDedicatedIPNode(ctx, s.db, acct.ID, acct.PlanID, destNodeID); err != nil {
		return fmt.Errorf("migration: %w", err)
	}
	return nil
}

// checkClusterMove refuses a change of accountID's node that the DNS
// cluster cannot follow. The transaction only holds the fleet lock for the
// check; the move itself goes through moveOwnership.
func (s *TenantMigrationService) checkClusterMove(ctx context.Context, accountID uuid.UUID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migration: check DNS cluster: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	return s.guard.CheckAccountMove(ctx, tx, accountID)
}

// moveOwnership points the account at nodeID under the fleet lock, after
// the cluster check, so a stage cannot start between check and move.
func (s *TenantMigrationService) moveOwnership(ctx context.Context, accountID, nodeID uuid.UUID, strict, reserveStatic bool) error {
	return s.movePointer(ctx, accountID, nodeID, true, strict, reserveStatic)
}

// movePointer points the account at nodeID, with the cluster check when
// guard is set, and moves its dedicated addresses to that node's pool in
// the same transaction. strict refuses a node with no free IPv4 for a
// dedicated-IP plan; a rollback keeps the shared address instead.
// reserveStatic takes a static site slot on nodeID first.
func (s *TenantMigrationService) movePointer(ctx context.Context, accountID, nodeID uuid.UUID, guard, strict, reserveStatic bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migration: begin account move: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if guard {
		if err := s.guard.CheckAccountMove(ctx, tx, accountID); err != nil {
			return err
		}
	}
	if reserveStatic {
		if err := ReserveStaticSlot(ctx, tx, nodeID); err != nil {
			return err
		}
	}
	accounts := repo.NewAccountRepo(tx)
	if err := accounts.MoveSuspendedAccount(ctx, accountID, nodeID); err != nil {
		return err
	}
	acct, err := accounts.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("migration: reload moved account: %w", err)
	}
	if _, err := SyncDedicatedIPs(ctx, tx, acct, strict); err != nil {
		return err
	}
	return tx.Commit()
}

// MigrateAccount starts a migration and runs it to completion in the
// caller's goroutine. The admin API uses Start and Run separately so the
// move can outlive the HTTP request; phpanelctl calls this.
func (s *TenantMigrationService) MigrateAccount(ctx context.Context, input TenantMigrationInput) (*models.AccountMigration, error) {
	migration, err := s.Start(ctx, input)
	if err != nil {
		return migration, err
	}
	return s.Run(ctx, migration)
}

// Refusals of a move that the operator can act on. They are sentinels so the
// admin API can answer with a code instead of this text.
var (
	// ErrMigrationAccountNotFound reports a move of an account that does not
	// exist or was deleted.
	ErrMigrationAccountNotFound = errors.New("migration: account not found")
	// ErrMigrationSameNode reports a move to the node the account is on.
	ErrMigrationSameNode = errors.New("migration: account is already on the destination node")
	// ErrMigrationNodeUnavailable reports a source or destination node that
	// is missing or has no agent address.
	ErrMigrationNodeUnavailable = errors.New("migration: node is not available")
)

// Start validates the move and records a running migration row, which also
// claims the account: a second Start for it returns
// repo.ErrAccountMigrationInProgress until this one finishes. Errors before
// the row exists return a nil migration. A repository mismatch is recorded
// on the row, which is returned failed together with the error. Start does
// not touch the tenant; Run does.
func (s *TenantMigrationService) Start(ctx context.Context, input TenantMigrationInput) (*models.AccountMigration, error) {
	if input.AccountID == uuid.Nil {
		return nil, fmt.Errorf("migration: account id is required")
	}
	if input.ToNodeID == uuid.Nil {
		return nil, fmt.Errorf("migration: destination node id is required")
	}
	if s.backup == nil {
		return nil, fmt.Errorf("migration: backup service is not configured")
	}
	if s.nodePush == nil {
		return nil, fmt.Errorf("migration: node push service is not configured")
	}
	if s.backupConfigs == nil {
		return nil, fmt.Errorf("migration: backup config repo is not configured")
	}

	acct, err := s.accounts.FindByID(ctx, input.AccountID)
	if err != nil {
		return nil, fmt.Errorf("migration: load account: %w", err)
	}
	if acct == nil || acct.Status == models.StatusDeleted {
		return nil, fmt.Errorf("%w: %s", ErrMigrationAccountNotFound, input.AccountID)
	}
	if acct.NodeID == nil {
		return nil, fmt.Errorf("%w: account %s has no source node", ErrMigrationNodeUnavailable, input.AccountID)
	}
	sourceNodeID := *acct.NodeID
	if sourceNodeID == input.ToNodeID {
		return nil, fmt.Errorf("%w: %s", ErrMigrationSameNode, input.ToNodeID)
	}
	if err := s.validateNodePair(ctx, sourceNodeID, input.ToNodeID); err != nil {
		return nil, err
	}
	if err := s.checkStaticSites(ctx, acct, input.ToNodeID); err != nil {
		return nil, err
	}
	if err := s.checkDedicatedIP(ctx, acct, input.ToNodeID); err != nil {
		return nil, err
	}
	// Refusals keep the guard's own text: the API shows it as the reason.
	if err := s.checkClusterMove(ctx, acct.ID); err != nil {
		return nil, err
	}
	if err := CheckSignedZones(ctx, s.db, s.dnssec, acct.ID, sourceNodeID); err != nil {
		return nil, err
	}

	migration := &models.AccountMigration{
		AccountID:    acct.ID,
		SourceNodeID: sourceNodeID,
		DestNodeID:   input.ToNodeID,
		Phase:        models.AccountMigrationPhaseValidating,
	}
	if err := s.migrations.InsertRunning(ctx, migration, time.Now().UTC().Add(-JobStaleAfter)); err != nil {
		return nil, fmt.Errorf("migration: %w", err)
	}
	if err := s.validateBackupCompatibility(ctx, sourceNodeID, input.ToNodeID); err != nil {
		return s.markFailed(ctx, migration, models.AccountMigrationPhaseValidating, err)
	}
	return migration, nil
}

// Abandon records that a started migration will not run, for example
// because the panel began shutting down before its job could start. Start
// has not touched the tenant, so there is nothing to roll back.
func (s *TenantMigrationService) Abandon(ctx context.Context, migration *models.AccountMigration, cause error) (*models.AccountMigration, error) {
	return s.markFailed(ctx, migration, migration.Phase, cause)
}

// Run moves a started migration's account to its destination node, or rolls
// it back. Run owns the row Start created: it keeps the heartbeat fresh and
// records the outcome even when ctx is cancelled, since compensation and
// bookkeeping run on a context the caller cannot cancel.
//
// While the run owns its claim, failures before the source delete roll back: the
// destination is suspended, the panel pointer returns to the source, and
// the tenant is reactivated when it was active before. Destination cleanup
// follows source recovery. Once the source delete is sent there is no way
// back, so a later failure is reported but not rolled back.
func (s *TenantMigrationService) Run(ctx context.Context, migration *models.AccountMigration) (*models.AccountMigration, error) {
	if err := s.migrations.Heartbeat(ctx, migration.ID); err != nil {
		return s.markFailed(ctx, migration, models.AccountMigrationPhaseValidating,
			fmt.Errorf("migration: claim is not available: %w", err))
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	// Compensation still owns the account after cancellation. Keep its
	// heartbeat alive until all agent pushes and bookkeeping have finished.
	stopBeat := keepAlive(context.WithoutCancel(ctx), JobHeartbeatInterval, func(beatCtx context.Context) error {
		return s.migrations.Heartbeat(beatCtx, migration.ID)
	}, cancelRun, s.logger)
	defer stopBeat()

	sourceNodeID := migration.SourceNodeID
	destNodeID := migration.DestNodeID
	finish := func(phase string, cause error) (*models.AccountMigration, error) {
		return s.markFailed(ctx, migration, phase, cause)
	}

	acct, err := s.accounts.FindByID(runCtx, migration.AccountID)
	if err != nil {
		return finish(models.AccountMigrationPhaseValidating, fmt.Errorf("migration: load account: %w", err))
	}
	if acct == nil || acct.NodeID == nil || *acct.NodeID != sourceNodeID {
		return finish(models.AccountMigrationPhaseValidating,
			fmt.Errorf("migration: account %s is no longer on source node %s", migration.AccountID, sourceNodeID))
	}
	// Admission may predate a stage, a DNSSEC change or a first deploy.
	// Refuse before suspending or backing up the source, including resumed
	// jobs.
	if err := s.checkStaticSites(runCtx, acct, destNodeID); err != nil {
		return finish(models.AccountMigrationPhaseValidating, err)
	}
	if err := s.checkDedicatedIP(runCtx, acct, destNodeID); err != nil {
		return finish(models.AccountMigrationPhaseValidating, err)
	}
	// The addresses the source serves the account from. A rollback that
	// cannot get them back republishes the ones it got.
	sourceAddrs, err := tenantAddresses(runCtx, repo.NewNodeIPRepo(s.db), acct)
	if err != nil {
		return finish(models.AccountMigrationPhaseValidating, fmt.Errorf("migration: load dedicated addresses: %w", err))
	}
	if err := s.checkClusterMove(runCtx, acct.ID); err != nil {
		return finish(models.AccountMigrationPhaseValidating, err)
	}
	if err := CheckSignedZones(runCtx, s.db, s.dnssec, acct.ID, sourceNodeID); err != nil {
		return finish(models.AccountMigrationPhaseValidating, err)
	}
	user, err := s.users.FindByID(runCtx, acct.UserID)
	if err != nil {
		return finish(models.AccountMigrationPhaseValidating, fmt.Errorf("migration: load account user: %w", err))
	}
	if user == nil {
		return finish(models.AccountMigrationPhaseValidating, fmt.Errorf("migration: account %s has no user", acct.ID))
	}
	// The tenant's identity as it was on the source. Rollback and the agent
	// deletes use it, so they work even when the rows cannot be read back.
	tenant := *acct
	originalStatus := acct.Status

	destinationProvisioned := false
	rollback := func(phase string, cause error) (*models.AccountMigration, error) {
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		// A stale sweep may have released the claim during an outage. A
		// successor can now own either copy; the old run must not delete it.
		if err := s.migrations.Heartbeat(finalCtx, migration.ID); err != nil {
			return s.markFailed(ctx, migration, phase, errors.Join(cause, fmt.Errorf("migration: check rollback claim: %w", err)))
		}
		dns, err := s.rollbackAfterMigrationFailure(finalCtx, &tenant, user, migration, destinationProvisioned, sourceAddrs.Ips, sourceAddrs.HeloName)
		if err != nil {
			cause = errors.Join(cause, fmt.Errorf("migration rollback: %w", err))
		}
		row, err := s.markFailed(ctx, migration, phase, cause)
		// After the claim ends, so the DNS pass does not skip the account.
		if dns != nil {
			s.events.Emit(finalCtx, *dns)
		}
		return row, err
	}
	setPhase := func(phase string) error {
		migration.Phase = phase
		return s.migrations.UpdatePhase(runCtx, migration.ID, phase)
	}

	if err := setPhase(models.AccountMigrationPhaseSuspending); err != nil {
		return finish(models.AccountMigrationPhaseSuspending, err)
	}
	// A suspended panel row does not prove the agent stopped serving writes.
	// Confirm every suspension before taking the snapshot.
	suspendCtx, suspendPushed := SynchronousAgentPushes(runCtx)
	suspendErr := s.accountSvc.suspendForJob(suspendCtx, acct.ID)
	if err := errors.Join(suspendErr, suspendPushed()); err != nil {
		return rollback(models.AccountMigrationPhaseSuspending, fmt.Errorf("migration: suspend account: %w", err))
	}

	if err := setPhase(models.AccountMigrationPhaseBackingUp); err != nil {
		return rollback(models.AccountMigrationPhaseBackingUp, err)
	}
	backup, err := s.backup.RunBackupForAccount(runCtx, acct.ID, models.BackupRetentionDaily)
	if err != nil {
		return rollback(models.AccountMigrationPhaseBackingUp, fmt.Errorf("migration: backup source account: %w", err))
	}
	if backup == nil || backup.ID == uuid.Nil || backup.Status != models.BackupStatusSuccess {
		return rollback(models.AccountMigrationPhaseBackingUp, fmt.Errorf("migration: backup did not produce a successful catalog row"))
	}
	migration.BackupID = &backup.ID
	if err := s.migrations.AttachBackup(runCtx, migration.ID, backup.ID); err != nil {
		return rollback(models.AccountMigrationPhaseBackingUp, err)
	}

	if err := setPhase(models.AccountMigrationPhaseMovingPanelPointer); err != nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, err)
	}
	acct, err = s.accounts.FindByID(runCtx, acct.ID)
	if err != nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, fmt.Errorf("migration: reload account before move: %w", err))
	}
	if acct == nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, fmt.Errorf("migration: account disappeared before move"))
	}
	// The copy may have taken hours, and the destination may have changed.
	if err := s.checkStaticSites(runCtx, acct, destNodeID); err != nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, err)
	}
	if err := s.checkDedicatedIP(runCtx, acct, destNodeID); err != nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, err)
	}
	if err := s.moveOwnership(runCtx, acct.ID, destNodeID, true, acct.Kind == models.KindStatic); err != nil {
		return rollback(models.AccountMigrationPhaseMovingPanelPointer, fmt.Errorf("migration: move account pointer: %w", err))
	}
	acct.NodeID = &destNodeID
	acct.Status = models.StatusSuspended

	if err := setPhase(models.AccountMigrationPhaseProvisioningDestination); err != nil {
		return rollback(models.AccountMigrationPhaseProvisioningDestination, err)
	}
	// A stage may have started since the pointer moved. Nothing is on the
	// destination yet, so rolling back cannot purge a serving copy.
	if err := s.checkClusterMove(runCtx, acct.ID); err != nil {
		return rollback(models.AccountMigrationPhaseProvisioningDestination, fmt.Errorf("migration: %w", err))
	}
	destinationProvisioned = true
	// Only the moved account: replaying the whole destination node would
	// fail this migration on another tenant's push error and replay every
	// other tenant there.
	if err := s.nodePush.PushAccountState(runCtx, acct.ID); err != nil {
		return rollback(models.AccountMigrationPhaseProvisioningDestination, fmt.Errorf("migration: provision destination: %w", err))
	}

	if err := setPhase(models.AccountMigrationPhaseRestoringDestination); err != nil {
		return rollback(models.AccountMigrationPhaseRestoringDestination, err)
	}
	if err := s.backup.RunRestoreToNode(runCtx, backup.ID, destNodeID); err != nil {
		return rollback(models.AccountMigrationPhaseRestoringDestination, fmt.Errorf("migration: restore destination: %w", err))
	}

	if originalStatus == models.StatusActive {
		if err := setPhase(models.AccountMigrationPhaseActivatingDestination); err != nil {
			return rollback(models.AccountMigrationPhaseActivatingDestination, err)
		}
		if err := s.reactivateAccount(runCtx, acct.ID); err != nil {
			return rollback(models.AccountMigrationPhaseActivatingDestination, fmt.Errorf("migration: activate destination account: %w", err))
		}
	}

	if err := setPhase(models.AccountMigrationPhaseDeprovisioningSource); err != nil {
		return rollback(models.AccountMigrationPhaseDeprovisioningSource, err)
	}

	// The destination may already serve DNS to publishers. When the guard
	// refuses the account because a cluster became active since, both copies
	// are kept: no source delete and no rollback that would purge the
	// destination.
	if err := s.checkClusterMove(runCtx, acct.ID); err != nil {
		return finish(models.AccountMigrationPhaseDeprovisioningSource,
			fmt.Errorf("migration: %w; both copies are kept for operator recovery", err))
	}

	// Sending the delete may remove the source even if its response is lost.
	// Rolling back after this could delete both copies.
	finalCtx, cancelFinal := finalizeContext(ctx)
	defer cancelFinal()
	if err := s.emitTenantDelete(finalCtx, &tenant, user, sourceNodeID); err != nil {
		return finish(models.AccountMigrationPhaseDeprovisioningSource, fmt.Errorf("migration: delete source tenant: %w", err))
	}
	markErr := s.migrations.MarkSucceeded(finalCtx, migration.ID)
	// Address substitution is not reversible when a zone already contains
	// destination addresses. Publish the cutover only once the source delete
	// has made rollback impossible, and after the row records success, even
	// if recording it failed: the source is gone either way.
	s.emitNodeChanged(finalCtx, acct, sourceNodeID, destNodeID, sourceAddrs.Ips)
	if markErr != nil {
		s.logger.ErrorContext(finalCtx, "migration completed but its row could not be marked succeeded",
			"migration_id", migration.ID, "account_id", acct.ID, "error", markErr)
		return migration, fmt.Errorf("migration: completed, but recording success failed: %w", markErr)
	}
	row, err := s.migrations.FindByID(finalCtx, migration.ID)
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (s *TenantMigrationService) reactivateAccount(ctx context.Context, accountID uuid.UUID) error {
	pushCtx, pushed := SynchronousAgentPushes(ctx)
	err := s.accountSvc.activateForJob(pushCtx, accountID)
	return errors.Join(err, pushed())
}

// markFailed records cause on the migration row and returns the stored row
// with cause. It runs on a finalisation context: a row left running would
// keep the account claimed until a sweep found it.
func (s *TenantMigrationService) markFailed(ctx context.Context, migration *models.AccountMigration, phase string, cause error) (*models.AccountMigration, error) {
	if cause == nil {
		cause = errors.New("migration failed")
	}
	finalCtx, cancel := finalizeContext(ctx)
	defer cancel()
	if err := s.migrations.MarkFailed(finalCtx, migration.ID, phase, cause.Error()); err != nil {
		s.logger.ErrorContext(finalCtx, "mark account migration failed",
			"migration_id", migration.ID, "phase", phase, "error", err)
		cause = errors.Join(cause, fmt.Errorf("record migration failure: %w", err))
	}
	migration.Status = models.AccountMigrationStatusFailed
	migration.Phase = phase
	migration.Error = cause.Error()
	if row, err := s.migrations.FindByID(finalCtx, migration.ID); err == nil {
		return row, cause
	}
	return migration, cause
}

func (s *TenantMigrationService) validateNodePair(ctx context.Context, sourceNodeID, destNodeID uuid.UUID) error {
	source, err := s.nodes.FindByID(ctx, sourceNodeID)
	if err != nil {
		return fmt.Errorf("migration: load source node: %w", err)
	}
	if source == nil || strings.TrimSpace(source.AgentURL) == "" {
		return fmt.Errorf("%w: source node %s missing or has no agent_url", ErrMigrationNodeUnavailable, sourceNodeID)
	}
	dest, err := s.nodes.FindByID(ctx, destNodeID)
	if err != nil {
		return fmt.Errorf("migration: load destination node: %w", err)
	}
	if dest == nil || strings.TrimSpace(dest.AgentURL) == "" {
		return fmt.Errorf("%w: destination node %s missing or has no agent_url", ErrMigrationNodeUnavailable, destNodeID)
	}
	if err := CheckPlacement(ctx, s.db, dest, source.NodeType); err != nil {
		return fmt.Errorf("migration: destination node %s: %w", destNodeID, err)
	}
	return nil
}

func (s *TenantMigrationService) validateBackupCompatibility(ctx context.Context, sourceNodeID, destNodeID uuid.UUID) error {
	if err := checkSharedBackupRepository(ctx, s.backupConfigs, sourceNodeID, destNodeID, true); err != nil {
		return fmt.Errorf("migration: source and destination: %w", err)
	}
	return nil
}

// rollbackAfterMigrationFailure undoes what a failed migration changed:
// it stops any destination activation, points the account back at the source,
// reactivates it when it was active before, then deletes the destination copy.
// The pointer is checked rather than trusted to a flag: a write
// whose context was cancelled can still have committed. Callers pass a
// context the failure cannot have cancelled.
func (s *TenantMigrationService) rollbackAfterMigrationFailure(
	ctx context.Context,
	tenant *models.Account,
	user *models.User,
	migration *models.AccountMigration,
	destinationProvisioned bool,
	before []string, helo string,
) (*Event, error) {
	// Activation can reach the agent even when its response or a later
	// panel write fails. Confirm suspension before retaining that copy or
	// returning service to the source. The phase records the attempt, not
	// just whether activation returned success.
	if tenant.Status == models.StatusActive &&
		(migration.Phase == models.AccountMigrationPhaseActivatingDestination ||
			migration.Phase == models.AccountMigrationPhaseDeprovisioningSource) {
		pushCtx, pushed := SynchronousAgentPushes(ctx)
		err := s.accountSvc.suspendForJob(pushCtx, tenant.ID)
		if err := errors.Join(err, pushed()); err != nil {
			return nil, fmt.Errorf("suspend destination; copies retained for operator recovery: %w", err)
		}
	}
	sourceNodeID := migration.SourceNodeID
	// Point the account back at the source before deleting the destination
	// copy: a slow or interrupted delete must not leave it pointing at a copy
	// that is going away. If the pointer cannot be restored, the destination
	// copy stays in place, suspended.
	acct, err := s.accounts.FindByID(ctx, tenant.ID)
	if err != nil || acct == nil {
		if err == nil {
			err = ErrAccountNotFound
		}
		return nil, fmt.Errorf("load account; copies retained for operator recovery: %w", err)
	}
	// Once the destination was provisioned it may serve the zones to
	// publishers if the cluster became active meanwhile. For an account the
	// guard then refuses, handing the zones back or deleting that copy needs
	// the later move feature: keep both copies, the destination suspended.
	// The check and the pointer move share one transaction under the fleet
	// lock, so no stage starts between them.
	switch {
	case acct.NodeID != nil && *acct.NodeID == sourceNodeID:
		if destinationProvisioned {
			if err := s.checkClusterMove(ctx, tenant.ID); err != nil {
				return nil, fmt.Errorf("%w; copies retained for operator recovery", err)
			}
		}
	case destinationProvisioned:
		if err := s.moveOwnership(ctx, acct.ID, sourceNodeID, false, false); err != nil {
			if errors.Is(err, ErrClusterMoveUnavailable) || errors.Is(err, ErrZoneDeletionPending) {
				return nil, fmt.Errorf("%w; copies retained for operator recovery", err)
			}
			return nil, fmt.Errorf("restore source pointer; copies retained for operator recovery: %w", err)
		}
	default:
		// Nothing reached the destination, so returning the pointer
		// cannot strand a serving copy.
		if err := s.movePointer(ctx, acct.ID, sourceNodeID, false, false, false); err != nil {
			return nil, fmt.Errorf("restore source pointer; copies retained for operator recovery: %w", err)
		}
	}
	// The source may have lost its IP or had its reverse name edited
	// during restore. Confirm the new bindings before it serves traffic.
	var dns *Event
	if s.events != nil {
		source, err := s.accounts.FindByID(ctx, tenant.ID)
		if err != nil {
			return nil, fmt.Errorf("reload source account: %w", err)
		}
		if source == nil || source.NodeID == nil || *source.NodeID != sourceNodeID {
			return nil, fmt.Errorf("source placement changed during rollback")
		}
		after, err := tenantAddresses(ctx, repo.NewNodeIPRepo(s.db), source)
		if err != nil {
			return nil, fmt.Errorf("load restored source addresses: %w", err)
		}
		if !slices.Equal(before, after.Ips) || helo != after.HeloName {
			dns = &Event{Type: EventAccountAddressChanged, AccountID: source.ID, Account: source, User: user,
				NodeID: &sourceNodeID, PreviousNodeID: &sourceNodeID, PreviousIPs: before}
			pushCtx, pushed := SynchronousAgentPushes(ctx)
			s.events.Emit(pushCtx, Event{Type: EventAccountUpdated, AccountID: source.ID, Account: source, User: user})
			if err := pushed(); err != nil {
				return dns, fmt.Errorf("restore source addresses; copies retained for operator recovery: %w", err)
			}
		}
	}
	// A destination delete can outlast the shutdown drain. Recover service
	// on the intact source first; the destination is still suspended.
	var recoveryErr error
	if tenant.Status == models.StatusActive {
		if err := s.reactivateAccount(ctx, tenant.ID); err != nil {
			recoveryErr = fmt.Errorf("reactivate source account: %w", err)
		}
	}
	if destinationProvisioned {
		if err := s.emitTenantDelete(ctx, tenant, user, migration.DestNodeID); err != nil {
			return dns, errors.Join(recoveryErr, fmt.Errorf("delete destination tenant: %w", err))
		}
	}
	return dns, recoveryErr
}

// emitNodeChanged reports a moved account pointer so the DNS hooks
// repoint the address records that followed the previous node.
func (s *TenantMigrationService) emitNodeChanged(ctx context.Context, acct *models.Account, fromNodeID, toNodeID uuid.UUID, before []string) {
	if s.events == nil {
		return
	}
	s.events.Emit(ctx, Event{
		Type:           EventAccountNodeChanged,
		AccountID:      acct.ID,
		Account:        acct,
		NodeID:         &toNodeID,
		PreviousNodeID: &fromNodeID, PreviousIPs: before,
	})
}

// emitTenantDelete asks the agent on nodeID to deprovision the tenant. The
// agent hook drops a delete without an account, so the caller passes the
// tenant it captured rather than one read back here.
func (s *TenantMigrationService) emitTenantDelete(ctx context.Context, tenant *models.Account, user *models.User, nodeID uuid.UUID) error {
	if s.events == nil || nodeID == uuid.Nil {
		return nil
	}
	pushCtx, pushed := SynchronousAgentPushes(ctx)
	s.events.Emit(pushCtx, Event{
		Type:      EventTenantDeleted,
		AccountID: tenant.ID,
		NodeID:    &nodeID,
		Account:   tenant,
		User:      user,
	})
	return pushed()
}
