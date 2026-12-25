package cpanel

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pidginhost/ph-panel/core/internal/crypto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// MigrationStore is the slice of the job repository the service writes
// through. Narrow on purpose: Create must be provably unable to reach past
// persistence into the source or a node.
type MigrationStore interface {
	Insert(ctx context.Context, m *models.CpanelMigration) error
	UpdatePhase(ctx context.Context, id uuid.UUID, phase string) error
	MarkFailed(ctx context.Context, id uuid.UUID, reason string) error
	MarkSucceeded(ctx context.Context, id uuid.UUID) error
	AttachPlan(ctx context.Context, id uuid.UUID, planJSON json.RawMessage) error
	AttachResult(ctx context.Context, id uuid.UUID, resultJSON json.RawMessage) error
	AttachSourceState(ctx context.Context, id uuid.UUID, state models.CpanelSourceState) error
	ClearSourceCredentials(ctx context.Context, id uuid.UUID) error
	AttachArchiveName(ctx context.Context, id uuid.UUID, name string) error
	AttachStaging(ctx context.Context, id uuid.UUID, stagingID string, archiveBytes int64) error
	RewindStaging(ctx context.Context, id uuid.UUID) error
	ForgetStaging(ctx context.Context, id uuid.UUID, stagingID string) error
	AttachAccount(ctx context.Context, id, accountID, nodeID uuid.UUID) error
	AttachNode(ctx context.Context, id, nodeID uuid.UUID) error
	StoreCredentials(ctx context.Context, id uuid.UUID, blob []byte) error
	PrepareCredentials(ctx context.Context, id uuid.UUID, blob []byte) ([]byte, error)
}

// SourceFactory builds a client for one job's source. It takes the decrypted
// token as a separate argument so the token never has to live on the job
// struct the rest of the service passes around.
type SourceFactory func(job models.CpanelMigration, token string) (SourceClient, error)

// AgentFactory dials the destination node's MigrationService.
type AgentFactory func(ctx context.Context, nodeID uuid.UUID) (agentv1.MigrationServiceClient, func() error, error)

// TenantProbe reports whether a node has finished provisioning a tenant.
//
// The applying phase waits on it. Creating the account emits a push the agent
// acts on asynchronously, and ApplyData against a tenant the node does not yet
// hold is refused with FailedPrecondition -- which is not recoverable by
// re-fetching the archive, and by then the source credential is revoked.
type TenantProbe func(ctx context.Context, nodeID, accountID uuid.UUID) (bool, error)

// NodeAllocator reports the nodes an operator may place on. Empty means
// unrestricted. It is resolved at apply time rather than stored on the job so
// an allocation the operator changed mid-import is honoured as it stands.
type NodeAllocator func(ctx context.Context, resellerID uuid.UUID) ([]uuid.UUID, error)
type NodePlacement func(ctx context.Context, planID *uuid.UUID, allowed []uuid.UUID) (uuid.UUID, error)

// NodeFinder loads a node, or returns nil when it does not exist.
type NodeFinder func(ctx context.Context, id uuid.UUID) (*models.Node, error)

type DatabaseCredentialReader func(ctx context.Context, nodeID, accountID uuid.UUID, databases []DatabaseEntry) (map[string]DatabaseCredential, error)

type MigrationDeps struct {
	Store MigrationStore
	// Directory is the operator-facing half of the repository. The phases
	// never delete a job or reveal its credentials.
	Directory MigrationDirectory
	Keyring   *crypto.Keyring
	Source    SourceFactory
	Agent     AgentFactory
	// Importer creates the panel rows the applying phase provisions. Only the
	// runner supplies it; the operator mounts never run a phase.
	Importer *Importer
	// Tenants and Allocation are likewise runner-only.
	Tenants             TenantProbe
	Allocation          NodeAllocator
	DatabaseCredentials DatabaseCredentialReader
	Placement           NodePlacement
	Nodes               NodeFinder
	// StaticSites is runner-only too: the domains whose files a transfer
	// leaves alone.
	StaticSites StaticSiteReader
	// Deny is the fleet address list every source client refuses.
	Deny netguard.DenyFunc
}

// MigrationService owns one cPanel account import from creation through its
// phases. It lives in this package rather than internal/service because it
// drives this package's parser, importer and UAPI client, and internal/cpanel
// already depends on internal/service for account creation.
type MigrationService struct {
	store               MigrationStore
	directory           MigrationDirectory
	keyring             *crypto.Keyring
	source              SourceFactory
	agent               AgentFactory
	importer            *Importer
	tenants             TenantProbe
	allocation          NodeAllocator
	databaseCredentials DatabaseCredentialReader
	placement           NodePlacement
	nodes               NodeFinder
	staticSites         StaticSiteReader
	deny                netguard.DenyFunc
}

// Limits for calls to a node. One runner works through every job, so a node
// that never answers would stop them all. Tests shorten both.
var (
	// nodeCallTimeout is for questions a node answers at once.
	nodeCallTimeout = 30 * time.Second
	// nodeWorkTimeout is for fetching, reading and applying a whole archive.
	// It ends well before the staging slot expires after 48 hours.
	nodeWorkTimeout = 24 * time.Hour
)

// nodeWorkError names the limit once node work has used all of it. The raw
// deadline error means "try again", and another try would hold the runner for
// just as long, so the job fails and the operator decides.
func nodeWorkError(ctx, callCtx context.Context, err error) error {
	// gRPC can report expiry before the context timer runs. An earlier
	// deadline from the caller still belongs to the caller.
	deadline, limited := callCtx.Deadline()
	parentDeadline, parentLimited := ctx.Deadline()
	if err != nil && ctx.Err() == nil && limited && (!parentLimited || deadline.Before(parentDeadline)) && !time.Now().Before(deadline) {
		return fmt.Errorf("cpanel migration: the node did not finish within %s", nodeWorkTimeout)
	}
	return err
}

