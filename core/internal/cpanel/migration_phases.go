package cpanel

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ErrPhaseNotReady reports that a phase is waiting on something outside the
// panel: a backup cPanel is still writing, an archive the operator has not
// uploaded, a tenant the node has not finished provisioning. The runner leaves
// the job where it is and looks again on the next tick, because none of these
// is a reason to fail an import.
var ErrPhaseNotReady = errors.New("cpanel migration: the phase is waiting")

// cpanelTenantNamespace scopes the tenant-id derivation, so a job id can never
// collide with an unrelated derived identifier in this fleet.
var cpanelTenantNamespace = uuid.MustParse("13a45a9c-0231-49ac-897d-79acf4ea37a3")

// TenantIDForJob is the destination tenant a job stages and applies under.
//
// The node labels a staging slot with the tenant id at StageArchive and
// refuses to apply that slot to any other tenant, but the account is not
// created until three phases later, from a plan that only exists once the
// archive has been staged and parsed. Deriving the id from the job id settles
// it before the fetch: it is stable across a reclaim, needs no extra column,
// and the importer creates the account under exactly this id.
func TenantIDForJob(jobID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(cpanelTenantNamespace, jobID[:])
}

// dialNode opens the destination node's migration client for one phase.
func (s *MigrationService) dialNode(ctx context.Context, job *models.CpanelMigration) (agentv1.MigrationServiceClient, func() error, error) {
	if job.NodeID == nil {
		return nil, nil, errors.New("cpanel migration: the job has no destination node")
	}
	if s.agent == nil {
		return nil, nil, errors.New("cpanel migration: no node dialer is configured")
	}
	return s.agent(ctx, *job.NodeID)
}

// phaseStaging gets the archive onto the destination node.
//
// A remote job has the node pull it from the source. An upload job waits here
// for the operator's upload instead: it never calls StageArchive, and the
// upload stream is the only place its slot can come from.
func (s *MigrationService) phaseStaging(ctx context.Context, job *models.CpanelMigration) error {
	if job.SourceKind == models.CpanelMigrationSourceUpload {
		if err := s.ensureDestinationNode(ctx, job); err != nil {
			return err
		}
		if job.StagingID == "" {
			return fmt.Errorf("%w for the operator's archive upload", ErrPhaseNotReady)
		}
		staged, err := s.StagedArchiveOffset(ctx, job)
		if err != nil {
			return err
		}
		if job.ArchiveBytes <= 0 || staged > job.ArchiveBytes {
			return errors.New("cpanel migration: staged archive size differs from the declared total")
		}
		// Only the accepted final range advances the phase, in the same
		// transaction that excludes another upload or runner claim.
		return fmt.Errorf("%w for the completed archive upload", ErrPhaseNotReady)
	}

	source, err := s.SourceFor(job)
	if err != nil {
		return err
	}
	if err := s.ensureDestinationNode(ctx, job); err != nil {
		return err
	}
	client, closeConn, err := s.dialNode(ctx, job)
	if err != nil {
		return err
	}
	defer closeConn() //nolint:errcheck

	// Sized before the fetch: an archive the node cannot hold should be
	// refused here rather than after hours of transfer. The empty staging_id
	// form reports the staging area itself, which is all that exists yet.
	statusCtx, cancel := context.WithTimeout(ctx, nodeCallTimeout)
	defer cancel()
	status, err := client.GetStagingStatus(statusCtx, &agentv1.GetStagingStatusRequest{})
	if err != nil {
		return fmt.Errorf("cpanel migration: read the node's staging status: %w", err)
	}
	if err := checkDestinationRoom(status.GetFreeBytes(), uint64(max(job.ArchiveBytes, 0))); err != nil { // #nosec G115 -- clamped non-negative
		return err
	}

	password, err := generateFTPPassword()
	if err != nil {
		return err
	}
	state := job.SourceState
	state.FTPUser = ftpUserForJob(job.ID)
	if err := s.store.AttachSourceState(ctx, job.ID, state); err != nil {
		return retryPhase(err)
	}
	// Only a reclaimed attempt needs the pre-mint revoke. The job itself
	// carries the durable flag so panic cleanup also knows what to revoke.
	attempt := *job
	job.SourceState = state
	resp, err := runStaging(ctx, &attempt, source, client, password)
	if err != nil {
		return err
	}
	state.FTPUser = ""
	if err := s.store.AttachSourceState(ctx, job.ID, state); err != nil {
		return retryPhase(err)
	}
	job.SourceState = state
	if resp.GetStagingId() == "" {
		return errors.New("cpanel migration: the node fetched the archive but named no staging slot")
	}
	size := resp.GetArchiveBytes()
	if size > math.MaxInt64 {
		return errors.New("cpanel migration: the node reported an invalid archive size")
	}
	archiveBytes := int64(size)
	if err := s.store.AttachStaging(ctx, job.ID, resp.GetStagingId(), archiveBytes); err != nil {
		return retryPhase(err)
	}
	job.StagingID = resp.GetStagingId()
	job.ArchiveBytes = archiveBytes
	return nil
}

