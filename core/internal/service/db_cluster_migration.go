package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ErrDbClusterMigrationNotFound marks operator-facing account or target-cluster
// misses so HTTP handlers can return 404 without parsing internal error text.
var ErrDbClusterMigrationNotFound = errors.New("db cluster migration target not found")

// DbClusterMigrationInput selects the account whose PostgreSQL databases move
// onto TargetClusterID.
type DbClusterMigrationInput struct {
	AccountID       uuid.UUID
	TargetClusterID uuid.UUID
}

// DBExportArtifact carries a database export from the exporter stage to the
// importer stage. Data holds the dump bytes in memory for the migration window;
// Ref is an optional opaque label for logging.
type DBExportArtifact struct {
	Ref   string
	Bytes int64
	Data  []byte
}

// SealedCredential carries a tenant DB role's password as ciphertext the panel
// never decrypts in-path. Sealed is AES-256-GCM(nonce||ct) of the password and
// Key is the panel-minted per-migration key the target agent unseals with. Both
// are transient (held only for the migration run, never persisted or logged).
type SealedCredential struct {
	Username string
	Sealed   []byte
	Key      []byte
}

// TenantDBExporter exports one tenant database from its source node.
type TenantDBExporter interface {
	ExportDatabase(ctx context.Context, account *models.Account, db *models.Database) (DBExportArtifact, error)
}

// CredentialRelay obtains the sealed credential for a tenant DB role from the
// source agent.
type CredentialRelay interface {
	SealedCredential(ctx context.Context, account *models.Account, db *models.Database) (SealedCredential, error)
}

// ClusterDBCreator creates the database and role on the target cluster leader
// using the relayed sealed credential. Implementations must be idempotent so a
// resumed migration can re-run safely.
type ClusterDBCreator interface {
	CreateOnCluster(ctx context.Context, cluster *models.DbCluster, db *models.Database, cred SealedCredential) error
}

// ClusterDBImporter loads an exported artifact into the cluster database,
// connecting as the migrated role via the relayed sealed credential (the tenant
// is not yet in the cluster agent's desired state at import time).
type ClusterDBImporter interface {
	ImportToCluster(ctx context.Context, cluster *models.DbCluster, db *models.Database, artifact DBExportArtifact, cred SealedCredential) error
}

// ParityChecker compares source vs cluster (table + row counts) before the
// panel pointer flip and returns an error describing any mismatch. The relayed
// credential is required because the target agent does not have tenant desired
// state until the pointer moves.
type ParityChecker interface {
	CheckParity(ctx context.Context, account *models.Account, cluster *models.DbCluster, db *models.Database, cred SealedCredential) error
}

// DbClusterMigrationService moves an account's node-local PostgreSQL databases
// onto a Patroni HA cluster, then flips accounts.db_cluster_id. It is the
// account->cluster analogue of TenantMigrationService (node->node). The data
// plane is injected so the state machine is testable with fakes; the real
// exporter/creator/importer/parity/credential-relay implementations are
// agent-backed. PostgreSQL-only by design: MariaDB users are localhost-scoped
// and wait for Phase G.
//
// accountSvc must carry the panel event dispatcher: suspend and resume only
// reach the agent through its tenant status hook, and an export taken while
// the agent still serves the site loses every write made after it.
type DbClusterMigrationService struct {
	logger     *slog.Logger
	accounts   *repo.AccountRepo
	databases  *repo.DatabaseRepo
	clusters   *repo.DbClusterRepo
	migrations *repo.DbClusterMigrationRepo
	accountSvc *AccountService

	exporter TenantDBExporter
	relay    CredentialRelay
	creator  ClusterDBCreator
	importer ClusterDBImporter
	parity   ParityChecker
}

func NewDbClusterMigrationService(
	db *sql.DB,
	accountSvc *AccountService,
	exporter TenantDBExporter,
	relay CredentialRelay,
	creator ClusterDBCreator,
	importer ClusterDBImporter,
	parity ParityChecker,
	logger *slog.Logger,
) *DbClusterMigrationService {
	if logger == nil {
		logger = slog.Default()
	}
	return &DbClusterMigrationService{
		logger:     logger,
		accounts:   repo.NewAccountRepo(db),
		databases:  repo.NewDatabaseRepo(db),
		clusters:   repo.NewDbClusterRepo(db),
		migrations: repo.NewDbClusterMigrationRepo(db),
		accountSvc: accountSvc,
		exporter:   exporter,
		relay:      relay,
		creator:    creator,
		importer:   importer,
		parity:     parity,
	}
}

