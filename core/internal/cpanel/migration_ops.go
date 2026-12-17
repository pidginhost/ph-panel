package cpanel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Operator-facing refusals. They are sentinels so the HTTP mounts can map a
// refusal to a status code without matching on message text.
var (
	// ErrMigrationNotAwaitingReview reports a confirm on a job that is not
	// waiting for one.
	ErrMigrationNotAwaitingReview = errors.New("cpanel migration: the job is not waiting for a review")
	// ErrMigrationFinished reports an action on a job that has already
	// stopped for good.
	ErrMigrationFinished = errors.New("cpanel migration: the job has already finished")
	// ErrMigrationRunning reports a discard of a job that is still running.
	// Deleting one would strand its staging slot and its FTP credential on
	// the source, with nothing left holding the ids needed to clean either up.
	ErrMigrationRunning = errors.New("cpanel migration: the job is still running")
)

// MigrationDirectory is the operator-facing half of the job repository. It is
// separate from MigrationStore because the phases and the HTTP mounts need
// different powers: a phase must not be able to delete a job or reveal its
// credentials, and an operator must not be able to write a phase.
type MigrationDirectory interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.CpanelMigration, error)
	ConfirmApply(ctx context.Context, id uuid.UUID) error
	MarkCanceled(ctx context.Context, id uuid.UUID, reason string) error
	Delete(ctx context.Context, id uuid.UUID) error
	RevealCredentials(ctx context.Context, id uuid.UUID) ([]byte, error)
}

// ProbeInput is a source an operator is considering, before any job exists.
// The token is never persisted by a probe: it lives for the length of the
// call and the operator supplies it again when they create the job.
type ProbeInput struct {
	Host            string
	Port            int
	Username        string
	Token           string
	InsecureSkipTLS bool
}

// ProbeReport is what the operator sees before committing to a job. Ready is
// the same verdict the validating phase would reach, so a source that probes
// ready does not fail on its first tick for a reason the operator could have
// seen here.
type ProbeReport struct {
	MainDomain     string  `json:"main_domain"`
	BackupFeature  string  `json:"backup_feature"`
	QuotaMBUsed    float64 `json:"quota_mb_used"`
	QuotaMBLimit   float64 `json:"quota_mb_limit"`
	QuotaUnlimited bool    `json:"quota_unlimited"`
	Ready          bool    `json:"ready"`
	// Reason is the code for what would stop a job, one of the SourceNotReady
	// constants. Empty when Ready.
	Reason string `json:"reason,omitempty"`
	// QuotaFreeMB and BackupNeededMB are set with SourceNotReadyQuotaTooSmall:
	// the quota the account has left and the room its backup needs.
	QuotaFreeMB    *float64 `json:"quota_free_mb,omitempty"`
	BackupNeededMB *float64 `json:"backup_needed_mb,omitempty"`
}

// Probe checks a source's credentials and reports what a job would find.
//
// A failure to reach or authenticate against the source is an error; a source
// that answers but cannot produce a backup is a report with Ready false, because
// that is an answer the operator asked for rather than a fault.
func (s *MigrationService) Probe(ctx context.Context, in ProbeInput) (*ProbeReport, error) {
	port, err := sourcePort(in.Port)
	if err != nil {
		return nil, err
	}
	// Create refuses the same name, so the operator hears it here, on the
	// step where they typed it.
	if err := service.ValidateTenantUsername(in.Username); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSourceUsernameInvalid, err)
	}
	client, err := s.clientFor(models.CpanelMigration{
		SourceKind:      models.CpanelMigrationSourceRemote,
		SourceHost:      in.Host,
		SourcePort:      port,
		SourceUsername:  in.Username,
		InsecureSkipTLS: in.InsecureSkipTLS,
	}, in.Token)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidSource, err)
	}
	probe, err := client.Probe(ctx)
	if err != nil {
		return nil, redactSourceError(err, in.Token)
	}
	report := &ProbeReport{
		MainDomain:     probe.MainDomain,
		BackupFeature:  string(probe.BackupFeature),
		QuotaMBUsed:    probe.QuotaMBUsed,
		QuotaMBLimit:   probe.QuotaMBLimit,
		QuotaUnlimited: probe.QuotaUnlimited,
	}
	reason, freeMB, neededMB := sourceShortfall(probe)
	report.Ready, report.Reason = reason == "", reason
	if reason == SourceNotReadyQuotaTooSmall {
		report.QuotaFreeMB, report.BackupNeededMB = &freeMB, &neededMB
	}
	return report, nil
}