func NewMigrationService(deps MigrationDeps) *MigrationService {
	return &MigrationService{
		store:               deps.Store,
		directory:           deps.Directory,
		keyring:             deps.Keyring,
		source:              deps.Source,
		agent:               deps.Agent,
		importer:            deps.Importer,
		tenants:             deps.Tenants,
		allocation:          deps.Allocation,
		databaseCredentials: deps.DatabaseCredentials,
		placement:           deps.Placement,
		nodes:               deps.Nodes,
		staticSites:         deps.StaticSites,
		deny:                deps.Deny,
	}
}

// CreateMigrationInput is what an operator supplies to start an import.
type CreateMigrationInput struct {
	CreatedBy       uuid.UUID
	ResellerID      uuid.UUID
	SourceKind      string
	SourceHost      string
	SourcePort      int
	SourceUsername  string
	SourceToken     string
	InsecureSkipTLS bool
	NodeID          *uuid.UUID
	PlanID          *uuid.UUID
	AutoApply       bool
}

// Create validates the request, seals the source token and persists the job as
// pending. It deliberately performs no work: a cPanel import runs for hours,
// so the HTTP request that starts one returns as soon as the row exists and
// the runner picks it up from there.
func (s *MigrationService) Create(ctx context.Context, in CreateMigrationInput) (*models.CpanelMigration, error) {
	if in.CreatedBy == uuid.Nil {
		return nil, errors.New("cpanel migration: the creating operator is required")
	}
	resellerID := in.ResellerID
	if resellerID == uuid.Nil {
		resellerID = in.CreatedBy
	}

	job := &models.CpanelMigration{
		CreatedBy:       in.CreatedBy,
		ResellerID:      resellerID,
		SourceKind:      in.SourceKind,
		InsecureSkipTLS: in.InsecureSkipTLS,
		NodeID:          in.NodeID,
		PlanID:          in.PlanID,
		AutoApply:       in.AutoApply,
		Status:          models.CpanelMigrationStatusPending,
		Phase:           models.CpanelMigrationPhaseValidating,
	}

	switch in.SourceKind {
	case models.CpanelMigrationSourceUpload:
		// The operator supplies the archive, so there is no host to name and
		// no token to seal.
	case models.CpanelMigrationSourceRemote:
		if in.SourceHost == "" || in.SourceUsername == "" || in.SourceToken == "" {
			return nil, ErrSourceIncomplete
		}
		// The imported tenant takes the source account's name.
		if err := service.ValidateTenantUsername(in.SourceUsername); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSourceUsernameInvalid, err)
		}
		port, err := sourcePort(in.SourcePort)
		if err != nil {
			return nil, err
		}
		// Refused rather than stored in clear: the token is the source
		// account's password in effect, and a panel with no configured
		// encryption key has nowhere safe to put it.
		if !s.keyring.Configured() {
			return nil, ErrEncryptionNotConfigured
		}
		sealed, err := s.keyring.Encrypt([]byte(in.SourceToken))
		if err != nil {
			return nil, fmt.Errorf("cpanel migration: seal the source token: %w", err)
		}
		job.SourceHost = in.SourceHost
		job.SourcePort = port
		job.SourceUsername = in.SourceUsername
		job.SourceTokenEnc = sealed
	default:
		return nil, fmt.Errorf("%w %q", ErrSourceKindInvalid, in.SourceKind)
	}

	if s.store == nil {
		return nil, errors.New("cpanel migration: no job store is configured")
	}
	if err := s.store.Insert(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// SourceFor builds the source client for a job, decrypting its token. Callers
// must not hold the returned client past the phase that needs it.
func (s *MigrationService) SourceFor(job *models.CpanelMigration) (SourceClient, error) {
	if job.SourceKind != models.CpanelMigrationSourceRemote {
		return nil, errors.New("cpanel migration: an upload job has no source to call")
	}
	if len(job.SourceTokenEnc) == 0 {
		return nil, errors.New("cpanel migration: the job has no source token; it may already have finished")
	}
	if !s.keyring.Configured() {
		return nil, errors.New("cpanel migration: the panel has no encryption key configured")
	}
	token, err := s.keyring.Decrypt(job.SourceTokenEnc)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: unseal the source token: %w", err)
	}
	defer clear(token)
	return s.clientFor(*job, string(token))
}

// ErrSourcePortNotAllowed refuses a source port cPanel does not serve its API
// on. The port is the caller's to choose, and any port would let a reseller
// aim the panel at an arbitrary service.
var ErrSourcePortNotAllowed = errors.New("cpanel migration: the source port must be 443, 2083 or 2087")

// sourcePorts are cPanel's HTTPS API port, WHM's, and 443 for a source
// reached through cPanel's proxy subdomains.
var sourcePorts = []int{443, 2083, 2087}

// sourcePort resolves the default and refuses any other port.
func sourcePort(port int) (int, error) {
	if port == 0 {
		return 2083, nil
	}
	if !slices.Contains(sourcePorts, port) {
		return 0, ErrSourcePortNotAllowed
	}
	return port, nil
}

