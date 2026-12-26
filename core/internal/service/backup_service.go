package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

var ErrRestoreRequiresSuspendedAccount = errors.New("backup: account must be suspended before restore")

// ErrRestoreSnapshotUnreachable marks a restore refused because the node that
// now hosts the account cannot be shown to read the snapshot's repository.
var ErrRestoreSnapshotUnreachable = errors.New("backup: the account's current node cannot read this snapshot")

// ErrRestoreLiveDataUntouched marks a restore that stopped before the agent
// changed the tenant's live files or databases, so the tenant can go back
// online exactly as it was. A restore error without it may have left live
// data half-replaced, or its effect is unknown.
var ErrRestoreLiveDataUntouched = errors.New("backup: restore stopped before live data was changed")

// ErrBackupRepositoryMismatch marks two nodes whose backup configs do not
// point at the same restic repository, so one cannot read what the other
// wrote.
var ErrBackupRepositoryMismatch = errors.New("backup repository settings are not compatible")

// ErrBackupRepositoryBusy marks a forget refused because a backup, a full
// restore, or an account migration is using the snapshot's repository. The
// agent prunes under an exclusive restic lock, which would fail that job or
// remove the snapshot a restore is reading. Retry once the job is done.
var ErrBackupRepositoryBusy = repo.ErrBackupRepositoryBusy

// ErrBackupNodeTimeout marks an agent deadline. Avoid spending the same
// time on every other account on an unresponsive node in this pass.
var ErrBackupNodeTimeout = errors.New("backup: the node did not finish in time")

// Limits of one agent call, far above what a large tenant needs. They match
// AccountMigrationJobTimeout and RestoreJobTimeout, which already bound the
// same work elsewhere. Tests shorten them.
var (
	backupCallTimeout = AccountMigrationJobTimeout
	forgetCallTimeout = RestoreJobTimeout
)

// The agent can report the RPC deadline before the local timer fires.
func nodeCallError(parent, callCtx context.Context, err error) error {
	if parent.Err() == nil && (errors.Is(callCtx.Err(), context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrBackupNodeTimeout, err)
	}
	return err
}

// BackupService orchestrates per-tenant backup, restore, and
// forget calls against the agent. Catalog rows are panel-owned;
// agent reports back the snapshot id + bytes + sha256 that the
// service writes onto the row.
//
// Phase 2: the service exposes the imperative methods. Phase 3
// wraps these in a nightly cron + retention sweep — the methods
// here are the unit of work that scheduler consumes.
type BackupService struct {
	db       *sql.DB
	logger   *slog.Logger
	configs  *repo.BackupConfigRepo
	catalog  *repo.BackupRepo
	events   *repo.NodeEventRepo
	eventBus *EventDispatcher
	nodes    *repo.NodeRepo
	accounts *repo.AccountRepo
	users    *repo.UserRepo

	// dial is overridable for tests; production pins each mTLS dial
	// to the node whose AgentURL it targets.
	dial AgentDialer
}

// NewBackupService builds a service. nodeTLS, when non-nil, is the
// panel's agent dial material; each dial is pinned to the node it
// targets. Pass nil only for HTTP-only deployments / tests against
// bufconn.
func NewBackupService(
	db *sql.DB,
	logger *slog.Logger,
	nodeTLS *agentclient.NodeTLS,
	configs *repo.BackupConfigRepo,
) *BackupService {
	if logger == nil {
		logger = slog.Default()
	}
	dial := newAgentDialer(nodeTLS)
	return &BackupService{
		db:       db,
		logger:   logger,
		configs:  configs,
		catalog:  repo.NewBackupRepo(db),
		events:   repo.NewNodeEventRepo(db),
		nodes:    repo.NewNodeRepo(db),
		accounts: repo.NewAccountRepo(db),
		users:    repo.NewUserRepo(db),
		dial:     dial,
	}
}

// WithDialer overrides the agent dialer. Tests only.
func (s *BackupService) WithDialer(fn AgentDialer) {
	if fn != nil {
		s.dial = fn
	}
}

// WithEvents attaches the panel event dispatcher so generic
// webhook subscribers can observe backup lifecycle events.
func (s *BackupService) WithEvents(events *EventDispatcher) *BackupService {
	s.eventBus = events
	return s
}

