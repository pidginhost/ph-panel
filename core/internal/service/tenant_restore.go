package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// RestoreJobTimeout bounds one full tenant restore from a snapshot.
const RestoreJobTimeout = 6 * time.Hour

// staticSitesTimeout bounds reading the static sites after a restore.
const staticSitesTimeout = 10 * time.Minute

// ErrBackupNotRestorable marks a catalog row that has no successful snapshot.
var ErrBackupNotRestorable = errors.New("backup: catalog row is not a successful snapshot")

// TenantRestoreRequest describes one full restore.
type TenantRestoreRequest struct {
	CatalogID uuid.UUID
	// AutoSuspend suspends an active tenant for the restore. Without it an
	// active tenant is refused, since the agent will not restore a site it
	// still serves.
	AutoSuspend bool
	// AutoResume puts the tenant back online after a successful restore. It
	// only applies to a tenant this restore suspended.
	AutoResume bool
}

// TenantRestoreService restores a whole tenant from a catalog snapshot and
// owns the suspend and resume around it. Start records the restore; Run does
// the work and is meant to run as a background job, because a restore takes
// far longer than a proxy keeps the request open.
//
// Run always records its outcome and never strands the tenant without a
// reason: a failure before the agent changed live files or databases puts a
// tenant this restore suspended back online. A failure after that point, or
// one whose effect on live data is unknown (a cut connection, the job's time
// limit, a panel shutdown), leaves the tenant suspended on purpose, because a
// half-restored site must not go back online unchecked. The row records that
// with left_suspended.
type TenantRestoreService struct {
	db         *sql.DB
	logger     *slog.Logger
	backups    *BackupService
	accountSvc *AccountService
	accounts   *repo.AccountRepo
	catalog    *repo.BackupRepo
	restores   *repo.BackupRestoreRepo
	// staticSites makes the panel follow the restored static sites.
	staticSites func(context.Context, uuid.UUID) error
}

// NewTenantRestoreService builds the service. accountSvc must carry the
// panel event dispatcher: suspend and resume reach the agent only through
// its tenant status hook.
func NewTenantRestoreService(db *sql.DB, backups *BackupService, accountSvc *AccountService, logger *slog.Logger) *TenantRestoreService {
	if logger == nil {
		logger = slog.Default()
	}
	return &TenantRestoreService{
		db:         db,
		logger:     logger,
		backups:    backups,
		accountSvc: accountSvc,
		accounts:   repo.NewAccountRepo(db),
		catalog:    repo.NewBackupRepo(db),
		restores:   repo.NewBackupRestoreRepo(db),
	}
}

// WithStaticSites has fn read which static site versions the node has after
// an account was restored, before the account resumes.
func (s *TenantRestoreService) WithStaticSites(fn func(ctx context.Context, accountID uuid.UUID) error) *TenantRestoreService {
	s.staticSites = fn
	return s
}

// Start checks the restore can run and records it as running, which also
// claims the tenant: a second restore or a node migration of the same
// tenant is refused until this one finishes. It does not touch the tenant.
func (s *TenantRestoreService) Start(ctx context.Context, req TenantRestoreRequest) (*models.BackupRestore, error) {
	if s.backups == nil || s.accountSvc == nil {
		return nil, errors.New("backup restore: service is not configured")
	}
	row, err := s.catalog.FindByID(ctx, req.CatalogID)
	if err != nil {
		return nil, fmt.Errorf("backup restore: load catalog row: %w", err)
	}
	if row.Status != models.BackupStatusSuccess || row.ResticSnapshotID == "" {
		return nil, ErrBackupNotRestorable
	}
	acct, err := s.accounts.FindByID(ctx, row.TenantID)
	if err != nil {
		return nil, fmt.Errorf("backup restore: load account: %w", err)
	}
	if acct == nil {
		return nil, fmt.Errorf("backup restore: account %s not found", row.TenantID)
	}
	if err := restorableAccountStatus(acct, req); err != nil {
		return nil, err
	}
	// A snapshot may hold a zone whose primary has not confirmed its removal.
	pending, err := repo.AccountPrimaryDeletionPending(ctx, s.db, acct.ID)
	if err != nil {
		return nil, fmt.Errorf("backup restore: %w", err)
	}
	if pending {
		return nil, ErrZoneDeletionPending
	}
	if _, err := s.backups.restoreNodeFor(ctx, row, acct); err != nil {
		return nil, err
	}

	restore := &models.BackupRestore{
		TenantID:   acct.ID,
		BackupID:   &row.ID,
		SnapshotID: row.ResticSnapshotID,
		Phase:      models.BackupRestorePhaseQueued,
	}
	if err := s.restores.InsertRunning(ctx, restore, time.Now().UTC().Add(-JobStaleAfter)); err != nil {
		return nil, fmt.Errorf("backup restore: %w", err)
	}
	return restore, nil
}

// Abandon records that a started restore will not run, for example because
// the panel began shutting down before its job could start. Start has not
// touched the tenant.
func (s *TenantRestoreService) Abandon(ctx context.Context, restore *models.BackupRestore, cause error) (*models.BackupRestore, error) {
	return s.finish(ctx, restore, models.BackupRestoreStatusFailed, restore.Phase, cause)
}