// clientFor builds a source client from an unsealed token. It is shared by
// SourceFor and by Probe, which has a token but no job row yet. It checks the
// port again so a job saved before the port rule cannot reach another one.
func (s *MigrationService) clientFor(job models.CpanelMigration, token string) (SourceClient, error) {
	if _, err := sourcePort(job.SourcePort); err != nil {
		return nil, err
	}
	if s.source != nil {
		client, err := s.source(job, token)
		return client, redactSourceError(err, token)
	}
	client, err := NewUAPIClient(UAPIConfig{
		Host:                  job.SourceHost,
		Port:                  job.SourcePort,
		Username:              job.SourceUsername,
		Token:                 token,
		InsecureSkipTLSVerify: job.InsecureSkipTLS,
		Deny:                  s.deny,
	})
	if err != nil {
		// A typed nil behind the interface would defeat every nil check the
		// callers make, so the error path returns a genuinely nil client.
		return nil, redactSourceError(err, token)
	}
	return client, nil
}

// SourceClient is the slice of a cPanel account the migration phases drive.
// It is an interface so the phases are testable without a live source, and so
// the panel never accidentally reaches past the calls a per-account API token
// can actually make.
type SourceClient interface {
	Probe(ctx context.Context) (*SourceProbe, error)
	AddFTP(ctx context.Context, user, password string) error
	DeleteFTP(ctx context.Context, user string) error
	StartFullBackupToHomedir(ctx context.Context) (*BackupRequest, error)
	FindBackupArchive(ctx context.Context, request *BackupRequest) (BackupArchive, error)
}

// checkSourceReadiness decides whether a probed source can produce a backup at
// all, before the job commits to anything.
//
// Source-side free space cannot be proven and is not treated as if it can.
// Quota::get_quota_info reports the account's quota, not filesystem free
// space, so the only sound refusal is a finite quota with less headroom than
// the account already uses: cPanel builds the tarball inside the home
// directory before any transport runs, so such an account cannot hold its own
// backup. Everything else is left to cPanel's own error.
func checkSourceReadiness(probe *SourceProbe) error {
	if probe == nil {
		return errors.New("cpanel migration: the source was not probed")
	}
	switch reason, freeMB, neededMB := sourceShortfall(probe); reason {
	case SourceNotReadyBackupFeatureOff:
		return errors.New("cpanel migration: the source account does not have the Backup feature enabled")
	case SourceNotReadyQuotaTooSmall:
		return fmt.Errorf("cpanel migration: the source account's quota leaves %.0f MB free but its backup needs about %.0f MB; cPanel builds the archive inside the account's own home directory",
			freeMB, neededMB)
	}
	return nil
}

// Reasons a probed source cannot produce a backup. The probe report carries
// them as codes; the validating phase turns the same verdict into a sentence
// for the job's error.
const (
	SourceNotReadyBackupFeatureOff = "backup_feature_off"
	SourceNotReadyQuotaTooSmall    = "source_quota_too_small"
)

// sourceShortfall names what stops a probed source, or "" when nothing does.
// For a quota that is too small it also returns the quota left and the room
// the backup needs, in MB.
func sourceShortfall(probe *SourceProbe) (reason string, freeMB, neededMB float64) {
	if probe.BackupFeature == FeatureOff {
		return SourceNotReadyBackupFeatureOff, 0, 0
	}
	// FeatureUnknown is deliberately not a refusal: an older cPanel cannot
	// answer has_feature, and failing here would block a migration that would
	// otherwise work.

	if probe.QuotaUnlimited || probe.QuotaMBLimit == 0 {
		return "", 0, 0
	}
	// An account over its quota has no room left, not a negative amount.
	headroom := max(probe.QuotaMBLimit-probe.QuotaMBUsed, 0)
	if headroom < probe.QuotaMBUsed {
		return SourceNotReadyQuotaTooSmall, headroom, probe.QuotaMBUsed
	}
	return "", 0, 0
}

// checkDestinationRoom refuses a placement that cannot hold the archive.
//
// grantableBytes comes from GetStagingStatus and is already net of the node's
// reserve, so it is the space a transfer will actually be granted. Subtracting
// a reserve again here would refuse jobs that fit.
func checkDestinationRoom(grantableBytes, archiveBytes uint64) error {
	if archiveBytes == 0 {
		// The source has not reported a size yet; the node enforces its own
		// ceiling at StageArchive either way.
		return nil
	}
	if grantableBytes < archiveBytes {
		return fmt.Errorf("cpanel migration: the destination node has %d bytes of staging space and the archive needs %d", grantableBytes, archiveBytes)
	}
	return nil
}

// ftpUserForJob derives the credential's name from the job id.
//
// Stable, because a job reclaimed after a panel restart re-runs staging and
// has to revoke the credential the previous attempt minted before cPanel will
// accept a new one under the same name. Short, because cPanel builds a
// <user>@<domain> login from it and rejects an over-long one.
func ftpUserForJob(id uuid.UUID) string {
	return "phmig" + id.String()[:8]
}

// generateFTPPassword mints the one-fetch credential's password. It is used
// once, travels to the node over mTLS, is never written to disk on either
// side, and is revoked as soon as the fetch returns.
func generateFTPPassword() (string, error) {
	// rand.Text returns 26 crypto/rand base32 characters, which is comfortably
	// past guessing and safe in a URL and a shell argument alike.
	password := rand.Text()
	if len(password) < 24 {
		return "", errors.New("cpanel migration: generated password is too short")
	}
	return password, nil
}