func (s *MigrationService) ensureDestinationNode(ctx context.Context, job *models.CpanelMigration) error {
	if job.NodeID != nil {
		return nil
	}
	if s.placement == nil || s.nodes == nil {
		return errors.New("cpanel migration: no destination placement is configured")
	}
	allowed, err := s.allowedNodes(ctx, job)
	if err != nil {
		return err
	}
	id, err := s.placement(ctx, job.PlanID, allowed)
	if err != nil {
		return err
	}
	node, err := s.nodes(ctx, id)
	if err != nil {
		return retryPhase(fmt.Errorf("cpanel migration: load the placed node: %w", err))
	}
	if node == nil {
		return fmt.Errorf("cpanel migration: placed node %s not found", id)
	}
	if err := node.CheckKind(models.KindHosting); err != nil {
		return err
	}
	if err := s.store.AttachNode(ctx, job.ID, id); err != nil {
		return retryPhase(err)
	}
	job.NodeID = &id
	return nil
}

// phaseParsing reads the archive's configuration out of the node and turns it
// into the plan the operator reviews. The bulk archive never crosses to the
// panel; only the filtered metadata tar does.
func (s *MigrationService) phaseParsing(ctx context.Context, job *models.CpanelMigration) error {
	if job.StagingID == "" {
		return errors.New("cpanel migration: parsing needs a staged archive")
	}
	client, closeConn, err := s.dialNode(ctx, job)
	if err != nil {
		return err
	}
	defer closeConn() //nolint:errcheck

	callCtx, cancel := context.WithTimeout(ctx, nodeWorkTimeout)
	defer cancel()
	stream, err := client.ExtractMetadata(callCtx, &agentv1.ExtractMetadataRequest{StagingId: job.StagingID})
	if err != nil {
		return fmt.Errorf("cpanel migration: read the archive metadata: %w", nodeWorkError(ctx, callCtx, err))
	}
	_, encoded, err := runParsing(stream)
	if err != nil {
		return nodeWorkError(ctx, callCtx, err)
	}
	if err := s.store.AttachPlan(ctx, job.ID, encoded); err != nil {
		return retryPhase(err)
	}
	job.PlanJSON = encoded
	return nil
}

// phaseApplying creates the panel rows the plan describes and waits for the
// destination node to finish provisioning the new tenant.
//
// The wait is not optional. Account creation emits a push the agent acts on in
// its own time, and the transfer that follows is refused outright against a
// tenant the node does not hold yet -- a refusal that re-fetching the archive
// would not fix, and by then the source credential is already revoked.
func (s *MigrationService) phaseApplying(ctx context.Context, job *models.CpanelMigration) error {
	if s.importer == nil {
		return errors.New("cpanel migration: no importer is configured")
	}
	if job.AccountID != nil && *job.AccountID != TenantIDForJob(job.ID) {
		return errors.New("cpanel migration: the account does not match the staged tenant")
	}
	if job.AccountID == nil {
		if err := s.importAccount(ctx, job); err != nil {
			return err
		}
	}
	if job.NodeID == nil {
		return errors.New("cpanel migration: the imported account was placed on no node")
	}
	if s.tenants == nil {
		return errors.New("cpanel migration: no tenant probe is configured")
	}
	probeCtx, cancel := context.WithTimeout(ctx, nodeCallTimeout)
	defer cancel()
	ready, err := s.tenants(probeCtx, *job.NodeID, *job.AccountID)
	if err != nil {
		return fmt.Errorf("cpanel migration: ask the node whether the tenant exists: %w", err)
	}
	if !ready {
		return fmt.Errorf("%w for the node to provision the imported account", ErrPhaseNotReady)
	}
	return nil
}