// RunBackupForAccount inserts a running catalog row, calls
// BackupTenant against the account's node while keeping the row's
// heartbeat fresh, and finalises the row with the agent-reported
// snapshot id + bytes + sha256. Per-step agent failures land as
// catalog status="failed" with the error message; transport failures
// and a cancelled ctx also mark the row failed, and surface the error
// so callers can retry on a higher level.
func (s *BackupService) RunBackupForAccount(ctx context.Context, accountID uuid.UUID, retentionClass string) (*models.Backup, error) {
	return s.runBackup(ctx, ctx, accountID, retentionClass, nil)
}

// RunTrackedBackup is RunBackupForAccount for a caller that follows the
// backup by its catalog row. started gets the row's id once the row exists.
// While a backup of the account runs, it starts no other: started gets the id
// of that one, and its row is returned. Only startCtx follows the HTTP
// request. Once the insert commits, the job owns the row even if the
// request was cancelled during Commit.
func (s *BackupService) RunTrackedBackup(ctx, startCtx context.Context, accountID uuid.UUID, retentionClass string, started func(uuid.UUID)) (*models.Backup, error) {
	return s.runBackup(ctx, startCtx, accountID, retentionClass, started)
}

func (s *BackupService) runBackup(ctx, startCtx context.Context, accountID uuid.UUID, retentionClass string, started func(uuid.UUID)) (*models.Backup, error) {
	if retentionClass == "" {
		retentionClass = models.BackupRetentionDaily
	}

	acct, err := s.accounts.FindByID(startCtx, accountID)
	if err != nil {
		return nil, fmt.Errorf("backup: load account %s: %w", accountID, err)
	}
	if acct == nil || acct.NodeID == nil {
		return nil, fmt.Errorf("backup: account %s has no node assigned", accountID)
	}
	node, err := s.nodes.FindByID(startCtx, *acct.NodeID)
	if err != nil {
		return nil, fmt.Errorf("backup: load node: %w", err)
	}
	if node == nil {
		return nil, fmt.Errorf("backup: node %s missing", *acct.NodeID)
	}

	cfg, err := s.configs.Get(startCtx, node.ID)
	if err != nil {
		return nil, fmt.Errorf("backup: node config: %w", err)
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("backup: node %s has backups disabled", node.ID)
	}
	pending := &models.Backup{
		TenantID:       acct.ID,
		NodeID:         node.ID,
		RetentionClass: retentionClass,
		Status:         models.BackupStatusRunning,
	}
	if started == nil {
		release, err := repo.LockBackupRepository(ctx, s.db, node.ID, false)
		if err != nil {
			return nil, err
		}
		defer release()
		err = s.catalog.Insert(ctx, pending)
		if err != nil {
			return nil, fmt.Errorf("backup: insert catalog row: %w", err)
		}
	} else {
		// Publish one row across replicas before waiting for a cleanup.
		// Only its owner may pin a repository connection.
		running, err := s.catalog.InsertUnlessRunning(startCtx, pending, time.Now().Add(-JobStaleAfter))
		if err != nil {
			return nil, fmt.Errorf("backup: insert catalog row: %w", err)
		}
		if running != nil {
			started(running.ID)
			return running, nil
		}
		started(pending.ID)
	}

	// From here on the row must be finished even when ctx is cancelled
	// under us: a row left running looks like a backup in flight and
	// would skip the tenant for the rest of the day. The heartbeat keeps
	// the row distinguishable from one left behind by a dead panel.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	stopBeat := keepAlive(runCtx, JobHeartbeatInterval, func(beatCtx context.Context) error {
		return s.catalog.Heartbeat(beatCtx, pending.ID)
	}, cancelRun, s.logger)
	defer stopBeat()

	s.emitBackupEvent(runCtx, node.ID, pending.ID, "backup_started", models.EventSeverityInfo,
		"Backup started",
		map[string]any{
			"account_id":      acct.ID.String(),
			"retention_class": retentionClass,
		})
	fail := func(message string, cause error) (*models.Backup, error) {
		stopBeat()
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		if err := s.catalog.MarkResult(finalCtx, pending.ID, models.BackupStatusFailed, "", "", message, 0); err != nil {
			s.logger.ErrorContext(finalCtx, "backup: record failed run",
				"catalog_id", pending.ID, "account_id", acct.ID, "error", err)
		}
		s.emitBackupEvent(finalCtx, node.ID, pending.ID, "backup_failed", models.EventSeverityError,
			"Backup failed: "+message,
			map[string]any{
				"account_id":      acct.ID.String(),
				"retention_class": retentionClass,
				"error":           message,
			})
		s.emitPanelEvent(finalCtx, Event{Type: EventBackupFailed, AccountID: acct.ID})
		return nil, cause
	}

	if started != nil {
		release, err := repo.LockBackupRepository(runCtx, s.db, node.ID, false)
		if err != nil {
			return fail(err.Error(), err)
		}
		defer release()
	}

	cli, err := s.dial(node.ID, node.AgentURL)
	if err != nil {
		return fail("dial: "+err.Error(), fmt.Errorf("backup: dial agent: %w", err))
	}
	defer cli.Close() //nolint:errcheck

	username, err := s.usernameFor(runCtx, acct.UserID)
	if err != nil {
		return fail("username lookup: "+err.Error(), fmt.Errorf("backup: username lookup: %w", err))
	}
	callCtx, cancelCall := context.WithTimeout(runCtx, backupCallTimeout)
	defer cancelCall()
	res, err := cli.BackupTenant(callCtx, &agentv1.BackupTenantRequest{
		TenantId:       acct.ID.String(),
		Username:       username,
		RetentionClass: retentionClass,
		CatalogId:      pending.ID.String(),
	})
	if err != nil {
		err = nodeCallError(runCtx, callCtx, err)
		return fail(err.Error(), fmt.Errorf("backup: agent rpc: %w", err))
	}
	if !res.Success {
		return fail(res.FailedStep+": "+res.Message,
			fmt.Errorf("backup: agent reported failure at step %s: %s", res.FailedStep, res.Message))
	}

	// The snapshot exists in the repository now; recording it must not be
	// lost to a caller that went away in the meantime.
	stopBeat()
	finalCtx, cancelFinal := finalizeContext(ctx)
	defer cancelFinal()
	if err := s.catalog.MarkResult(finalCtx, pending.ID, models.BackupStatusSuccess, res.SnapshotId, res.Sha256, "", res.Bytes); err != nil {
		if errors.Is(err, repo.ErrBackupNotFound) {
			// The row went away while the agent ran, which deleting the
			// account does. Queue the snapshot so it does not stay in the
			// repository with nothing pointing at it.
			if qErr := s.catalog.QueueForget(finalCtx, node.ID, acct.ID, res.SnapshotId); qErr != nil {
				err = errors.Join(err, qErr)
			}
		}
		return fail("mark catalog success: "+err.Error(), fmt.Errorf("backup: mark catalog success: %w", err))
	}
	pending.Status = models.BackupStatusSuccess
	pending.ResticSnapshotID = res.SnapshotId
	pending.SHA256 = res.Sha256
	pending.Bytes = res.Bytes
	s.emitBackupEvent(finalCtx, node.ID, pending.ID, "backup_completed", models.EventSeverityInfo,
		"Backup completed",
		map[string]any{
			"account_id":      acct.ID.String(),
			"retention_class": retentionClass,
			"snapshot_id":     res.SnapshotId,
			"sha256":          res.Sha256,
			"bytes":           res.Bytes,
		})
	s.emitPanelEvent(finalCtx, Event{Type: EventBackupCompleted, AccountID: acct.ID})
	s.logger.Info("backup completed",
		"account_id", acct.ID, "node_id", node.ID,
		"snapshot_id", res.SnapshotId, "bytes", res.Bytes)
	return pending, nil
}