// runStaging has the destination node pull the source archive.
//
// The credential is minted here rather than in preparing_source so it never
// has to be persisted: it exists only for the length of this call. That is a
// deliberate narrowing of the design's phase table, which had the mint happen
// a phase earlier and so implied storing an FTP password on the job row.
//
// Revocation runs on every path. The credential is rooted at the source
// account's own home by homedir=/, so a job that ends without revoking leaves
// a live FTP login on a stranger's account -- worse than a failed migration.
func runStaging(
	ctx context.Context,
	job *models.CpanelMigration,
	source SourceClient,
	agent agentv1.MigrationServiceClient,
	password string,
) (resp *agentv1.StageArchiveResponse, retErr error) {
	if job.SourceState.ArchiveName == "" {
		return nil, errors.New("cpanel migration: staging needs the archive name the source reported")
	}

	probe, err := source.Probe(ctx)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: probe the FTP login domain: %w", err)
	}
	if probe == nil || strings.TrimSpace(probe.MainDomain) == "" {
		return nil, errors.New("cpanel migration: staging needs the source account's main domain")
	}
	user := ftpUserForJob(job.ID)

	// A reclaimed job may find its own credential still on the source from the
	// attempt that was interrupted; cPanel refuses a second add_ftp under the
	// same name. Revoking first makes the phase re-entrant. destroy=0, like
	// every revoke: the credential is rooted at the account's real home.
	if job.SourceState.FTPUser != "" {
		if err := source.DeleteFTP(ctx, job.SourceState.FTPUser); err != nil {
			return nil, retryPhase(fmt.Errorf("cpanel migration: revoke the previous attempt's credential: %w", err))
		}
	}

	// Install cleanup before the mint: cPanel may create the account even if
	// its response is lost, or the call panics after performing the request.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uapiTimeout)
		defer cancel()
		if err := source.DeleteFTP(cleanupCtx, user); err != nil {
			cleanupErr := redactSourceError(fmt.Errorf("cpanel migration: revoke the fetch credential: %w", err), password)
			retErr = errors.Join(retErr, retryPhase(cleanupErr))
			// A panic still unwinds through this defer, but has no returned error.
			slog.ErrorContext(cleanupCtx, "cpanel migration credential revocation failed", "job_id", job.ID, "error", cleanupErr)
		}
		retErr = redactSourceError(retErr, password)
	}()
	if err := source.AddFTP(ctx, user, password); err != nil {
		return nil, fmt.Errorf("cpanel migration: mint the fetch credential: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, nodeWorkTimeout)
	defer cancel()
	resp, err = agent.StageArchive(callCtx, &agentv1.StageArchiveRequest{
		TenantId:           TenantIDForJob(job.ID).String(),
		SourceHost:         job.SourceHost,
		SourcePort:         21, // The stored source port addresses UAPI, not FTP.
		FtpUsername:        user + "@" + probe.MainDomain,
		FtpPassword:        password,
		RemoteName:         job.SourceState.ArchiveName,
		InsecureSkipVerify: job.InsecureSkipTLS,
	})
	if err != nil {
		// Explained rather than relayed: a refused passive data connection is
		// the node's own egress policy, not the source being down, and the
		// raw dial error sends an operator looking in the wrong place.
		return nil, fmt.Errorf("cpanel migration: the node could not fetch the archive: %w",
			nodeWorkError(ctx, callCtx, explainStagingFetch(err)))
	}
	return resp, nil
}

// runPreparingSource asks the source to build its backup and records what the
// later poll needs to recognise this attempt's archive.
//
// The baseline snapshot is taken before the backup is triggered, not after: a
// source that has been migrated before still holds earlier archives, and
// without knowing which were already there, polling would return one of them
// the moment it looked. That is data loss wearing the shape of success.
func runPreparingSource(ctx context.Context, source SourceClient) (models.CpanelSourceState, error) {
	request, err := source.StartFullBackupToHomedir(ctx)
	if err != nil {
		return models.CpanelSourceState{}, fmt.Errorf("cpanel migration: trigger the source backup: %w", err)
	}
	return models.CpanelSourceState{
		BackupPID:      request.PID,
		BackupBaseline: request.ExistingArchives,
	}, nil
}

// pollBackupArchive looks for this attempt's finished archive. It returns
// ErrBackupArchiveNotReady unchanged while cPanel is still writing, because
// the Backup module exposes no job-status call and "not there yet" is the
// ordinary answer rather than a failure the job should stop on.
func pollBackupArchive(ctx context.Context, source SourceClient, request *BackupRequest) (BackupArchive, error) {
	archive, err := source.FindBackupArchive(ctx, request)
	if err != nil {
		return BackupArchive{}, err
	}
	return archive, nil
}

// nextPhase reports the phase that follows current for this job.
//
// An upload job has no source to prepare, so it goes straight to staging,
// where it waits for the operator's upload instead of a node-driven fetch.
// auto_apply skips the operator's review of the parsed plan.
func nextPhase(job *models.CpanelMigration, current string) string {
	switch current {
	case models.CpanelMigrationPhaseValidating:
		if job.SourceKind == models.CpanelMigrationSourceUpload {
			return models.CpanelMigrationPhaseStaging
		}
		return models.CpanelMigrationPhasePreparingSource
	case models.CpanelMigrationPhasePreparingSource:
		return models.CpanelMigrationPhaseStaging
	case models.CpanelMigrationPhaseStaging:
		if job.AccountID != nil {
			// A restage after import must keep the approved plan. Reparsing
			// could transfer resources that were never provisioned or reviewed.
			return models.CpanelMigrationPhaseApplying
		}
		return models.CpanelMigrationPhaseParsing
	case models.CpanelMigrationPhaseParsing:
		if job.AutoApply {
			return models.CpanelMigrationPhaseApplying
		}
		return models.CpanelMigrationPhaseAwaitingReview
	case models.CpanelMigrationPhaseAwaitingReview:
		return models.CpanelMigrationPhaseApplying
	case models.CpanelMigrationPhaseApplying:
		return models.CpanelMigrationPhaseTransferring
	case models.CpanelMigrationPhaseTransferring:
		return models.CpanelMigrationPhaseCompleted
	default:
		return models.CpanelMigrationPhaseCompleted
	}
}

// DatabaseCredential is what the importer minted for one migrated database.
// The node imports the dump under these, not under the source's credentials,
// which do not exist on this fleet.
type DatabaseCredential struct {
	Username string
	Password string
}

// buildApplyRequest turns a parsed plan into the node-side work order.
//
// Every archive prefix here is relative to the account root, which is how the
// agent's matcher expresses them, and the destination paths are relative to
// the tenant home.
func buildApplyRequest(stagingID, tenantID string, plan *MigrationPlan, creds map[string]DatabaseCredential) (*agentv1.ApplyDataRequest, error) {
	if stagingID == "" {
		return nil, errors.New("cpanel migration: apply needs staging, a destination tenant and a plan")
	}
	req, err := buildApplyWork(tenantID, plan, creds)
	if err != nil {
		return nil, err
	}
	req.StagingId = stagingID
	return req, nil
}

func buildApplyWork(tenantID string, plan *MigrationPlan, creds map[string]DatabaseCredential) (*agentv1.ApplyDataRequest, error) {
	if tenantID == "" || plan == nil {
		return nil, errors.New("cpanel migration: apply needs a destination tenant and a plan")
	}
	req := &agentv1.ApplyDataRequest{TenantId: tenantID}

	// cPanel points parked domains, and often addon domains, at a document
	// root another domain already uses. Extracting the same tree twice is
	// hours of wasted work on a large account.
	seen := make(map[string]struct{}, len(plan.Domains))
	for _, domain := range plan.Domains {
		root := planRoot(domain)
		if root == "" {
			return nil, fmt.Errorf("cpanel migration: document root for %q is not a safe tenant-relative path", domain.Name)
		}
		if _, dup := seen[root]; dup {
			continue
		}
		seen[root] = struct{}{}
		req.Docroots = append(req.Docroots, &agentv1.Docroot{
			ArchivePrefix: "homedir/" + root,
			DestRel:       root,
		})
	}

	databaseEngines := make(map[string]string, len(plan.Databases))
	for _, db := range plan.Databases {
		if engine, exists := databaseEngines[db.Name]; exists && engine != db.Engine {
			return nil, fmt.Errorf("cpanel migration: database %q occurs on more than one engine", db.Name)
		}
		databaseEngines[db.Name] = db.Engine
		cred, ok := creds[db.Name]
		if !ok || cred.Username == "" || cred.Password == "" {
			// Omitted resources cannot appear in the node's progress stream.
			return nil, fmt.Errorf("cpanel migration: database %q has no complete import credential", db.Name)
		}
		if !validSQLIdentifier(db.Engine, db.Name) {
			return nil, errors.New("cpanel migration: database has an invalid name")
		}
		if db.Engine != "mysql" && db.Engine != "postgresql" {
			return nil, fmt.Errorf("cpanel migration: database %q has an unsupported engine", db.Name)
		}
		req.Databases = append(req.Databases, &agentv1.DatabaseImport{
			ArchivePath: dumpEntryName(db),
			Engine:      db.Engine,
			Database:    db.Name,
			Username:    cred.Username,
			Password:    cred.Password,
		})
	}

	for _, mailbox := range plan.EmailAccounts {
		local, domain, ok := strings.Cut(mailbox.Address, "@")
		if !ok || local == "" || domain == "" || strings.ContainsAny(local+domain, "/\\@\r\n") || local == "." || local == ".." || domain == "." || domain == ".." {
			return nil, errors.New("cpanel migration: mailbox has an invalid address")
		}
		local, domain, ok = importMailboxAddress(mailbox.Address)
		if !ok {
			return nil, errors.New("cpanel migration: mailbox has an invalid address")
		}
		req.Mailboxes = append(req.Mailboxes, &agentv1.MailboxImport{
			ArchivePrefix: maildirPrefix(plan, mailbox.Address),
			Address:       local + "@" + domain,
		})
	}

	return req, nil
}

// dumpEntryName is where the archive keeps a database's dump. cPanel writes
// MySQL dumps under mysql/ and PostgreSQL dumps under psql/.
func dumpEntryName(db DatabaseEntry) string {
	if strings.EqualFold(db.Engine, "postgresql") {
		return "psql/" + db.Name + ".sql"
	}
	return "mysql/" + db.Name + ".sql"
}

// maildirPrefix locates one mailbox's Maildir inside the archive.
//
// The main account is the exception, and it is the one that matters: verified
// against a real cPanel backup, the primary account's mail sits at
// homedir/mail/ directly -- cur/, new/ and tmp/ as immediate children -- while
// every additional mailbox sits at homedir/mail/<domain>/<local>/.
//
// Emitting the per-domain path for the primary mailbox is not a loud failure.
// The agent reports "skip" for a prefix the archive does not hold, and skip is
// correct behaviour rather than an error, so the account migrates with its
// main mailbox silently empty and the run reports success. That is why this
// special case exists and why it is covered by a test.
func maildirPrefix(plan *MigrationPlan, address string) string {
	local, domain, ok := strings.Cut(address, "@")
	if !ok {
		return "homedir/mail"
	}
	if strings.EqualFold(local, plan.Username) && domainKey(domain) == domainKey(plan.MainDomain) {
		return "homedir/mail"
	}
	return "homedir/mail/" + domain + "/" + local
}

// metadataReceiver is the receiving half of the agent's ExtractMetadata
// stream, narrowed so the reader is testable without a gRPC connection.
type metadataReceiver interface {
	Recv() (*agentv1.MetadataChunk, error)
}

// MetadataSizeLimit bounds the filtered configuration tar the panel buffers.
//
// The panel caps both compressed wire bytes and the expanded tar, because a
// small compressed stream can still exhaust memory or CPU while parsing.
const MetadataSizeLimit = 64 << 20

// readMetadata reassembles the metadata tar from the agent's stream.
func readMetadata(stream metadataReceiver, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = MetadataSizeLimit
	}
	var buf bytes.Buffer
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("cpanel migration: read the metadata stream: %w", err)
		}
		if int64(buf.Len()+len(chunk.GetData())) > limit {
			return nil, fmt.Errorf("cpanel migration: the metadata stream exceeds its %d byte size limit", limit)
		}
		buf.Write(chunk.GetData())
	}
	return buf.Bytes(), nil
}