// MigrateAccount starts a migration and runs it to completion in the
// caller's goroutine. The admin API uses Start and Run separately so the
// move can outlive the HTTP request.
func (s *DbClusterMigrationService) MigrateAccount(ctx context.Context, input DbClusterMigrationInput) (*models.DbClusterMigration, error) {
	migration, err := s.Start(ctx, input)
	if err != nil {
		return migration, err
	}
	return s.Run(ctx, migration)
}

// Start validates the move and claims a running migration row: a new one,
// or the account's incomplete one for the same cluster, which Run resumes.
// A row still running under another live run is refused with
// repo.ErrDbClusterMigrationInProgress, as is an account another restore or
// migration holds. Start does not touch the tenant.
func (s *DbClusterMigrationService) Start(ctx context.Context, input DbClusterMigrationInput) (*models.DbClusterMigration, error) {
	if input.AccountID == uuid.Nil {
		return nil, fmt.Errorf("db cluster migration: account id is required")
	}
	if input.TargetClusterID == uuid.Nil {
		return nil, fmt.Errorf("db cluster migration: target cluster id is required")
	}
	if s.exporter == nil || s.relay == nil || s.creator == nil || s.importer == nil || s.parity == nil {
		return nil, fmt.Errorf("db cluster migration: data plane is not fully configured")
	}
	if s.accountSvc == nil {
		return nil, fmt.Errorf("db cluster migration: account service is not configured")
	}

	acct, err := s.accounts.FindByID(ctx, input.AccountID)
	if err != nil {
		return nil, fmt.Errorf("db cluster migration: load account: %w", err)
	}
	if acct == nil || acct.Status == models.StatusDeleted {
		return nil, fmt.Errorf("db cluster migration: account %s: %w", input.AccountID, ErrDbClusterMigrationNotFound)
	}
	if acct.NodeID == nil {
		return nil, fmt.Errorf("db cluster migration: account %s has no source node", input.AccountID)
	}

	migration, err := s.migrations.FindLatestIncompleteForAccount(ctx, acct.ID, input.TargetClusterID)
	if err != nil {
		if !errors.Is(err, repo.ErrDbClusterMigrationNotFound) {
			return nil, fmt.Errorf("db cluster migration: load existing migration: %w", err)
		}
		migration = nil
	}
	accountAlreadyOnTarget := acct.DbClusterID != nil && *acct.DbClusterID == input.TargetClusterID
	if accountAlreadyOnTarget && migration == nil {
		return nil, fmt.Errorf("db cluster migration: account is already on cluster %s", input.TargetClusterID)
	}
	if acct.DbClusterID != nil && !accountAlreadyOnTarget {
		return nil, fmt.Errorf("db cluster migration: account is already on cluster %s; cluster-to-cluster migration is not supported", *acct.DbClusterID)
	}

	cluster, err := s.validateTargetCluster(ctx, input.TargetClusterID)
	if err != nil {
		return nil, err
	}
	pgDatabases, err := s.postgresDatabases(ctx, acct.ID)
	if err != nil {
		return nil, err
	}
	if !accountAlreadyOnTarget {
		if err := s.validateTargetCapacity(ctx, cluster, len(pgDatabases)); err != nil {
			return nil, err
		}
	}

	staleBefore := time.Now().UTC().Add(-JobStaleAfter)
	if migration == nil {
		sourceNodeID := *acct.NodeID
		migration = &models.DbClusterMigration{
			AccountID:         acct.ID,
			TargetClusterID:   cluster.ID,
			SourceNodeID:      &sourceNodeID,
			Phase:             models.DbClusterMigrationPhaseValidating,
			ReactivateAccount: acct.Status == models.StatusActive,
		}
		if err := s.migrations.InsertRunning(ctx, migration, staleBefore); err != nil {
			return nil, fmt.Errorf("db cluster migration: %w", err)
		}
		return migration, nil
	}
	if err := s.migrations.MarkRunning(ctx, migration, staleBefore); err != nil {
		return nil, fmt.Errorf("db cluster migration: resume migration: %w", err)
	}
	return migration, nil
}

// Abandon records that a started migration will not run, for example
// because the panel began shutting down before its job could start.
func (s *DbClusterMigrationService) Abandon(ctx context.Context, migration *models.DbClusterMigration, cause error) (*models.DbClusterMigration, error) {
	return s.markFailed(ctx, migration, migration.Phase, cause)
}