// Probe failure reasons are all a caller learns about a source that did not
// answer as a cPanel. The raw error names the resolved address and the port's
// state, and can quote whatever the target sent back; handed to a reseller it
// turns the probe into a port scanner and a banner grabber.
const (
	ProbeSourceInvalid         = "source_invalid"
	ProbeSourcePortNotAllowed  = "source_port_not_allowed"
	ProbeSourceUsernameInvalid = "source_username_invalid"
	ProbeSourceNotPublic       = "source_not_public"
	ProbeSourceUnreachable     = "source_unreachable"
	ProbeSourceTimeout         = "source_timeout"
	ProbeSourceTLSFailed       = "source_tls_failed"
	ProbeSourceAuthFailed      = "source_auth_failed"
	ProbeSourceNotCpanel       = "source_not_cpanel"
)

// errInvalidSource marks a probe refused before any connection, on input the
// client would not build from.
var errInvalidSource = errors.New("cpanel migration: the source is not a usable host")

// ProbeFailureReason maps an error from Probe to one of the reasons above.
// Anything that reached the source and got an answer that is not a working
// UAPI reply is not_cpanel.
func ProbeFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrSourcePortNotAllowed):
		return ProbeSourcePortNotAllowed
	case errors.Is(err, ErrSourceUsernameInvalid):
		return ProbeSourceUsernameInvalid
	case errors.Is(err, errInvalidSource):
		return ProbeSourceInvalid
	case errors.Is(err, ErrTokenRejected):
		return ProbeSourceAuthFailed
	}
	switch netguard.FailureReason(err) {
	case netguard.ReasonBlocked:
		return ProbeSourceNotPublic
	case netguard.ReasonTimeout:
		return ProbeSourceTimeout
	case netguard.ReasonTLS:
		return ProbeSourceTLSFailed
	}
	// http.Client wraps every failure to get a response in *url.Error.
	var transportErr *url.Error
	if errors.As(err, &transportErr) {
		return ProbeSourceUnreachable
	}
	return ProbeSourceNotCpanel
}

// Create refusals an operator can act on. CreateFailureReason maps them to
// the codes the HTTP mounts answer with.
var (
	// ErrSourceIncomplete reports a remote source with no host, username or
	// API token.
	ErrSourceIncomplete = errors.New("cpanel migration: a remote source needs a host, a username and an API token")
	// ErrSourceUsernameInvalid reports a source account whose name the
	// imported tenant cannot take.
	ErrSourceUsernameInvalid = errors.New("cpanel migration: the source username cannot be a tenant")
	// ErrSourceKindInvalid reports a source kind the panel does not import from.
	ErrSourceKindInvalid = errors.New("cpanel migration: unsupported source")
	// ErrEncryptionNotConfigured reports a panel with nowhere safe to keep
	// the source token.
	ErrEncryptionNotConfigured = errors.New("cpanel migration: the panel has no encryption key configured, so a source token cannot be stored")
)

// CreateFailureReason maps an error from Create to the code an operator is
// shown. It is empty for a failure the operator cannot fix, which the caller
// reports as a server fault.
func CreateFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrSourceIncomplete):
		return "source_incomplete"
	case errors.Is(err, ErrSourceUsernameInvalid):
		return ProbeSourceUsernameInvalid
	case errors.Is(err, ErrSourcePortNotAllowed):
		return ProbeSourcePortNotAllowed
	case errors.Is(err, ErrSourceKindInvalid):
		return "source_kind_invalid"
	case errors.Is(err, ErrEncryptionNotConfigured):
		return "encryption_not_configured"
	}
	return ""
}