// runParsing turns the node's metadata tar into the plan an operator reviews.
// It shares Parse's collector, reading only configuration and dump names,
// with a separate decompression budget for the node's filtered stream.
func runParsing(stream metadataReceiver) (*MigrationPlan, []byte, error) {
	body, err := readMetadata(stream, MetadataSizeLimit)
	if err != nil {
		return nil, nil, err
	}
	plan, err := parseMetadata(body)
	if err != nil {
		return nil, nil, fmt.Errorf("cpanel migration: parse the source metadata: %w", err)
	}
	// cPanel's domain passwd files list additional mailboxes only. The
	// system account's Maildir still needs a provisioned destination mailbox.
	if plan.Username != "" && plan.MainDomain != "" {
		primary := plan.Username + "@" + plan.MainDomain
		found := false
		for _, mailbox := range plan.EmailAccounts {
			if strings.EqualFold(mailbox.Address, primary) {
				found = true
				break
			}
		}
		if !found {
			plan.EmailAccounts = append(plan.EmailAccounts, EmailEntry{Address: primary})
		}
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return nil, nil, fmt.Errorf("cpanel migration: encode the migration plan: %w", err)
	}
	return plan, encoded, nil
}

// parseMetadata bounds decompression as well as the wire bytes. The tar
// reader stops before the gzip trailer, so drain the bounded reader to check
// the checksum and reject a truncated stream even after a complete tar.
func parseMetadata(body []byte) (*MigrationPlan, error) {
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("open metadata gzip: %w", err)
	}
	defer gz.Close() //nolint:errcheck
	bounded := &io.LimitedReader{R: gz, N: MetadataSizeLimit + 1}
	plan, parseErr := parseTar(bounded)
	_, readErr := io.Copy(io.Discard, bounded)
	if bounded.N == 0 {
		return nil, errors.New("expanded metadata exceeds its size limit")
	}
	if parseErr != nil {
		return nil, parseErr
	}
	if readErr != nil {
		return nil, fmt.Errorf("read metadata gzip: %w", readErr)
	}
	return plan, nil
}