// RunRestore rolls a tenant account back to a named catalog row.
// The caller is responsible for flipping the account to suspended
// before invoking; the agent refuses a tenant that is not suspended
// in its desired state. The restore runs on the account's current
// node (see restoreNodeFor).
func (s *BackupService) RunRestore(ctx context.Context, catalogID uuid.UUID) error {
	return s.runRestore(ctx, catalogID, uuid.Nil)
}

// RunRestoreToNode restores a catalog snapshot onto targetNodeID.
// This is used by account migration after taking a source snapshot:
// the catalog row remains tied to the source node that produced the
// restic snapshot, while the restore RPC is sent to the destination
// node. Destination repo access is validated by higher-level
// migration preflight before calling this method.
func (s *BackupService) RunRestoreToNode(ctx context.Context, catalogID, targetNodeID uuid.UUID) error {
	if targetNodeID == uuid.Nil {
		return fmt.Errorf("backup: target node is required")
	}
	return s.runRestore(ctx, catalogID, targetNodeID)
}

func (s *BackupService) runRestore(ctx context.Context, catalogID, targetNodeID uuid.UUID) error {
	// Everything up to the RestoreTenant call leaves the tenant as it was.
	untouched := func(err error) error {
		return fmt.Errorf("%w: %w", ErrRestoreLiveDataUntouched, err)
	}
	row, err := s.findCatalog(ctx, catalogID)
	if err != nil {
		return untouched(err)
	}
	if row.Status != models.BackupStatusSuccess || row.ResticSnapshotID == "" {
		return untouched(fmt.Errorf("backup: catalog %s is not a successful snapshot", catalogID))
	}
	release, err := repo.LockBackupRepository(ctx, s.db, row.NodeID, false)
	if err != nil {
		return untouched(err)
	}
	defer release()
	// A forget may have won admission while this restore waited.
	if _, err := s.findCatalog(ctx, catalogID); err != nil {
		return untouched(err)
	}

	acct, err := s.accounts.FindByID(ctx, row.TenantID)
	if err != nil {
		return untouched(fmt.Errorf("backup: load account: %w", err))
	}
	if acct == nil {
		return untouched(fmt.Errorf("backup: account %s not found", row.TenantID))
	}
	if acct.Status != models.StatusSuspended {
		return untouched(fmt.Errorf("%w: account %s is %q", ErrRestoreRequiresSuspendedAccount, acct.ID, acct.Status))
	}
	restoreNodeID := targetNodeID
	if restoreNodeID == uuid.Nil {
		restoreNodeID, err = s.restoreNodeFor(ctx, row, acct)
		if err != nil {
			return untouched(err)
		}
	}
	node, err := s.nodes.FindByID(ctx, restoreNodeID)
	if err != nil {
		return untouched(fmt.Errorf("backup: load node: %w", err))
	}
	if node == nil {
		return untouched(fmt.Errorf("backup: node %s not found", restoreNodeID))
	}
	check := CheckPlacement
	if acct.NodeID != nil && *acct.NodeID == restoreNodeID {
		check = checkNodeReady
	}
	if err := check(ctx, s.db, node, string(acct.Kind)); err != nil {
		return untouched(fmt.Errorf("backup: node %s: %w", restoreNodeID, err))
	}
	s.emitBackupEvent(ctx, node.ID, row.ID, "restore_started", models.EventSeverityInfo,
		"Restore started",
		restoreEventMetadata(acct.ID, row.ResticSnapshotID, row.NodeID, restoreNodeID, ""))
	// Failure events must be recorded after a cancellation too; they are
	// how the operator finds out what happened.
	emitRestoreFailed := func(message string) {
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		s.emitBackupEvent(finalCtx, node.ID, row.ID, "restore_failed", models.EventSeverityError,
			"Restore failed: "+message,
			restoreEventMetadata(acct.ID, row.ResticSnapshotID, row.NodeID, restoreNodeID, message))
		s.emitPanelEvent(finalCtx, Event{Type: EventBackupFailed, AccountID: acct.ID})
	}

	cli, err := s.dial(node.ID, node.AgentURL)
	if err != nil {
		emitRestoreFailed("dial: " + err.Error())
		return untouched(fmt.Errorf("backup: dial agent: %w", err))
	}
	defer cli.Close() //nolint:errcheck

	username, err := s.usernameFor(ctx, acct.UserID)
	if err != nil {
		emitRestoreFailed("username lookup: " + err.Error())
		return untouched(fmt.Errorf("backup: username lookup: %w", err))
	}
	// A migration can spend its remaining job budget here. Bound direct
	// calls too, without shortening an existing migration deadline.
	callCtx, cancelCall := context.WithTimeout(ctx, backupCallTimeout)
	defer cancelCall()
	res, err := cli.RestoreTenant(callCtx, &agentv1.RestoreTenantRequest{
		TenantId:   acct.ID.String(),
		Username:   username,
		SnapshotId: row.ResticSnapshotID,
	})
	if err != nil {
		err = nodeCallError(ctx, callCtx, err)
		emitRestoreFailed(err.Error())
		wrapped := fmt.Errorf("backup: restore rpc: %w", err)
		if restoreRejectedBeforeStart(err) {
			return untouched(wrapped)
		}
		return wrapped
	}
	if !res.Success {
		emitRestoreFailed(res.FailedStep + ": " + res.Message)
		failed := fmt.Errorf("backup: restore failed at %s: %s", res.FailedStep, res.Message)
		if restoreStepBeforeLiveData(res.FailedStep) {
			return untouched(failed)
		}
		return failed
	}
	s.emitBackupEvent(ctx, node.ID, row.ID, "restore_completed", models.EventSeverityInfo,
		"Restore completed",
		restoreEventMetadata(acct.ID, row.ResticSnapshotID, row.NodeID, restoreNodeID, ""))
	s.emitPanelEvent(ctx, Event{Type: EventBackupRestored, AccountID: acct.ID})
	s.logger.Info("backup restored",
		"account_id", acct.ID, "node_id", node.ID, "source_node_id", row.NodeID,
		"snapshot_id", row.ResticSnapshotID)
	return nil
}