// Run executes a started restore and records its outcome, even when ctx is
// cancelled.
func (s *TenantRestoreService) Run(ctx context.Context, restore *models.BackupRestore, req TenantRestoreRequest) (*models.BackupRestore, error) {
	if err := s.restores.Heartbeat(ctx, restore.ID); err != nil {
		return s.finish(ctx, restore, models.BackupRestoreStatusFailed, restore.Phase,
			fmt.Errorf("backup restore: claim is not available: %w", err))
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	// Compensation retains the account claim even after the job is cancelled.
	stopBeat := keepAlive(context.WithoutCancel(ctx), JobHeartbeatInterval, func(beatCtx context.Context) error {
		return s.restores.Heartbeat(beatCtx, restore.ID)
	}, cancelRun, s.logger)
	defer stopBeat()

	finish := func(status, phase string, cause error) (*models.BackupRestore, error) {
		return s.finish(ctx, restore, status, phase, cause)
	}
	suspendedHere := false
	// fail records a failed restore. A tenant this restore suspended goes
	// back online only when live data is known to be untouched.
	fail := func(phase string, cause error, liveDataUntouched bool) (*models.BackupRestore, error) {
		if suspendedHere && liveDataUntouched {
			if err := s.resume(ctx, restore); err != nil {
				cause = fmt.Errorf("%w; putting the site back online failed: %w", cause, err)
			}
		}
		return s.finish(ctx, restore, models.BackupRestoreStatusFailed, phase, cause)
	}
	setPhase := func(phase string) error {
		restore.Phase = phase
		return s.restores.SetPhase(runCtx, restore.ID, phase)
	}

	if restore.BackupID == nil {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, ErrBackupNotRestorable)
	}
	acct, err := s.accounts.FindByID(runCtx, restore.TenantID)
	if err != nil {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, fmt.Errorf("backup restore: load account: %w", err))
	}
	if acct == nil {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, fmt.Errorf("backup restore: account %s not found", restore.TenantID))
	}
	if err := restorableAccountStatus(acct, req); err != nil {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, err)
	}
	pending, err := repo.AccountPrimaryDeletionPending(runCtx, s.db, acct.ID)
	if err != nil {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, err)
	}
	if pending {
		return finish(models.BackupRestoreStatusFailed, restore.Phase, ErrZoneDeletionPending)
	}

	if acct.Status == models.StatusActive {
		if err := setPhase(models.BackupRestorePhaseSuspending); err != nil {
			return finish(models.BackupRestoreStatusFailed, models.BackupRestorePhaseSuspending, err)
		}
		// Set before the call: a suspend that fails halfway may still have
		// written the account or the user.
		suspendedHere = true
		// The agent refuses a restore for a tenant it still serves, so the
		// suspend has to reach it before the restore is sent.
		pushCtx, pushed := SynchronousAgentPushes(runCtx)
		if err := s.accountSvc.suspendForJob(pushCtx, acct.ID); err != nil {
			return fail(models.BackupRestorePhaseSuspending, fmt.Errorf("backup restore: suspend account: %w", err), true)
		}
		if err := pushed(); err != nil {
			return fail(models.BackupRestorePhaseSuspending, fmt.Errorf("backup restore: suspend tenant on agent: %w", err), true)
		}
	}

	if err := setPhase(models.BackupRestorePhaseRestoring); err != nil {
		return fail(models.BackupRestorePhaseRestoring, err, true)
	}
	if err := prepareStaticSitesRestore(runCtx, s.db, restore.TenantID); err != nil {
		return fail(models.BackupRestorePhaseRestoring, err, true)
	}
	if err := s.backups.RunRestore(runCtx, *restore.BackupID); err != nil {
		return fail(models.BackupRestorePhaseRestoring, err, errors.Is(err, ErrRestoreLiveDataUntouched))
	}

	s.readStaticSites(runCtx, restore.TenantID)

	// The restore may have rewritten the zones on the node. Republish the
	// panel's records with a new serial; in a cluster the publication is
	// verified again before publishers count it as current.
	if err := republishRestoredZones(runCtx, s.db, s.accountSvc.events, restore.TenantID); err != nil {
		return fail(models.BackupRestorePhaseRestoring, err, false)
	}

	if suspendedHere && req.AutoResume {
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		restore.Phase = models.BackupRestorePhaseResuming
		if err := s.restores.SetPhase(finalCtx, restore.ID, models.BackupRestorePhaseResuming); err != nil {
			return finish(models.BackupRestoreStatusFailed, models.BackupRestorePhaseResuming,
				fmt.Errorf("backup restore: record resuming phase: %w", err))
		}
		if err := s.resume(ctx, restore); err != nil {
			return finish(models.BackupRestoreStatusFailed, models.BackupRestorePhaseResuming,
				fmt.Errorf("backup restore: restore completed, but putting the site back online failed: %w", err))
		}
	}
	return finish(models.BackupRestoreStatusSuccess, models.BackupRestorePhaseCompleted, nil)
}