// encodeResultWithoutSecrets renders an import run for result_json.
//
// The generated passwords are stripped. They live in credentials_enc, sealed
// with the panel keyring and revealed exactly once; a plaintext copy sitting
// in result_json would outlive that reveal and make it meaningless, because
// result_json is read back on every view of the job.
func encodeResultWithoutSecrets(res *ImportResult) ([]byte, error) {
	if res == nil {
		return nil, errors.New("cpanel migration: no import result to record")
	}
	redacted := *res
	redacted.Credentials = nil
	encoded, err := json.Marshal(&redacted)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: encode the import result: %w", err)
	}
	return encoded, nil
}

// databaseCredentialsFrom pairs each migrated database with what the importer
// minted for it. cPanel password hashes are not portable, so every database
// gets a new password on apply and the node imports the dump under that rather
// than under credentials that do not exist on this fleet.
func databaseCredentialsFrom(res *ImportResult) map[string]DatabaseCredential {
	creds := map[string]DatabaseCredential{}
	if res == nil {
		return creds
	}
	for _, c := range res.Credentials {
		if c.Kind != "database" {
			continue
		}
		// The importer names a migrated database's user after the database,
		// which is also what buildApplyRequest hands the node.
		creds[c.Identity] = DatabaseCredential{Username: c.Identity, Password: c.Password}
	}
	return creds
}

// applyProgressReceiver is the receiving half of the agent's ApplyData stream.
type applyProgressReceiver interface {
	Recv() (*agentv1.ApplyProgress, error)
}

// TransferOutcome is what the node did with the staged archive.
type TransferOutcome struct {
	Actions []Action `json:"actions"`
	// Problems names the resources an operator has to look at. It is separate
	// from Actions because the run does not stop on a bad resource: one failed
	// dump must not strand an otherwise migrated account.
	Problems    []string `json:"problems,omitempty"`
	HasProblems bool     `json:"has_problems"`
}

// collectApplyProgress drains the node's progress stream into the job's record.
//
// A skipped document root is escalated, a skipped mailbox is not. The
// difference matters: the agent reports "skip" for a prefix the archive does
// not hold, and for a document root that means the plan and the archive
// disagree about where the account's files live -- the account would be handed
// over with an empty web root while the run reported success. An account whose
// mail was never used simply has no Maildir.
func collectApplyProgress(stream applyProgressReceiver) (*TransferOutcome, error) {
	outcome := &TransferOutcome{}
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return outcome, fmt.Errorf("cpanel migration: read the apply progress stream: %w", err)
		}
		outcome.Actions = append(outcome.Actions, Action{
			Kind:   msg.GetKind(),
			Name:   msg.GetName(),
			Status: msg.GetStatus(),
			Detail: msg.GetDetail(),
		})
		if problem := describeApplyProblem(msg); problem != "" {
			outcome.Problems = append(outcome.Problems, problem)
			outcome.HasProblems = true
		}
	}
	return outcome, nil
}