// restoreRejectedBeforeStart reports whether the agent turned the
// RestoreTenant call away before running it: a bad request, a tenant it
// does not know or still serves, or a caller it does not accept. Any other
// RPC error, a cut connection or a deadline included, may have come after
// the agent started replacing data.
func restoreRejectedBeforeStart(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound,
		codes.Unauthenticated, codes.PermissionDenied, codes.Unimplemented:
		return true
	default:
		return false
	}
}

// restoreStepBeforeLiveData reports whether a restore that failed at step
// stopped before touching live data. The agent restores into a staging
// directory and checks the manifest before it reloads any database
// (db_reload) or replaces the home directory (home_apply); an empty step is
// a check that failed before staging.
func restoreStepBeforeLiveData(step string) bool {
	switch step {
	case "", "stage", "restic_restore", "manifest_read":
		return true
	default:
		return false
	}
}

// restoreNodeFor picks the node a catalog snapshot is restored onto. A
// snapshot belongs to the node that took it, but after an account migration
// that node no longer hosts the tenant and restoring there would rebuild the
// site on the wrong server. The account's current node is used instead, and
// only when its backup config points at the snapshot's repository.
func (s *BackupService) restoreNodeFor(ctx context.Context, row *models.Backup, acct *models.Account) (uuid.UUID, error) {
	if acct.NodeID == nil {
		return uuid.Nil, fmt.Errorf("backup: account %s has no node assigned", acct.ID)
	}
	current := *acct.NodeID
	if current == row.NodeID {
		return current, nil
	}
	if err := checkSharedBackupRepository(ctx, s.configs, row.NodeID, current, false); err != nil {
		return uuid.Nil, fmt.Errorf("%w: snapshot %s was taken on node %s, account is on node %s: %w",
			ErrRestoreSnapshotUnreachable, row.ID, row.NodeID, current, err)
	}
	return current, nil
}