// importAccount resumes only the job's own tenant, reusing passwords committed
// before provisioning. account_id checkpoints a fully provisioned import;
// an interrupted attempt repeats resource creation and delivery until then.
func (s *MigrationService) importAccount(ctx context.Context, job *models.CpanelMigration) error {
	plan, err := decodeMigrationPlan(job.PlanJSON)
	if err != nil {
		return err
	}
	allowed, err := s.allowedNodes(ctx, job)
	if err != nil {
		return err
	}
	if len(allowed) > 0 && job.NodeID != nil && !slices.Contains(allowed, *job.NodeID) {
		return errors.New("cpanel migration: the destination node is no longer allocated to the operator")
	}
	tenantID := TenantIDForJob(job.ID)
	credentials, err := s.prepareImportCredentials(ctx, job, plan)
	if err != nil {
		return err
	}

	trusted, err := s.importer.ownerRun(ctx, job.CreatedBy)
	if err != nil {
		return err
	}
	result, importErr := s.importer.Import(ctx, plan, ImportOptions{
		TrustDomains:   trusted,
		ResellerID:     job.ResellerID,
		AccountID:      &tenantID,
		NodeID:         job.NodeID,
		PlanID:         job.PlanID,
		AllowedNodeIDs: allowed,
		Credentials:    credentials,
		Apply:          true,
	})
	// The result is recorded even on a partial failure: it names which
	// resources were created and which were not, which is the only account of
	// the run the operator gets.
	if result != nil {
		if err := s.recordImportResult(ctx, job, result, importErr == nil); err != nil {
			return errors.Join(importErr, err)
		}
	}
	if importErr != nil {
		return importErr
	}
	if result == nil || result.AccountID == nil {
		return errors.New("cpanel migration: the import reported no account")
	}
	if *result.AccountID != tenantID {
		// The node's staging slot is labelled with the derived id, so an
		// account created under any other id can never receive this archive.
		return fmt.Errorf("cpanel migration: the import created account %s but the archive is staged for %s",
			result.AccountID, tenantID)
	}
	return nil
}

// recordImportResult persists the outcome without duplicating the passwords
// already sealed before provisioning. Only a complete import links account_id.
func (s *MigrationService) recordImportResult(ctx context.Context, job *models.CpanelMigration, result *ImportResult, complete bool) error {
	encoded, err := encodeResultWithoutSecrets(result)
	if err != nil {
		return err
	}
	if err := s.store.AttachResult(ctx, job.ID, encoded); err != nil {
		return retryPhase(err)
	}
	job.ResultJSON = encoded

	if result.AccountID == nil || !complete {
		return nil
	}
	account, err := s.importer.accounts.FindByID(ctx, *result.AccountID)
	if err != nil {
		return retryPhase(fmt.Errorf("cpanel migration: load the imported account: %w", err))
	}
	if account == nil || account.NodeID == nil {
		return errors.New("cpanel migration: the imported account was placed on no node")
	}
	if err := s.store.AttachAccount(ctx, job.ID, account.ID, *account.NodeID); err != nil {
		return retryPhase(err)
	}
	job.AccountID = &account.ID
	job.NodeID = account.NodeID
	return nil
}

// allowedNodes resolves the operator's node allocation, so an import cannot
// place an account somewhere the same operator's account-create path refuses.
func (s *MigrationService) allowedNodes(ctx context.Context, job *models.CpanelMigration) ([]uuid.UUID, error) {
	if s.allocation == nil {
		return nil, nil
	}
	allowed, err := s.allocation(ctx, job.ResellerID)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: resolve the operator's node allocation: %w", err)
	}
	return allowed, nil
}