func describeApplyProblem(msg *agentv1.ApplyProgress) string {
	switch msg.GetStatus() {
	case "error":
		return fmt.Sprintf("%s %s failed: %s", msg.GetKind(), msg.GetName(), msg.GetDetail())
	case "skip":
		if msg.GetKind() == "docroot" {
			return fmt.Sprintf("document root %s matched nothing in the archive, so it would be delivered empty", msg.GetName())
		}
		return ""
	default:
		return ""
	}
}

// settleStaging retains the slot until the node confirms its release. Even
// an old agent or a tenant mismatch can be corrected before the next retry.
func (s *MigrationService) settleStaging(ctx context.Context, job *models.CpanelMigration) {
	if job.StagingID == "" {
		return
	}
	if err := s.releaseStaging(ctx, job); err != nil {
		slog.WarnContext(ctx, "cpanel migration staging slot was not released",
			"job_id", job.ID, "staging_id", job.StagingID, "error", err)
		return
	}
	if err := s.store.ForgetStaging(ctx, job.ID, job.StagingID); err != nil {
		slog.WarnContext(ctx, "cpanel migration could not forget a released staging slot",
			"job_id", job.ID, "staging_id", job.StagingID, "error", err)
	}
}

// interpretDiscardError reports whether a staging slot is gone. NotFound is:
// the node's hourly sweep, or an agent restart, already reclaimed it.
// Unimplemented is not: a node too old to discard keeps the archive until its
// 48-hour TTL lapses, and the operator should see that in the log.
//
// No caller fails a job over the answer. Turning a finished import into a
// failed one over disk the node reclaims on its own would be the wrong trade.
func interpretDiscardError(err error) error {
	if err == nil || status.Code(err) == codes.NotFound {
		return nil
	}
	return fmt.Errorf("cpanel migration: discard the staging slot: %w", err)
}

// AgentErrorClass is how a runner should react to an agent's refusal. The
// agent's status codes carry different recoveries and collapsing them would
// either hammer a source with retries or fail jobs an agent restart makes
// recoverable.
type AgentErrorClass struct {
	// Retryable means the same call can be made again as-is.
	Retryable bool
	// Restage means the archive is gone and the job must fetch it again. It is
	// routine: an agent restart drops every staging slot on purpose.
	Restage bool
	// Fatal means this attempt is over and an operator has to look at it.
	Fatal bool
}

func classifyAgentError(err error) AgentErrorClass {
	if err == nil {
		return AgentErrorClass{}
	}
	// A cancelled or timed-out job is the caller's own doing, not the node
	// failing, and must not be recorded as a service fault.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return AgentErrorClass{}
	}
	switch status.Code(err) {
	case codes.Canceled, codes.DeadlineExceeded:
		return AgentErrorClass{Retryable: true}
	case codes.NotFound:
		// The staging id is unknown. Routine after an agent restart: re-stage
		// from the source rather than failing the job.
		return AgentErrorClass{Restage: true}
	case codes.Unavailable:
		return AgentErrorClass{Retryable: true}
	default:
		// FailedPrecondition (expired or held slot, or no such tenant on the
		// node), PermissionDenied, ResourceExhausted, InvalidArgument and
		// Internal all end this attempt. Notably a missing destination tenant
		// is deliberately not NotFound: re-fetching gigabytes would not
		// conjure the tenant, and by then the source credential is revoked.
		return AgentErrorClass{Fatal: true}
	}
}

// RunPhase executes exactly the job's current phase and advances it.
//
// One phase per call is what makes the runner's reclaim safe: a panel that
// dies mid-call leaves the row naming the phase that was running, and every
// phase is written to be re-entrant, so the reclaiming runner repeats it from
// the beginning rather than resuming into the middle of something.
//
// A phase that fails marks the job failed and returns the error. It never
// clears plan_json: the operator needs the parsed plan to understand what
// failed and to decide on a retry.
func (s *MigrationService) RunPhase(ctx context.Context, job *models.CpanelMigration) error {
	if job == nil {
		return errors.New("cpanel migration: no job to run")
	}
	if job.IsTerminal() {
		return s.cleanUpFinished(ctx, job)
	}

	// awaiting_review is left by the operator confirming, not by a tick.
	// Advancing here would provision an account without the consent the phase
	// exists to collect.
	if job.Phase == models.CpanelMigrationPhaseAwaitingReview {
		return nil
	}

	if err := s.runPhase(ctx, job); err != nil {
		return s.interpretPhaseError(ctx, job, err)
	}

	if job.Phase == models.CpanelMigrationPhaseCompleted {
		return s.store.MarkSucceeded(ctx, job.ID)
	}
	return s.store.UpdatePhase(ctx, job.ID, nextPhase(job, job.Phase))
}

// cleanUpFinished retries what a finished job still owes outside the panel:
// the source login a fetch left behind, and the node's staging slot. The
// runner claims a finished job only while one of the two is outstanding.
func (s *MigrationService) cleanUpFinished(ctx context.Context, job *models.CpanelMigration) error {
	sourcePending := job.SourceState.FTPUser != "" && len(job.SourceTokenEnc) != 0
	if !sourcePending && job.StagingID == "" {
		return fmt.Errorf("cpanel migration: job %s has already finished as %q", job.ID, job.Status)
	}
	if sourcePending {
		if err := s.revokeSourceCredential(ctx, job); err != nil {
			return err
		}
	}
	s.settleStaging(ctx, job)
	if sourcePending {
		return s.store.ClearSourceCredentials(ctx, job.ID)
	}
	return nil
}