// checkSharedBackupRepository reports whether destNodeID can read snapshots
// sourceNodeID wrote. The source must be enabled for a migration's fresh
// backup, but restoring an existing snapshot does not use the source agent.
// Object-store credentials may differ.
func checkSharedBackupRepository(ctx context.Context, configs *repo.BackupConfigRepo, sourceNodeID, destNodeID uuid.UUID, requireSourceEnabled bool) error {
	if configs == nil {
		return fmt.Errorf("%w: backup configs are not available", ErrBackupRepositoryMismatch)
	}
	source, err := configs.Get(ctx, sourceNodeID)
	if err != nil {
		return fmt.Errorf("%w: backup config for node %s: %w", ErrBackupRepositoryMismatch, sourceNodeID, err)
	}
	dest, err := configs.Get(ctx, destNodeID)
	if err != nil {
		return fmt.Errorf("%w: backup config for node %s: %w", ErrBackupRepositoryMismatch, destNodeID, err)
	}
	return compareBackupRepositories(source, dest, requireSourceEnabled)
}

// compareBackupRepositories is checkSharedBackupRepository on loaded configs.
func compareBackupRepositories(source, dest *models.BackupConfig, requireSourceEnabled bool) error {
	switch {
	case requireSourceEnabled && !source.Enabled:
		return fmt.Errorf("%w: backups must be enabled on the source node", ErrBackupRepositoryMismatch)
	case !dest.Enabled:
		return fmt.Errorf("%w: backups must be enabled on the destination node", ErrBackupRepositoryMismatch)
	case strings.TrimSpace(source.RepoURL) == "" || strings.TrimSpace(dest.RepoURL) == "":
		return fmt.Errorf("%w: both nodes need a repository URL", ErrBackupRepositoryMismatch)
	case strings.TrimSpace(source.RepoPassphrase) == "" || strings.TrimSpace(dest.RepoPassphrase) == "":
		return fmt.Errorf("%w: both nodes need a repository passphrase", ErrBackupRepositoryMismatch)
	// The agent passes these values to restic unchanged. In particular,
	// whitespace can be part of the repository path, not just formatting.
	case source.RepoURL != dest.RepoURL,
		source.S3Endpoint != dest.S3Endpoint,
		source.S3Bucket != dest.S3Bucket,
		source.S3Region != dest.S3Region,
		source.RepoPassphrase != dest.RepoPassphrase:
		return fmt.Errorf("%w: the nodes point at different repositories", ErrBackupRepositoryMismatch)
	}
	// Matching filesystem paths on separate hosts do not establish shared
	// storage. Local repositories remain usable for same-node restores.
	if !remoteBackupRepository(source.RepoURL) {
		return fmt.Errorf("%w: cross-node restores require a remote repository", ErrBackupRepositoryMismatch)
	}
	return nil
}