// ConfirmApply records the operator's review and lets the job carry on.
//
// It only moves the phase. The runner does the work on its next tick, because
// applying an account import inside an HTTP request would tie the operator's
// browser to a job that runs for hours.
func (s *MigrationService) ConfirmApply(ctx context.Context, job *models.CpanelMigration) error {
	if job == nil {
		return errors.New("cpanel migration: no job to confirm")
	}
	if job.IsTerminal() {
		return ErrMigrationFinished
	}
	if job.Phase != models.CpanelMigrationPhaseAwaitingReview {
		return ErrMigrationNotAwaitingReview
	}
	if s.directory == nil {
		return errors.New("cpanel migration: no job directory is configured")
	}
	err := s.directory.ConfirmApply(ctx, job.ID)
	if errors.Is(err, repo.ErrCpanelMigrationNotAwaitingReview) {
		return ErrMigrationNotAwaitingReview
	}
	return err
}

// Cancel stops a job and releases the node's staging slot.
//
// The cancel is recorded even when the slot cannot be released. A node that is
// unreachable, or too old to implement DiscardStaging, must not leave the
// operator unable to stop a job: the node sweeps its own stale slots, so the
// cost of a missed discard is bounded disk, while the cost of a refused cancel
// is a job that keeps working against a source the operator wants left alone.
func (s *MigrationService) Cancel(ctx context.Context, job *models.CpanelMigration, reason string) error {
	if job == nil {
		return errors.New("cpanel migration: no job to cancel")
	}
	if job.IsTerminal() {
		return ErrMigrationFinished
	}
	if s.directory == nil {
		return errors.New("cpanel migration: no job directory is configured")
	}
	if err := s.directory.MarkCanceled(ctx, job.ID, reason); err != nil {
		return err
	}
	// The runner revokes source logins after the current phase releases its
	// lease. Revoking here can race a fetch that is still creating the login.
	if err := s.releaseStaging(ctx, job); err != nil {
		slog.WarnContext(ctx, "cpanel migration staging slot was not released on cancel",
			"job_id", job.ID, "staging_id", job.StagingID, "error", err)
	}
	return nil
}

// Discard removes a finished job and releases whatever it still holds on the
// node. A job that is still running is refused rather than deleted: its
// staging id and its source credential live on the row, and dropping the row
// is what makes both unreachable. A failed release must retain that retry state.
func (s *MigrationService) Discard(ctx context.Context, job *models.CpanelMigration) error {
	if job == nil {
		return errors.New("cpanel migration: no job to discard")
	}
	if !job.IsTerminal() {
		return ErrMigrationRunning
	}
	if s.directory == nil {
		return errors.New("cpanel migration: no job directory is configured")
	}
	if err := s.releaseStaging(ctx, job); err != nil {
		return err
	}
	if job.StagingID != "" {
		if err := s.store.ForgetStaging(ctx, job.ID, job.StagingID); err != nil {
			return fmt.Errorf("cpanel migration: record staging release: %w", err)
		}
	}
	return s.directory.Delete(ctx, job.ID)
}

// RevealCredentials hands the generated passwords over exactly once.
//
// The repository's reveal clears the blob in the same statement that reads it,
// so a decrypt failure here loses the credentials. That is the right trade:
// the only way the decrypt fails is an encryption key that no longer opens the
// blob, and in that case there was nothing left to hand over anyway.
func (s *MigrationService) RevealCredentials(ctx context.Context, job *models.CpanelMigration) ([]Credential, error) {
	if job == nil {
		return nil, errors.New("cpanel migration: no job to reveal")
	}
	if s.directory == nil {
		return nil, errors.New("cpanel migration: no job directory is configured")
	}
	if !s.keyring.Configured() {
		return nil, errors.New("cpanel migration: the panel has no encryption key configured, so sealed credentials cannot be read")
	}
	sealed, err := s.directory.RevealCredentials(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	plain, err := s.keyring.Decrypt(sealed)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: unseal the generated credentials: %w", err)
	}
	defer clear(plain)
	return decodeCredentials(plain)
}