// Run drives a started migration. It suspends the account, moves each
// PostgreSQL database (export -> create -> import -> verify), flips the
// panel pointer, and reactivates. The pointer flip is the point of no
// return: failures before it roll the account back to its original status;
// failures after it are forward-only (the migration is resumable). Run keeps
// the row's heartbeat fresh, and the rollback and the failure record run on
// a context the caller cannot cancel.
func (s *DbClusterMigrationService) Run(ctx context.Context, migration *models.DbClusterMigration) (*models.DbClusterMigration, error) {
	if err := s.migrations.Heartbeat(ctx, migration.ID, migration.RunID); err != nil {
		return s.markFailed(ctx, migration, migration.Phase, fmt.Errorf("db cluster migration: check claim: %w", err))
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	// Cancellation starts compensation; the account remains claimed until
	// compensation and its synchronous agent pushes have finished.
	stopBeat := keepAlive(context.WithoutCancel(ctx), JobHeartbeatInterval, func(beatCtx context.Context) error {
		return s.migrations.Heartbeat(beatCtx, migration.ID, migration.RunID)
	}, cancelRun, s.logger)
	defer stopBeat()

	fail := func(phase string, cause error) (*models.DbClusterMigration, error) {
		return s.markFailed(ctx, migration, phase, cause)
	}
	setPhase := func(phase string) error {
		migration.Phase = phase
		return s.migrations.UpdatePhase(runCtx, migration.ID, migration.RunID, phase)
	}

	acct, err := s.accounts.FindByID(runCtx, migration.AccountID)
	if err != nil {
		return fail(migration.Phase, fmt.Errorf("db cluster migration: load account: %w", err))
	}
	if acct == nil || acct.Status == models.StatusDeleted {
		return fail(migration.Phase, fmt.Errorf("db cluster migration: account %s: %w", migration.AccountID, ErrDbClusterMigrationNotFound))
	}
	accountAlreadyOnTarget := acct.DbClusterID != nil && *acct.DbClusterID == migration.TargetClusterID
	if acct.DbClusterID != nil && !accountAlreadyOnTarget {
		return fail(migration.Phase, fmt.Errorf("db cluster migration: account moved to cluster %s", *acct.DbClusterID))
	}
	cluster, err := s.validateTargetCluster(runCtx, migration.TargetClusterID)
	if err != nil {
		return fail(migration.Phase, err)
	}
	pgDatabases, err := s.postgresDatabases(runCtx, acct.ID)
	if err != nil {
		return fail(migration.Phase, err)
	}
	originalStatus := acct.Status

	reactivateAfterPointer := migration.ReactivateAccount
	reactivateOnRollback := !accountAlreadyOnTarget && (migration.ReactivateAccount || originalStatus == models.StatusActive)
	rollback := func(phase string, cause error) (*models.DbClusterMigration, error) {
		if reactivateOnRollback {
			finalCtx, cancel := finalizeContext(ctx)
			defer cancel()
			if err := s.migrations.Heartbeat(finalCtx, migration.ID, migration.RunID); err != nil {
				return s.markFailed(ctx, migration, phase, errors.Join(cause, fmt.Errorf("db cluster migration: check rollback claim: %w", err)))
			}
			if err := s.reactivateAccount(finalCtx, acct.ID); err != nil {
				s.logger.ErrorContext(finalCtx, "db cluster migration rollback: reactivate failed", "account_id", acct.ID, "error", err)
				cause = errors.Join(cause, fmt.Errorf("db cluster migration: rollback reactivate account: %w", err))
			}
		}
		return s.markFailed(ctx, migration, phase, cause)
	}

	// Panel status is not an acknowledgement: an earlier asynchronous push
	// or interrupted run may have left the agent active. Confirm suspension
	// on every pre-pointer run before exporting anything.
	if !accountAlreadyOnTarget {
		if err := setPhase(models.DbClusterMigrationPhaseSuspending); err != nil {
			return fail(models.DbClusterMigrationPhaseSuspending, err)
		}
		suspendCtx, suspendPushed := SynchronousAgentPushes(runCtx)
		if err := s.accountSvc.suspendForJob(suspendCtx, acct.ID); err != nil {
			return rollback(models.DbClusterMigrationPhaseSuspending, fmt.Errorf("db cluster migration: suspend account: %w", err))
		}
		if err := suspendPushed(); err != nil {
			return rollback(models.DbClusterMigrationPhaseSuspending, fmt.Errorf("db cluster migration: suspend tenant on agent: %w", err))
		}
	}

	if !accountAlreadyOnTarget {
		for i := range pgDatabases {
			if err := s.migrateDatabase(runCtx, migration, setPhase, acct, cluster, &pgDatabases[i]); err != nil {
				return rollback(migration.Phase, err)
			}
		}

		// Point of no return: flip the panel pointer. Forward-only afterwards.
		if err := setPhase(models.DbClusterMigrationPhaseMovingPanelPointer); err != nil {
			return rollback(models.DbClusterMigrationPhaseMovingPanelPointer, err)
		}
		if err := s.migrations.MoveAccountToCluster(runCtx, migration); err != nil {
			return rollback(models.DbClusterMigrationPhaseMovingPanelPointer, fmt.Errorf("db cluster migration: move panel pointer: %w", err))
		}
	}

	if reactivateAfterPointer {
		if err := setPhase(models.DbClusterMigrationPhaseResuming); err != nil {
			return fail(models.DbClusterMigrationPhaseResuming, err)
		}
		if err := s.reactivateAccount(runCtx, acct.ID); err != nil {
			return fail(models.DbClusterMigrationPhaseResuming, fmt.Errorf("db cluster migration: reactivate account: %w", err))
		}
	}

	finalCtx, cancelFinal := finalizeContext(ctx)
	defer cancelFinal()
	if err := s.migrations.MarkSucceeded(finalCtx, migration.ID, migration.RunID); err != nil {
		return s.markFailed(ctx, migration, models.DbClusterMigrationPhaseCompleted, err)
	}
	return s.migrations.FindByID(finalCtx, migration.ID)
}

// Keep the run claimed until the agent has resumed the tenant. Otherwise a
// retry can suspend it and then be overtaken by the old activation push.
func (s *DbClusterMigrationService) reactivateAccount(ctx context.Context, accountID uuid.UUID) error {
	pushCtx, pushed := SynchronousAgentPushes(ctx)
	err := s.accountSvc.activateForJob(pushCtx, accountID)
	return errors.Join(err, pushed())
}

// markFailed records cause on the migration row and returns the stored row
// with cause. It runs on a finalisation context so a cancelled caller cannot
// leave the row running.
func (s *DbClusterMigrationService) markFailed(ctx context.Context, migration *models.DbClusterMigration, phase string, cause error) (*models.DbClusterMigration, error) {
	if cause == nil {
		cause = errors.New("db cluster migration failed")
	}
	finalCtx, cancel := finalizeContext(ctx)
	defer cancel()
	if err := s.migrations.MarkFailed(finalCtx, migration.ID, migration.RunID, phase, cause.Error()); err != nil {
		s.logger.ErrorContext(finalCtx, "mark db cluster migration failed", "migration_id", migration.ID, "error", err)
		cause = errors.Join(cause, fmt.Errorf("record db cluster migration failure: %w", err))
	}
	if row, err := s.migrations.FindByID(finalCtx, migration.ID); err == nil {
		return row, cause
	}
	migration.Status = models.DbClusterMigrationStatusFailed
	migration.Phase = phase
	migration.Error = cause.Error()
	return migration, cause
}

// migrateDatabase records progress for one database. Every pre-pointer retry
// copies it again: rollback or another account job may have reopened source
// writes since the previous copy, even if that copy completed.
func (s *DbClusterMigrationService) migrateDatabase(
	ctx context.Context,
	migration *models.DbClusterMigration,
	setPhase func(string) error,
	acct *models.Account,
	cluster *models.DbCluster,
	dbRow *models.Database,
) error {
	progress := &models.DbClusterMigrationDatabase{MigrationID: migration.ID, DatabaseID: dbRow.ID}
	dbFail := func(cause error) error {
		progress.Phase = models.DbClusterMigrationDBPhaseFailed
		progress.Error = cause.Error()
		finalCtx, cancel := finalizeContext(ctx)
		defer cancel()
		if err := s.migrations.UpsertDatabase(finalCtx, migration.RunID, progress); err != nil {
			s.logger.Warn("record db migration failure", "database_id", dbRow.ID, "error", err)
			cause = errors.Join(cause, fmt.Errorf("record database failure: %w", err))
		}
		return cause
	}
	advance := func(migPhase, dbPhase string) error {
		if err := setPhase(migPhase); err != nil {
			return err
		}
		progress.Phase = dbPhase
		return s.migrations.UpsertDatabase(ctx, migration.RunID, progress)
	}

	if err := advance(models.DbClusterMigrationPhaseExporting, models.DbClusterMigrationDBPhaseExporting); err != nil {
		return err
	}
	artifact, err := s.exporter.ExportDatabase(ctx, acct, dbRow)
	if err != nil {
		return dbFail(fmt.Errorf("db cluster migration: export %s: %w", dbRow.Name, err))
	}
	progress.Bytes = artifact.Bytes

	if err := advance(models.DbClusterMigrationPhaseCreatingOnCluster, models.DbClusterMigrationDBPhaseCreating); err != nil {
		return err
	}
	cred, err := s.relay.SealedCredential(ctx, acct, dbRow)
	if err != nil {
		return dbFail(fmt.Errorf("db cluster migration: relay credential for %s: %w", dbRow.Name, err))
	}
	if err := s.creator.CreateOnCluster(ctx, cluster, dbRow, cred); err != nil {
		return dbFail(fmt.Errorf("db cluster migration: create %s on cluster: %w", dbRow.Name, err))
	}

	if err := advance(models.DbClusterMigrationPhaseImporting, models.DbClusterMigrationDBPhaseImporting); err != nil {
		return err
	}
	if err := s.importer.ImportToCluster(ctx, cluster, dbRow, artifact, cred); err != nil {
		return dbFail(fmt.Errorf("db cluster migration: import %s: %w", dbRow.Name, err))
	}

	if err := advance(models.DbClusterMigrationPhaseVerifying, models.DbClusterMigrationDBPhaseVerifying); err != nil {
		return err
	}
	if err := s.parity.CheckParity(ctx, acct, cluster, dbRow, cred); err != nil {
		return dbFail(fmt.Errorf("db cluster migration: verify %s: %w", dbRow.Name, err))
	}

	progress.Phase = models.DbClusterMigrationDBPhaseCompleted
	progress.Error = ""
	return s.migrations.UpsertDatabase(ctx, migration.RunID, progress)
}

func (s *DbClusterMigrationService) validateTargetCluster(ctx context.Context, clusterID uuid.UUID) (*models.DbCluster, error) {
	cluster, err := s.clusters.FindByID(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("db cluster migration: load target cluster: %w", err)
	}
	if cluster == nil {
		return nil, fmt.Errorf("db cluster migration: target cluster %s: %w", clusterID, ErrDbClusterMigrationNotFound)
	}
	if cluster.Engine != models.DbClusterEnginePostgreSQL {
		return nil, fmt.Errorf("db cluster migration: target cluster %s is not a PostgreSQL cluster", clusterID)
	}
	if cluster.Status != models.DbClusterStatusActive {
		return nil, fmt.Errorf("db cluster migration: target cluster %s is not active", clusterID)
	}
	if strings.TrimSpace(cluster.EndpointHost) == "" || cluster.WritePort <= 0 {
		return nil, fmt.Errorf("db cluster migration: target cluster %s has no write endpoint", clusterID)
	}
	members, err := s.clusters.ListMembers(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("db cluster migration: list cluster members: %w", err)
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("db cluster migration: target cluster %s has no members", clusterID)
	}
	return cluster, nil
}

func (s *DbClusterMigrationService) validateTargetCapacity(ctx context.Context, cluster *models.DbCluster, movingDatabases int) error {
	if cluster.MaxDatabases == 0 || movingDatabases == 0 {
		return nil
	}
	count, err := s.clusters.CountDatabases(ctx, cluster.ID)
	if err != nil {
		return fmt.Errorf("db cluster migration: count cluster databases: %w", err)
	}
	if count+movingDatabases > cluster.MaxDatabases {
		return fmt.Errorf("db cluster migration: target cluster %s does not have room for %d PostgreSQL databases", cluster.ID, movingDatabases)
	}
	return nil
}

func (s *DbClusterMigrationService) postgresDatabases(ctx context.Context, accountID uuid.UUID) ([]models.Database, error) {
	all, err := s.databases.ListByAccount(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("db cluster migration: list account databases: %w", err)
	}
	var pg []models.Database
	for _, d := range all {
		if d.Engine == models.DbClusterEnginePostgreSQL {
			pg = append(pg, d)
		}
	}
	return pg, nil
}