// interpretPhaseError decides what a phase's error means for the job.
//
// Most of them are not failures. A cPanel full backup takes as long as the
// account is big, a node that bounced drops every staging slot on purpose, and
// a panel shutting down cancels whatever it was doing. Marking the job failed
// for any of those would end an import that is still perfectly recoverable, so
// only an error with no recovery left reaches MarkFailed.
func (s *MigrationService) interpretPhaseError(ctx context.Context, job *models.CpanelMigration, err error) error {
	if ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	if errors.Is(err, errRetryPhase) || errors.Is(err, service.ErrAgentPush) {
		return err
	}
	// Not ready is the ordinary answer while a phase waits on something
	// outside the panel. The job stays where it is and the runner looks again.
	if errors.Is(err, ErrPhaseNotReady) || errors.Is(err, ErrBackupArchiveNotReady) {
		return nil
	}
	// The panel is stopping, or the call outran its deadline. Neither is the
	// job failing, and the reclaiming runner repeats the phase from its start.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	switch class := classifyAgentError(err); {
	case class.Retryable:
		// The node was unreachable, not wrong. Leaving the job in this phase
		// means an operator sees it stop making progress and can cancel;
		// failing it would throw away a staged archive over a restart.
		return err
	case class.Restage:
		// The staged archive is gone. Routine after an agent restart: send the
		// job back to fetch it again rather than failing it.
		if phaseErr := s.store.RewindStaging(ctx, job.ID); phaseErr != nil {
			return errors.Join(err, phaseErr)
		}
		return err
	}

	// Recorded before returning, so a runner that dies immediately after
	// still leaves an operator-visible reason rather than a job stuck in
	// running with an empty error.
	if markErr := s.FailPhase(ctx, job, err.Error()); markErr != nil {
		return errors.Join(err, markErr)
	}
	return err
}

// FailPhase keeps a failed fetch recoverable until its source login is revoked.
// Finishing the job first would erase the token needed to remove that login.
// A failed job does no more import work, so its staged archive can be released
// once the failure is recorded.
func (s *MigrationService) FailPhase(ctx context.Context, job *models.CpanelMigration, reason string) error {
	if err := s.revokeSourceCredential(ctx, job); err != nil {
		return retryPhase(err)
	}
	if err := s.store.MarkFailed(ctx, job.ID, reason); err != nil {
		return err
	}
	s.settleStaging(ctx, job)
	return nil
}

func (s *MigrationService) revokeSourceCredential(ctx context.Context, job *models.CpanelMigration) error {
	if job.SourceState.FTPUser == "" {
		return nil
	}
	source, err := s.SourceFor(job)
	if err != nil {
		return err
	}
	if err := source.DeleteFTP(ctx, job.SourceState.FTPUser); err != nil {
		return fmt.Errorf("cpanel migration: revoke the source credential before finishing: %w", err)
	}
	return nil
}

var errRetryPhase = errors.New("cpanel migration: retry the phase")

func retryPhase(err error) error {
	return fmt.Errorf("%w: %w", errRetryPhase, err)
}

// runPhase dispatches one phase's work. It does not touch status or advance
// the row; RunPhase owns both so every phase records success and failure the
// same way.
func (s *MigrationService) runPhase(ctx context.Context, job *models.CpanelMigration) error {
	switch job.Phase {
	case models.CpanelMigrationPhaseValidating:
		return s.phaseValidating(ctx, job)
	case models.CpanelMigrationPhasePreparingSource:
		return s.phasePreparingSource(ctx, job)
	case models.CpanelMigrationPhaseStaging:
		return s.phaseStaging(ctx, job)
	case models.CpanelMigrationPhaseParsing:
		return s.phaseParsing(ctx, job)
	case models.CpanelMigrationPhaseApplying:
		return s.phaseApplying(ctx, job)
	case models.CpanelMigrationPhaseTransferring:
		return s.phaseTransferring(ctx, job)
	case models.CpanelMigrationPhaseCompleted:
		return s.phaseCompleted(ctx, job)
	default:
		// Explicit rather than silently succeeding: a dispatcher that reported
		// progress it did not make would advance a job past work it skipped.
		return fmt.Errorf("cpanel migration: phase %q is not runnable", job.Phase)
	}
}

// phaseValidating proves the source can produce a backup and that the panel
// can take the account, before the job commits to anything expensive.
func (s *MigrationService) phaseValidating(ctx context.Context, job *models.CpanelMigration) error {
	if job.SourceKind == models.CpanelMigrationSourceUpload {
		// Nothing to probe: the operator supplies the archive.
		return nil
	}
	source, err := s.SourceFor(job)
	if err != nil {
		return err
	}
	probe, err := source.Probe(ctx)
	if err != nil {
		return err
	}
	return checkSourceReadiness(probe)
}

// phasePreparingSource triggers the source's backup and records what the
// staging poll needs to recognise this attempt's archive.
func (s *MigrationService) phasePreparingSource(ctx context.Context, job *models.CpanelMigration) error {
	source, err := s.SourceFor(job)
	if err != nil {
		return err
	}
	// Re-entrant: a reclaimed job that already triggered a backup keeps the
	// baseline it recorded rather than starting a second one.
	if job.SourceState.BackupPID == "" {
		state, err := runPreparingSource(ctx, source)
		if err != nil {
			return err
		}
		if err := s.store.AttachSourceState(ctx, job.ID, state); err != nil {
			return err
		}
		job.SourceState = state
	}

	archive, err := pollBackupArchive(ctx, source, &BackupRequest{
		PID:              job.SourceState.BackupPID,
		ExistingArchives: job.SourceState.BackupBaseline,
	})
	if err != nil {
		// Still building is the ordinary answer, not a failure: the runner
		// leaves the job in this phase and looks again on the next tick.
		return err
	}
	if err := s.store.AttachArchiveName(ctx, job.ID, archive.Name); err != nil {
		return err
	}
	job.SourceState.ArchiveName = archive.Name
	return nil
}