// sealCredentials renders the importer's generated passwords for storage.
// credentials_enc is the only place a plaintext password is kept, and it is
// cleared on the operator's one reveal.
func (s *MigrationService) sealCredentials(creds []Credential) ([]byte, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	if !s.keyring.Configured() {
		return nil, errors.New("cpanel migration: the panel has no encryption key configured, so generated credentials cannot be stored")
	}
	plain, err := json.Marshal(creds) // #nosec G117 -- encrypted immediately below; the plaintext buffer is cleared before returning
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: encode the generated credentials: %w", err)
	}
	defer clear(plain)
	sealed, err := s.keyring.Encrypt(plain)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: seal the generated credentials: %w", err)
	}
	return sealed, nil
}

// decodeCredentials reads back what sealCredentials wrote.
func decodeCredentials(plain []byte) ([]Credential, error) {
	var creds []Credential
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, fmt.Errorf("cpanel migration: decode the generated credentials: %w", err)
	}
	return creds, nil
}

// decodeMigrationPlan reads the plan a phase persisted.
func decodeMigrationPlan(raw []byte) (*MigrationPlan, error) {
	if len(raw) == 0 {
		return nil, errors.New("cpanel migration: the job has no parsed plan")
	}
	var plan MigrationPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return nil, fmt.Errorf("cpanel migration: decode the migration plan: %w", err)
	}
	return &plan, nil
}

// decodeImportResult reads the run record a phase persisted. A job that has
// not applied yet has none, which is not an error.
func decodeImportResult(raw []byte) (*ImportResult, error) {
	if len(raw) == 0 {
		return &ImportResult{}, nil
	}
	var result ImportResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("cpanel migration: decode the import result: %w", err)
	}
	return &result, nil
}

// releaseStaging tells the node it can reclaim the job's slot. A job that
// never reached a node, or whose slot the node has already swept, has nothing
// to release and is not an error.
func (s *MigrationService) releaseStaging(ctx context.Context, job *models.CpanelMigration) error {
	if job.StagingID == "" {
		return nil
	}
	if job.NodeID == nil {
		return errors.New("cpanel migration: the staging slot has no destination node")
	}
	if s.agent == nil {
		return errors.New("cpanel migration: no node dialer is configured")
	}
	// Cleanup must yield to other jobs even if the node never answers.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, closeConn, err := s.agent(ctx, *job.NodeID)
	if err != nil {
		return fmt.Errorf("cpanel migration: dial the destination node: %w", err)
	}
	defer closeConn() //nolint:errcheck
	_, err = client.DiscardStaging(ctx, &agentv1.DiscardStagingRequest{
		StagingId: job.StagingID,
		TenantId:  TenantIDForJob(job.ID).String(),
	})
	return interpretDiscardError(err)
}

// NodeMigrationDialer builds the factory every node-side migration call goes
// through. It is one function rather than one per caller so the operator
// mounts and the runner cannot end up dialling nodes differently.
func NodeMigrationDialer(pusher *service.ApplyChangePusher) AgentFactory {
	return func(ctx context.Context, nodeID uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
		if pusher == nil {
			return nil, nil, errors.New("cpanel migration: the panel has no agent dialer configured")
		}
		client, err := pusher.ProvisioningClient(ctx, nodeID)
		if err != nil {
			return nil, nil, err
		}
		return client.Migration(), client.Close, nil
	}
}

// NewMigrationServiceFromDB wires the service against a live panel database.
// The operator mounts use it as-is; the runner adds the importer the applying
// phase needs on top with NewMigrationRunnerService.
func NewMigrationServiceFromDB(db *sql.DB, keyring *crypto.Keyring, pusher *service.ApplyChangePusher) *MigrationService {
	jobs := repo.NewCpanelMigrationRepo(db)
	return NewMigrationService(MigrationDeps{
		Store:     jobs,
		Directory: jobs,
		Keyring:   keyring,
		Agent:     NodeMigrationDialer(pusher),
		Deny:      service.NewFleetAddresses(repo.NewNodeRepo(db), nil).Deny,
	})
}