// prepareStaticSitesRestore is called once accountID is suspended, before its
// files are replaced. The snapshot may bring back the folder of a domain
// removed since, so the removal of those folders ends; this waits for one at
// work, and none starts while the account is suspended. It may also bring
// back earlier versions that the account no longer keeps, so the node has to
// confirm that choice again once the account is active.
func prepareStaticSitesRestore(ctx context.Context, db *sql.DB, accountID uuid.UUID) error {
	if err := repo.NewStaticRevisionsRepo(db).Reopen(ctx, accountID); err != nil {
		return err
	}
	n, err := repo.NewStaticSiteRemovalRepo(db).CancelForAccount(ctx, accountID)
	if err == nil && n > 0 {
		slog.InfoContext(ctx, "static site folders of removed domains are kept, as the account is restored",
			"account_id", accountID, "folders", n)
	}
	return err
}

// readStaticSites never fails the restore: the files are back, and the
// node serves the version they hold whatever the panel names.
func (s *TenantRestoreService) readStaticSites(ctx context.Context, accountID uuid.UUID) {
	if s.staticSites == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, staticSitesTimeout)
	defer cancel()
	if err := s.staticSites(ctx, accountID); err != nil {
		s.logger.ErrorContext(ctx, "backup restore: read the static sites", "account_id", accountID, "error", err)
	}
}

// resume puts the tenant back online and waits for the agent to confirm. It
// runs on a context the failure being compensated cannot have cancelled.
func (s *TenantRestoreService) resume(ctx context.Context, restore *models.BackupRestore) error {
	finalCtx, cancel := finalizeContext(ctx)
	defer cancel()
	// A sweep can release the claim while a worker is disconnected. It must
	// not reactivate a tenant now owned by a successor restore or migration.
	if err := s.restores.Heartbeat(finalCtx, restore.ID); err != nil {
		return fmt.Errorf("backup restore: check resume claim: %w", err)
	}
	pushCtx, pushed := SynchronousAgentPushes(finalCtx)
	err := s.accountSvc.activateForJob(pushCtx, restore.TenantID)
	return errors.Join(err, pushed())
}

// finish records the outcome on the restore row. left_suspended is read from
// the account rather than inferred, so the row says what the tenant sees.
func (s *TenantRestoreService) finish(ctx context.Context, restore *models.BackupRestore, status, phase string, cause error) (*models.BackupRestore, error) {
	finalCtx, cancel := finalizeContext(ctx)
	defer cancel()
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	leftSuspended := true
	acct, err := s.accounts.FindByID(finalCtx, restore.TenantID)
	switch {
	case err != nil:
		return restore, errors.Join(cause, fmt.Errorf("backup restore: read account status: %w", err))
	case acct != nil:
		leftSuspended = acct.Status == models.StatusSuspended
	}
	if err := s.restores.Finish(finalCtx, restore.ID, status, phase, message, leftSuspended); err != nil {
		cause = errors.Join(cause, fmt.Errorf("backup restore: record outcome: %w", err))
	} else {
		restore.Status = status
		restore.Phase = phase
		restore.Error = message
		restore.LeftSuspended = leftSuspended
	}
	row, err := s.restores.FindByID(finalCtx, restore.ID)
	if err != nil {
		return restore, errors.Join(cause, fmt.Errorf("backup restore: read outcome: %w", err))
	}
	return row, cause
}

// restorableAccountStatus refuses a tenant the restore may not run against:
// an active one the caller did not allow to be suspended, or one that is
// neither active nor suspended.
func restorableAccountStatus(acct *models.Account, req TenantRestoreRequest) error {
	switch acct.Status {
	case models.StatusSuspended:
		return nil
	case models.StatusActive:
		if req.AutoSuspend {
			return nil
		}
		return fmt.Errorf("%w: account %s is %q", ErrRestoreRequiresSuspendedAccount, acct.ID, acct.Status)
	default:
		return fmt.Errorf("backup restore: account %s is %q", acct.ID, acct.Status)
	}
}

// republishRestoredZones bumps the serial of every zone of accountID and
// pushes each again.
func republishRestoredZones(ctx context.Context, db *sql.DB, events *EventDispatcher, accountID uuid.UUID) error {
	rows, err := db.QueryContext(ctx, `UPDATE dns_zones z SET serial = z.serial + 1, updated_at = NOW()
		FROM domains d WHERE d.id = z.domain_id AND d.account_id = $1 AND d.status <> 'deleted'
		RETURNING d.id, d.name`, accountID)
	if err != nil {
		return fmt.Errorf("republish restored zones: %w", err)
	}
	var domains []models.Domain
	for rows.Next() {
		d := models.Domain{AccountID: accountID}
		if err := rows.Scan(&d.ID, &d.Name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("republish restored zones: %w", err)
		}
		domains = append(domains, d)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("republish restored zones: %w", err)
	}
	if events == nil {
		return nil
	}
	for i := range domains {
		events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: accountID, Domain: &domains[i]})
	}
	return nil
}