// phaseTransferring hands the staged archive to the node and records what it
// did with it.
func (s *MigrationService) phaseTransferring(ctx context.Context, job *models.CpanelMigration) (retErr error) {
	if job.StagingID == "" || job.AccountID == nil {
		return errors.New("cpanel migration: the transfer needs a staged archive and an imported account")
	}
	plan, err := decodeMigrationPlan(job.PlanJSON)
	if err != nil {
		return err
	}
	result, err := decodeImportResult(job.ResultJSON)
	if err != nil {
		return err
	}
	creds, err := s.revealDatabaseCredentials(ctx, job)
	if err != nil {
		return err
	}
	var secrets []string
	for _, credential := range creds {
		secrets = append(secrets, credential.Password)
	}
	defer func() { retErr = redactSourceError(retErr, secrets...) }()
	request, err := buildApplyRequest(job.StagingID, job.AccountID.String(), plan, creds)
	if err != nil {
		return err
	}

	client, closeConn, err := s.dialNode(ctx, job)
	if err != nil {
		return err
	}
	defer closeConn() //nolint:errcheck

	refused, err := leaveOutStaticSites(ctx, s.staticSites, request, plan)
	if err != nil {
		return retryPhase(err)
	}
	callCtx, cancel := context.WithTimeout(ctx, nodeWorkTimeout)
	defer cancel()
	stream, err := client.ApplyData(callCtx, request)
	if err != nil {
		return fmt.Errorf("cpanel migration: start the node-side apply: %w", nodeWorkError(ctx, callCtx, err))
	}
	outcome, streamErr := collectApplyProgress(stream)
	streamErr = nodeWorkError(ctx, callCtx, streamErr)
	outcome.prepend(refused)
	sanitizeTransferOutcome(outcome, secrets)
	if err := s.attachTransferOutcome(ctx, job, result, outcome); err != nil {
		return errors.Join(streamErr, retryPhase(err))
	}
	if streamErr != nil {
		return streamErr
	}
	if outcome.HasProblems {
		// Not a silent success: a document root that matched nothing hands the
		// account over with an empty web root, and the operator has to see it.
		return fmt.Errorf("cpanel migration: the transfer finished with %d problem(s): %v",
			len(outcome.Problems), outcome.Problems)
	}
	return nil
}

func sanitizeTransferOutcome(outcome *TransferOutcome, secrets []string) {
	clean := func(value string) string {
		for _, secret := range secrets {
			if secret != "" {
				value = strings.ReplaceAll(value, secret, "[redacted]")
			}
		}
		return value
	}
	for i := range outcome.Actions {
		action := &outcome.Actions[i]
		action.Kind = clean(action.Kind)
		action.Name = clean(action.Name)
		action.Status = clean(action.Status)
		action.Detail = clean(action.Detail)
	}
	for i := range outcome.Problems {
		outcome.Problems[i] = clean(outcome.Problems[i])
	}
}

// revealDatabaseCredentials pairs each migrated database with the login the
// importer minted for it. A job whose credentials have already been revealed
// -- or a reclaimed attempt that no longer holds them -- asks the destination
// node for the logins it actually installed rather than failing the transfer.
func (s *MigrationService) revealDatabaseCredentials(ctx context.Context, job *models.CpanelMigration) (map[string]DatabaseCredential, error) {
	creds := map[string]DatabaseCredential{}
	if len(job.CredentialsEnc) != 0 {
		stored, err := s.unsealCredentials(job.CredentialsEnc)
		if err != nil {
			return nil, err
		}
		creds = databaseCredentialsFrom(&ImportResult{Credentials: stored})
	}
	plan, err := decodeMigrationPlan(job.PlanJSON)
	if err != nil {
		return nil, err
	}
	var missing []DatabaseEntry
	for _, database := range plan.Databases {
		if credential, ok := creds[database.Name]; !ok || credential.Username == "" || credential.Password == "" {
			missing = append(missing, database)
		}
	}
	if len(missing) > 0 {
		if s.databaseCredentials == nil || job.NodeID == nil || job.AccountID == nil {
			return nil, errors.New("cpanel migration: no database credential reader is configured")
		}
		installed, err := s.databaseCredentials(ctx, *job.NodeID, *job.AccountID, missing)
		if err != nil {
			return nil, err
		}
		for name, credential := range installed {
			creds[name] = credential
		}
	}
	return creds, nil
}

// attachTransferOutcome records the node's account of the transfer alongside
// the import's, so one view of the job shows both halves.
func (s *MigrationService) attachTransferOutcome(ctx context.Context, job *models.CpanelMigration, result *ImportResult, outcome *TransferOutcome) error {
	if result == nil {
		result = &ImportResult{}
	}
	result.Actions = append(result.Actions, outcome.Actions...)
	result.Warnings = append(result.Warnings, outcome.Problems...)
	encoded, err := encodeResultWithoutSecrets(result)
	if err != nil {
		return err
	}
	if err := s.store.AttachResult(ctx, job.ID, encoded); err != nil {
		return err
	}
	job.ResultJSON = encoded
	return nil
}

// phaseCompleted releases the node's staging slot. Failing to is logged rather
// than failing the import, and the runner retries the release once the job is
// finished: turning a finished migration into a failed one over bounded disk
// would be the wrong trade.
func (s *MigrationService) phaseCompleted(ctx context.Context, job *models.CpanelMigration) error {
	s.settleStaging(ctx, job)
	return nil
}