// NewMigrationRunnerService wires the service the runner drives phases with.
// It adds provisioning, placement and credential recovery to the operator
// mounts' job-management service.
func NewMigrationRunnerService(
	db *sql.DB,
	keyring *crypto.Keyring,
	pusher *service.ApplyChangePusher,
	events *service.EventDispatcher,
	names *service.DomainNamePolicy,
) *MigrationService {
	jobs := repo.NewCpanelMigrationRepo(db)
	nodes := repo.NewNodeRepo(db)
	placer := service.NewPlacer(nodes, repo.NewNodeHealthRepo(db), 0)
	importer := NewImporter(db, events, names)
	importer.keyring = keyring
	return NewMigrationService(MigrationDeps{
		Store:               jobs,
		Directory:           jobs,
		Keyring:             keyring,
		Agent:               NodeMigrationDialer(pusher),
		Importer:            importer,
		Tenants:             NodeTenantProbe(pusher),
		Allocation:          OperatorNodeAllocation(repo.NewUserRepo(db)),
		DatabaseCredentials: NodeDatabaseCredentials(pusher),
		Placement: func(ctx context.Context, planID *uuid.UUID, allowed []uuid.UUID) (uuid.UUID, error) {
			node, err := placer.PickNodeAllowed(ctx, planID, allowed)
			if err != nil {
				return uuid.Nil, err
			}
			if node == nil {
				return uuid.Nil, service.ErrNoEligibleNode
			}
			return node.ID, nil
		},
		Nodes:       nodes.FindByID,
		StaticSites: AccountStaticSites(db),
		Deny:        service.NewFleetAddresses(nodes, nil).Deny,
	})
}

// NodeDatabaseCredentials reads the destination's installed login after the
// operator has consumed the job's one-shot copy.
func NodeDatabaseCredentials(pusher *service.ApplyChangePusher) DatabaseCredentialReader {
	return func(ctx context.Context, nodeID, accountID uuid.UUID, databases []DatabaseEntry) (map[string]DatabaseCredential, error) {
		client, err := pusher.ProvisioningClient(ctx, nodeID)
		if err != nil {
			return nil, err
		}
		defer client.Close() //nolint:errcheck
		credentials, err := LoadDatabaseCredentials(ctx, client.Databases(), accountID.String(), databases)
		if status.Code(err) == codes.NotFound {
			return nil, fmt.Errorf("%w for database provisioning", ErrPhaseNotReady)
		}
		return credentials, err
	}
}

// NodeTenantProbe checks that the node still holds the imported tenant after
// provisioning. Missing state is retryable while the node reconciles it.
func NodeTenantProbe(pusher *service.ApplyChangePusher) TenantProbe {
	return func(ctx context.Context, nodeID, accountID uuid.UUID) (bool, error) {
		if pusher == nil {
			return false, errors.New("cpanel migration: the panel has no agent dialer configured")
		}
		client, err := pusher.ProvisioningClient(ctx, nodeID)
		if err != nil {
			return false, err
		}
		defer client.Close() //nolint:errcheck

		resp, err := client.GetResource(ctx, accountID.String(), "tenant", accountID.String())
		if err != nil {
			// The node not knowing the tenant is exactly what this waits out.
			// A dial that failed is reported through the phase's own retry
			// classification instead, which is why only the RPC is soft here.
			if status.Code(err) == codes.NotFound || status.Code(err) == codes.FailedPrecondition {
				return false, nil
			}
			return false, err
		}
		tenant := resp.GetTenant()
		return tenant != nil && tenant.GetStatus() != "", nil
	}
}

// OperatorNodeAllocation resolves the nodes an operator may place on. It fails
// closed on an allocation that parses to no usable node: an empty set means
// "unrestricted" to the placer, so degrading to it would let an import put an
// account anywhere in the fleet.
func OperatorNodeAllocation(users *repo.UserRepo) NodeAllocator {
	return func(ctx context.Context, resellerID uuid.UUID) ([]uuid.UUID, error) {
		operator, err := users.FindByID(ctx, resellerID)
		if err != nil {
			return nil, fmt.Errorf("look up operator %s: %w", resellerID, err)
		}
		if operator == nil {
			return nil, fmt.Errorf("operator %s no longer exists", resellerID)
		}
		if operator.Role == models.RoleOwner {
			return nil, nil
		}
		allowed, usable := operator.NodeAllocation()
		if !usable {
			return nil, fmt.Errorf("operator %s has a node allocation with no usable node", resellerID)
		}
		return allowed, nil
	}
}