func remoteBackupRepository(url string) bool {
	backend, _, remote := strings.Cut(url, ":")
	return remote && backend != "local" && !strings.Contains(backend, "/")
}

func restoreEventMetadata(accountID uuid.UUID, snapshotID string, sourceNodeID, restoreNodeID uuid.UUID, errMsg string) map[string]any {
	metadata := map[string]any{
		"account_id":  accountID.String(),
		"snapshot_id": snapshotID,
	}
	if sourceNodeID != uuid.Nil && restoreNodeID != uuid.Nil && sourceNodeID != restoreNodeID {
		metadata["source_node_id"] = sourceNodeID.String()
		metadata["target_node_id"] = restoreNodeID.String()
	}
	if errMsg != "" {
		metadata["error"] = errMsg
	}
	return metadata
}

// Forget drops a snapshot from the agent repo and removes the
// catalog row. Idempotent — already-forgotten snapshots succeed. It returns
// ErrBackupRepositoryBusy, and leaves the row, while the repository is in use.
func (s *BackupService) Forget(ctx context.Context, catalogID uuid.UUID) error {
	row, err := s.findCatalog(ctx, catalogID)
	if err != nil {
		return err
	}
	if row.ResticSnapshotID == "" {
		// Nothing on the agent — just drop the catalog row.
		return s.catalog.Delete(ctx, catalogID)
	}
	node, err := s.nodes.FindByID(ctx, row.NodeID)
	if err != nil {
		return fmt.Errorf("backup: load node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("backup: node %s not found", row.NodeID)
	}
	release, err := repo.LockBackupRepository(ctx, s.db, node.ID, true)
	if err != nil {
		return err
	}
	defer release()
	if err := s.checkRepositoryIdle(ctx, node.ID); err != nil {
		return err
	}
	s.emitBackupEvent(ctx, node.ID, row.ID, "backup_forget_started", models.EventSeverityInfo,
		"Backup forget started",
		map[string]any{"snapshot_id": row.ResticSnapshotID})
	emitForgetFailed := func(message string) {
		s.emitBackupEvent(ctx, node.ID, row.ID, "backup_forget_failed", models.EventSeverityError,
			"Backup forget failed: "+message,
			map[string]any{"snapshot_id": row.ResticSnapshotID, "error": message})
	}
	if err := s.forgetSnapshot(ctx, node, row.ResticSnapshotID); err != nil {
		emitForgetFailed(err.Error())
		return err
	}
	if err := s.catalog.Delete(ctx, catalogID); err != nil {
		emitForgetFailed("delete catalog row: " + err.Error())
		return fmt.Errorf("backup: delete catalog row: %w", err)
	}
	s.emitBackupEvent(ctx, node.ID, row.ID, "backup_forget_completed", models.EventSeverityInfo,
		"Backup forget completed",
		map[string]any{"snapshot_id": row.ResticSnapshotID})
	return nil
}

// ForgetPending forgets a snapshot queued after its catalog row went away and
// drops it from the queue. A failed attempt is recorded on the queued row
// for the next sweep. ErrBackupRepositoryBusy leaves the row as it was.
func (s *BackupService) ForgetPending(ctx context.Context, p *models.PendingBackupForget) (err error) {
	defer func() {
		if err == nil || errors.Is(err, ErrBackupRepositoryBusy) {
			return
		}
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		if recErr := s.catalog.RecordPendingForgetFailure(finalCtx, p.ID, err.Error()); recErr != nil {
			err = errors.Join(err, fmt.Errorf("backup: %w", recErr))
		}
	}()
	node, err := s.nodes.FindByID(ctx, p.NodeID)
	if err != nil {
		return fmt.Errorf("backup: load node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("backup: node %s not found", p.NodeID)
	}
	release, err := repo.LockBackupRepository(ctx, s.db, node.ID, true)
	if err != nil {
		return err
	}
	defer release()
	if err := s.checkRepositoryIdle(ctx, node.ID); err != nil {
		return err
	}
	if err := s.forgetSnapshot(ctx, node, p.SnapshotID); err != nil {
		return err
	}
	if err := s.catalog.DeletePendingForget(ctx, p.ID); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

// forgetSnapshot has node's agent forget snapshotID and prune its
// repository. A snapshot the repository no longer holds counts as forgotten.
func (s *BackupService) forgetSnapshot(ctx context.Context, node *models.Node, snapshotID string) error {
	cli, err := s.dial(node.ID, node.AgentURL)
	if err != nil {
		return fmt.Errorf("backup: dial agent: %w", err)
	}
	defer cli.Close() //nolint:errcheck
	callCtx, cancel := context.WithTimeout(ctx, forgetCallTimeout)
	defer cancel()
	res, err := cli.ForgetBackup(callCtx, &agentv1.ForgetBackupRequest{SnapshotId: snapshotID})
	if err != nil {
		return fmt.Errorf("backup: forget rpc: %w", nodeCallError(ctx, callCtx, err))
	}
	if !res.Success {
		return fmt.Errorf("backup: forget failed: %s", res.Message)
	}
	return nil
}

// HandOffNodeBackups runs before nodeID is deleted. Its catalog rows and
// queued forgets would go with it and leave their snapshots in the
// repository with nothing pointing at them, so they move to a node that
// shares the repository. With no such node the repository is nodeID's alone
// and stays in storage for the operator to remove; the snapshots the panel
// still tracks in it are counted for them.
func (s *BackupService) HandOffNodeBackups(ctx context.Context, nodeID uuid.UUID) (orphaned int, err error) {
	err = s.nodes.WithLocked(ctx, nodeID, func(db repo.DBTX, _ *models.Node) error {
		var handoffErr error
		orphaned, handoffErr = s.handOffNodeBackups(ctx, db, nodeID)
		return handoffErr
	})
	return orphaned, err
}

// DeleteNode keeps admission checks, snapshot handoff, and deletion in one
// transaction. The node lock also covers provider destruction, so a new
// migration cannot start between the checks and destroying its destination.
func (s *BackupService) DeleteNode(ctx context.Context, nodeID uuid.UUID, destroy func(context.Context, *models.Node) error) (orphaned int, err error) {
	err = s.nodes.DeleteWith(ctx, nodeID, func(db repo.DBTX, node *models.Node) error {
		var handoffErr error
		orphaned, handoffErr = s.handOffNodeBackups(ctx, db, nodeID)
		if handoffErr != nil {
			return handoffErr
		}
		if destroy != nil {
			return destroy(ctx, node)
		}
		return nil
	})
	return orphaned, err
}

func (s *BackupService) handOffNodeBackups(ctx context.Context, db repo.DBTX, nodeID uuid.UUID) (int, error) {
	catalog := repo.NewBackupRepo(db)
	n, err := catalog.CountNodeSnapshots(ctx, nodeID)
	if err != nil || n == 0 {
		return n, err
	}
	configs := s.configs.WithDB(db)
	own, err := configs.GetLocked(ctx, nodeID)
	if errors.Is(err, repo.ErrBackupConfigNotFound) {
		return 0, fmt.Errorf("%w: cannot locate node snapshots without its backup config", ErrBackupRepositoryMismatch)
	}
	if err != nil {
		return 0, fmt.Errorf("backup: config for node %s: %w", nodeID, err)
	}
	if strings.TrimSpace(own.RepoURL) == "" {
		return 0, fmt.Errorf("%w: cannot locate snapshots with an empty repository URL", ErrBackupRepositoryMismatch)
	}
	if !remoteBackupRepository(own.RepoURL) {
		return n, nil
	}
	shared := false
	for offset := 0; ; offset += backupSchedulerNodeScanLimit {
		nodes, _, err := repo.NewNodeRepo(db).List(ctx, backupSchedulerNodeScanLimit, offset)
		if err != nil {
			return 0, fmt.Errorf("backup: list nodes: %w", err)
		}
		for _, peer := range nodes {
			if peer.ID == nodeID {
				continue
			}
			cfg, err := configs.Get(ctx, peer.ID)
			if errors.Is(err, repo.ErrBackupConfigNotFound) {
				continue
			}
			if err != nil {
				return 0, fmt.Errorf("backup: config for node %s: %w", peer.ID, err)
			}
			if cfg.RepoURL != own.RepoURL {
				continue
			}
			shared = true
			if peer.Status != models.NodeStatusActive || peer.AgentURL == "" || peer.RevokedAt != nil || compareBackupRepositories(own, cfg, false) != nil {
				continue
			}
			// NOWAIT avoids opposite-direction handoffs deadlocking. Keep
			// the peer and its config stable until the source is deleted.
			var lockedID uuid.UUID
			if err := db.QueryRowContext(ctx, `SELECT id FROM nodes WHERE id = $1 FOR UPDATE NOWAIT`, peer.ID).Scan(&lockedID); err != nil {
				return 0, fmt.Errorf("backup: lock handoff peer: %w", err)
			}
			lockedPeer, err := repo.NewNodeRepo(db).FindByID(ctx, peer.ID)
			if err != nil {
				return 0, fmt.Errorf("backup: reload handoff peer: %w", err)
			}
			cfg, err = configs.GetLocked(ctx, peer.ID)
			if err != nil {
				return 0, fmt.Errorf("backup: lock handoff config: %w", err)
			}
			if lockedPeer.Status != models.NodeStatusActive || lockedPeer.AgentURL == "" || lockedPeer.RevokedAt != nil || compareBackupRepositories(own, cfg, false) != nil {
				continue
			}
			if err := catalog.PreserveNodeRetention(ctx, nodeID, own.RetentionDailyDays, own.RetentionWeeklyDays, own.RetentionMonthlyDays); err != nil {
				return 0, err
			}
			if err := catalog.MoveNodeSnapshots(ctx, nodeID, peer.ID); err != nil {
				return 0, fmt.Errorf("backup: %w", err)
			}
			return 0, nil
		}
		if len(nodes) < backupSchedulerNodeScanLimit {
			break
		}
	}
	if shared {
		return 0, fmt.Errorf("%w: no available node can take over the shared repository", ErrBackupRepositoryMismatch)
	}
	return n, nil
}

// checkRepositoryIdle returns ErrBackupRepositoryBusy while a backup,
// restore, or migration is running against nodeID's repository. A job that
// starts after the check waits for the repository lease before its RPC.
func (s *BackupService) checkRepositoryIdle(ctx context.Context, nodeID uuid.UUID) error {
	busy, err := s.catalog.RepositoryInUse(ctx, nodeID, time.Now().UTC().Add(-JobStaleAfter))
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if busy {
		return fmt.Errorf("%w: node %s", ErrBackupRepositoryBusy, nodeID)
	}
	return nil
}

// usernameFor returns the posix username for a tenant account.
// Loaded via UserRepo because Account doesn't carry the username
// directly (it lives on users.username).
func (s *BackupService) usernameFor(ctx context.Context, userID uuid.UUID) (string, error) {
	u, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("find user %s: %w", userID, err)
	}
	if u == nil {
		return "", fmt.Errorf("user %s not found", userID)
	}
	return u.Username, nil
}

func (s *BackupService) findCatalog(ctx context.Context, catalogID uuid.UUID) (*models.Backup, error) {
	row, err := s.catalog.FindByID(ctx, catalogID)
	if err != nil {
		return nil, fmt.Errorf("backup: load catalog row: %w", err)
	}
	return row, nil
}

func (s *BackupService) emitBackupEvent(ctx context.Context, nodeID, catalogID uuid.UUID, eventType, severity, message string, metadata map[string]any) {
	if s.events == nil || nodeID == uuid.Nil || catalogID == uuid.Nil {
		return
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["catalog_id"] = catalogID.String()
	body, err := json.Marshal(metadata)
	if err != nil {
		s.logger.Warn("backup event metadata marshal failed",
			"event_type", eventType, "catalog_id", catalogID, "error", err)
		body = []byte("{}")
	}
	_, err = s.events.Insert(ctx, &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      eventType + ":" + catalogID.String(),
		EventType:    eventType,
		Severity:     severity,
		ResourceType: "backup",
		ResourceID:   catalogID.String(),
		Message:      message,
		Metadata:     body,
	})
	if err != nil {
		s.logger.Warn("backup event insert failed",
			"event_type", eventType, "catalog_id", catalogID, "error", err)
	}
}

func (s *BackupService) emitPanelEvent(ctx context.Context, e Event) {
	if s.eventBus == nil || e.AccountID == uuid.Nil {
		return
	}
	s.eventBus.Emit(ctx, e)
}
