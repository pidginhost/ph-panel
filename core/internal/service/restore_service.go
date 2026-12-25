package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// ErrInvalidRestorePath is returned by the panel-side path
// validator. The agent also rejects bad paths but the panel
// duplicates the check at the boundary for defence in depth: a
// compromised browser session can't trick the agent into a
// traversal even if the agent rejection ever regresses.
var ErrInvalidRestorePath = errors.New("restore: invalid path")

// ErrRestoreServiceMisconfigured is returned by the constructor's
// post-conditions; callers in production wire the real lookups +
// agent dialers via NewRestoreServiceFromPusher.
var ErrRestoreServiceMisconfigured = errors.New("restore: misconfigured service")

// defaultConvergeTimeout caps the wait for the suspend ApplyChange
// to converge end-to-end on the agent. The pusher's PushWithRetry
// already retries transient transport failures inside this window.
const defaultConvergeTimeout = 60 * time.Second

// maxRestorePathBytes mirrors the agent-side cap. Keeping it the
// same on both sides means panel-side rejections produce the same
// error UX as agent-side rejections.
const maxRestorePathBytes = 4096
const maxRestorePaths = 256
const maxSnapshotIDBytes = 128

// AccountLookup is the seam the RestoreService uses to resolve an
// account id to the tenant + node + user tuple. Production wires the
// AccountRepo + NodeRepo + UserRepo via accountRepoLookup; tests
// inject in-memory stubs without touching Postgres.
type AccountLookup interface {
	Account(ctx context.Context, accountID uuid.UUID) (*models.Account, *models.Node, *models.User, error)
}

// RestoreServiceConfig bundles the seams the restore service needs.
// Logger may be nil — slog.Default() is used. ConvergeAfter <= 0
// falls back to defaultConvergeTimeout.
type RestoreServiceConfig struct {
	Logger   *slog.Logger
	Accounts AccountLookup
	// List, Browse, Restore are the three agent RPC seams. Tests
	// inject fakes; production wires through the agent client.
	List    func(ctx context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error)
	Browse  func(ctx context.Context, req *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error)
	Restore func(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error)
	// Apply is the ApplyChange seam used for the suspend dance in
	// overwrite mode. Tests inject a fake; production wires
	// through the existing ApplyChangePusher.
	Apply func(ctx context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error)
	// SuspendDB flips the panel DB account status to suspended
	// (and emits the tenant.status_changed event). Production
	// wires this to accountSvc.SuspendAccount. The restore
	// service calls SuspendDB BEFORE Apply so the panel and
	// agent agree on the post-restore state; the operator must
	// explicitly resume via the existing /accounts/{id}/activate
	// endpoint after verifying the restore. Optional in tests
	// that don't care about the panel-side row.
	SuspendDB func(ctx context.Context, accountID uuid.UUID) error
	// KeepFolders ends the removal of the static site folders of domains
	// removed before, so that an overwrite restore may bring files of them
	// back. Optional.
	KeepFolders   func(ctx context.Context, accountID uuid.UUID) error
	ConvergeAfter time.Duration
}

// RestoreService coordinates the panel-side granular restore flow:
// snapshot listing, in-snapshot browsing with defence-in-depth path
// validation, and the restore itself with a per-tenant mutex and an
// explicit suspend-then-restore dance for OVERWRITE mode.
type RestoreService struct {
	logger        *slog.Logger
	accounts      AccountLookup
	list          func(ctx context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error)
	browse        func(ctx context.Context, req *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error)
	restore       func(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error)
	apply         func(ctx context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error)
	suspendDB     func(ctx context.Context, accountID uuid.UUID) error
	keepFolders   func(ctx context.Context, accountID uuid.UUID) error
	convergeAfter time.Duration

	// tenantLocks holds a *sync.Mutex per tenant uuid. Two restores
	// against the same tenant must serialise so the second does
	// not start its destructive RPC while the first is still
	// applying. The map itself is guarded by tenantLocksMu.
	tenantLocksMu sync.Mutex
	tenantLocks   map[uuid.UUID]*sync.Mutex
}

// NewRestoreService builds a service from explicit seams. Used by
// tests. Production callers use NewRestoreServiceFromPusher which
// fills the seams from existing infrastructure.
func NewRestoreService(cfg RestoreServiceConfig) *RestoreService {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	converge := cfg.ConvergeAfter
	if converge <= 0 {
		converge = defaultConvergeTimeout
	}
	return &RestoreService{
		logger:        logger,
		accounts:      cfg.Accounts,
		list:          cfg.List,
		browse:        cfg.Browse,
		restore:       cfg.Restore,
		apply:         cfg.Apply,
		suspendDB:     cfg.SuspendDB,
		keepFolders:   cfg.KeepFolders,
		convergeAfter: converge,
		tenantLocks:   make(map[uuid.UUID]*sync.Mutex),
	}
}

// NewRestoreServiceFromPusher wires the restore service to live
// infrastructure: the AccountRepo + NodeRepo for the lookup, and a
// per-call agent client dial via the supplied dialer. The apply
// seam is the supplied ApplyChangePusher, which already understands
// connection pools + retries + audit logging.
//
// nodeTLS may be nil for HTTP-only fixtures; production passes the
// panel's agent dial material, and each dial is pinned to the
// account's node.
func NewRestoreServiceFromPusher(
	db *sql.DB,
	logger *slog.Logger,
	nodeTLS *agentclient.NodeTLS,
	pusher *ApplyChangePusher,
	accountSvc *AccountService,
) *RestoreService {
	accounts := &accountRepoLookup{
		accounts: repo.NewAccountRepo(db),
		nodes:    repo.NewNodeRepo(db),
		users:    repo.NewUserRepo(db),
	}
	dial := newAgentDialer(nodeTLS)
	dialFor := func(ctx context.Context, accountID uuid.UUID) (*agentclient.Client, error) {
		_, node, _, err := accounts.Account(ctx, accountID)
		if err != nil {
			return nil, err
		}
		if node == nil {
			return nil, fmt.Errorf("restore: account %s has no node", accountID)
		}
		if node.AgentURL == "" {
			return nil, fmt.Errorf("restore: node %s has no agent_url", node.ID)
		}
		cli, err := dial(node.ID, node.AgentURL)
		if err != nil {
			return nil, fmt.Errorf("restore: dial agent %s: %w", node.AgentURL, err)
		}
		return cli, nil
	}
	withClient := func(ctx context.Context, accountID uuid.UUID, fn func(*agentclient.Client) error) error {
		cli, err := dialFor(ctx, accountID)
		if err != nil {
			return err
		}
		defer func() { _ = cli.Close() }()
		return fn(cli)
	}
	suspendDB := func(ctx context.Context, accountID uuid.UUID) error {
		if accountSvc == nil {
			return fmt.Errorf("restore: AccountService not wired")
		}
		return accountSvc.SuspendAccount(ctx, accountID)
	}
	return NewRestoreService(RestoreServiceConfig{
		Logger:    logger,
		Accounts:  accounts,
		SuspendDB: suspendDB,
		KeepFolders: func(ctx context.Context, accountID uuid.UUID) error {
			return keepStaticSiteFolders(ctx, db, accountID)
		},
		List: func(ctx context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
			accountID, err := uuid.Parse(req.GetTenantId())
			if err != nil {
				return nil, fmt.Errorf("restore: invalid tenant id %q: %w", req.GetTenantId(), err)
			}
			var resp *agentv1.ListBackupSnapshotsResponse
			err = withClient(ctx, accountID, func(c *agentclient.Client) error {
				r, e := c.ListBackupSnapshots(ctx, req)
				resp = r
				return e
			})
			return resp, err
		},
		Browse: func(ctx context.Context, req *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
			accountID, err := uuid.Parse(req.GetTenantId())
			if err != nil {
				return nil, fmt.Errorf("restore: invalid tenant id %q: %w", req.GetTenantId(), err)
			}
			var resp *agentv1.BrowseBackupSnapshotResponse
			err = withClient(ctx, accountID, func(c *agentclient.Client) error {
				r, e := c.BrowseBackupSnapshot(ctx, req)
				resp = r
				return e
			})
			return resp, err
		},
		Restore: func(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
			accountID, err := uuid.Parse(req.GetTenantId())
			if err != nil {
				return nil, fmt.Errorf("restore: invalid tenant id %q: %w", req.GetTenantId(), err)
			}
			var resp *agentv1.RestoreBackupPathsResponse
			err = withClient(ctx, accountID, func(c *agentclient.Client) error {
				r, e := c.RestoreBackupPaths(ctx, req)
				resp = r
				return e
			})
			return resp, err
		},
		Apply: func(ctx context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
			if pusher == nil {
				return nil, fmt.Errorf("%w: ApplyChange pusher not wired", ErrRestoreServiceMisconfigured)
			}
			accountID, err := uuid.Parse(req.GetTenantId())
			if err != nil {
				return nil, fmt.Errorf("restore: invalid tenant id %q: %w", req.GetTenantId(), err)
			}
			_, node, _, err := accounts.Account(ctx, accountID)
			if err != nil {
				return nil, err
			}
			if node == nil {
				return nil, fmt.Errorf("restore: account %s has no node", accountID)
			}
			return pusher.PushWithRetry(ctx, node.ID, req, DefaultRetryPolicy())
		},
	})
}

// ListSnapshots returns the restic snapshot inventory for a tenant.
// Backs the admin restore picker's date selector.
func (s *RestoreService) ListSnapshots(ctx context.Context, accountID uuid.UUID) (*agentv1.ListBackupSnapshotsResponse, error) {
	if s.list == nil {
		return nil, ErrRestoreServiceMisconfigured
	}
	ctx, cancel := context.WithTimeout(ctx, RestoreJobTimeout)
	defer cancel()
	return s.list(ctx, &agentv1.ListBackupSnapshotsRequest{TenantId: accountID.String()})
}

// Browse returns the in-snapshot directory listing at path. The
// panel validates path traversal at its own boundary so the agent
// (which validates too) is not the sole gate.
func (s *RestoreService) Browse(ctx context.Context, accountID uuid.UUID, snapshotID, p string) (*agentv1.BrowseBackupSnapshotResponse, error) {
	if s.browse == nil {
		return nil, ErrRestoreServiceMisconfigured
	}
	if snapshotID == "" {
		return nil, fmt.Errorf("%w: snapshot_id is required", ErrInvalidRestorePath)
	}
	snapshotID, err := validateSnapshotID(snapshotID)
	if err != nil {
		return nil, err
	}
	cleaned, err := validateBrowsePath(p)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RestoreJobTimeout)
	defer cancel()
	return s.browse(ctx, &agentv1.BrowseBackupSnapshotRequest{
		TenantId:   accountID.String(),
		SnapshotId: snapshotID,
		Path:       cleaned,
	})
}

// RestorePathsRequest is the panel-facing shape of a granular
// restore call. It is the unit of work the admin REST handler hands
// to the service.
type RestorePathsRequest struct {
	SnapshotID  string
	Paths       []string
	RestoreKind agentv1.RestoreKind
	Mode        agentv1.RestoreMode
}

// RestoreResult carries the agent's job id back to the caller plus
// a flag indicating whether the service actually performed the
// panel-side suspend dance (false when an operator already owns
// the suspension).
type RestoreResult struct {
	JobID           string
	TenantSuspended bool
}

// Restore performs a granular restore. STAGING mode calls the agent
// directly. OVERWRITE mode acquires the per-tenant lock, pushes
// status=suspended via ApplyChange, waits for that to converge, and
// only then calls the destructive restore RPC. Resume is NEVER
// automatic — the operator explicitly resumes after verifying the
// restore. The per-tenant mutex prevents two concurrent restores
// from racing each other on the same tenant.
func (s *RestoreService) Restore(ctx context.Context, accountID uuid.UUID, req RestorePathsRequest) (RestoreResult, error) {
	if s.restore == nil {
		return RestoreResult{}, ErrRestoreServiceMisconfigured
	}
	if req.SnapshotID == "" {
		return RestoreResult{}, fmt.Errorf("%w: snapshot_id is required", ErrInvalidRestorePath)
	}
	snapshotID, err := validateSnapshotID(req.SnapshotID)
	if err != nil {
		return RestoreResult{}, err
	}
	if len(req.Paths) == 0 {
		return RestoreResult{}, fmt.Errorf("%w: at least one path is required", ErrInvalidRestorePath)
	}
	if len(req.Paths) > maxRestorePaths {
		return RestoreResult{}, fmt.Errorf("%w: too many paths (max %d)", ErrInvalidRestorePath, maxRestorePaths)
	}
	if err := validateRestoreKind(req.RestoreKind); err != nil {
		return RestoreResult{}, err
	}
	if err := validateRestoreMode(req.Mode); err != nil {
		return RestoreResult{}, err
	}
	cleanedPaths := make([]string, 0, len(req.Paths))
	for _, p := range req.Paths {
		cleaned, err := validateRestorePath(p)
		if err != nil {
			return RestoreResult{}, err
		}
		cleanedPaths = append(cleanedPaths, cleaned)
	}

	lock := s.lockForTenant(accountID)
	lock.Lock()
	defer lock.Unlock()

	result := RestoreResult{}
	if req.Mode == agentv1.RestoreMode_RESTORE_MODE_OVERWRITE {
		if s.accounts == nil {
			return result, fmt.Errorf("%w: account lookup not wired", ErrRestoreServiceMisconfigured)
		}
		account, node, user, err := s.accounts.Account(ctx, accountID)
		if err != nil {
			return result, fmt.Errorf("restore: account lookup: %w", err)
		}
		if account == nil {
			return result, fmt.Errorf("restore: account %s not found", accountID)
		}
		if node == nil {
			return result, fmt.Errorf("restore: account %s has no node", accountID)
		}
		// An overwrite restore requires an operator-owned suspension.
		// Take over a bandwidth suspension too, so a later usage report
		// cannot reactivate the tenant before the operator verifies it.
		if account.Status != models.StatusSuspended || account.SuspensionReason == models.SuspensionReasonBandwidth {
			if account.SuspensionReason == models.SuspensionReasonBandwidth && s.suspendDB == nil {
				return result, fmt.Errorf("%w: suspension ownership not wired", ErrRestoreServiceMisconfigured)
			}
			if s.apply == nil {
				return result, fmt.Errorf("restore: ApplyChange seam not wired")
			}
			username := ""
			if user != nil {
				username = strings.TrimSpace(user.Username)
			}
			if username == "" {
				return result, fmt.Errorf("restore: account %s has no login username", accountID)
			}
			// 1) Flip the panel DB so the panel-side row matches
			//    the post-restore state. The operator resumes via
			//    the existing /accounts/{id}/activate endpoint
			//    after verifying the restore. Skipping this step
			//    would leave the panel reading status=active while
			//    the agent has the tenant suspended — exactly the
			//    drift the orphan reconciler is supposed to prevent.
			if s.suspendDB != nil {
				if err := s.suspendDB(ctx, accountID); err != nil {
					return result, fmt.Errorf("restore: suspend panel row: %w", err)
				}
			}
			// 2) Push the change synchronously to the agent and
			//    wait for convergence (capped at convergeAfter).
			//    Username is included so the agent's Tenant UPDATE
			//    upsert recovery path can rebuild missing desired
			//    state without creating an empty-username tenant.
			//    Existing tenants keep their stored username on
			//    UPDATE; the field matters only for the missing-row
			//    recovery case.
			suspendCtx, cancel := context.WithTimeout(ctx, s.convergeAfter)
			res, err := s.apply(suspendCtx, &agentv1.ChangeRequest{
				TenantId: accountID.String(),
				Type:     agentv1.ChangeType_UPDATE,
				Change: &agentv1.ChangeRequest_Tenant{Tenant: &agentv1.Tenant{
					Id:       accountID.String(),
					Username: username,
					Status:   models.StatusSuspended,
				}},
			})
			cancel()
			if err != nil {
				return result, fmt.Errorf("restore: suspend converge: %w", err)
			}
			if res != nil && !res.Success {
				return result, fmt.Errorf("restore: suspend converge: %s", res.Message)
			}
			result.TenantSuspended = true
		}
		if s.keepFolders != nil {
			if err := s.keepFolders(ctx, accountID); err != nil {
				return result, fmt.Errorf("restore: %w", err)
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, RestoreJobTimeout)
	defer cancel()
	resp, err := s.restore(ctx, &agentv1.RestoreBackupPathsRequest{
		TenantId:    accountID.String(),
		SnapshotId:  snapshotID,
		Paths:       cleanedPaths,
		RestoreKind: req.RestoreKind,
		Mode:        req.Mode,
	})
	if err != nil {
		return result, fmt.Errorf("restore: rpc: %w", err)
	}
	if resp == nil {
		return result, fmt.Errorf("restore: empty agent response")
	}
	result.JobID = resp.GetJobId()
	s.logger.Info("granular restore queued",
		"account_id", accountID,
		"snapshot_id", snapshotID,
		"mode", req.Mode.String(),
		"kind", req.RestoreKind.String(),
		"paths", len(cleanedPaths),
		"job_id", result.JobID,
		"tenant_suspended_by_panel", result.TenantSuspended,
	)
	return result, nil
}

func (s *RestoreService) lockForTenant(accountID uuid.UUID) *sync.Mutex {
	s.tenantLocksMu.Lock()
	defer s.tenantLocksMu.Unlock()
	m, ok := s.tenantLocks[accountID]
	if !ok {
		m = &sync.Mutex{}
		s.tenantLocks[accountID] = m
	}
	return m
}

// accountRepoLookup adapts the panel repos to the AccountLookup
// seam used by the restore service.
type accountRepoLookup struct {
	accounts *repo.AccountRepo
	nodes    *repo.NodeRepo
	users    *repo.UserRepo
}

func (a *accountRepoLookup) Account(ctx context.Context, accountID uuid.UUID) (*models.Account, *models.Node, *models.User, error) {
	acct, err := a.accounts.FindByID(ctx, accountID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load account %s: %w", accountID, err)
	}
	if acct == nil {
		return nil, nil, nil, nil
	}
	user, err := a.users.FindByID(ctx, acct.UserID)
	if err != nil {
		return acct, nil, nil, fmt.Errorf("load user %s: %w", acct.UserID, err)
	}
	if acct.NodeID == nil {
		return acct, nil, user, nil
	}
	node, err := a.nodes.FindByID(ctx, *acct.NodeID)
	if err != nil {
		return acct, nil, user, fmt.Errorf("load node %s: %w", *acct.NodeID, err)
	}
	return acct, node, user, nil
}

func validateSnapshotID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("%w: snapshot_id is required", ErrInvalidRestorePath)
	}
	if len(id) > maxSnapshotIDBytes {
		return "", fmt.Errorf("%w: snapshot_id too long (max %d bytes)", ErrInvalidRestorePath, maxSnapshotIDBytes)
	}
	if id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return "", fmt.Errorf("%w: snapshot_id must be a single path segment", ErrInvalidRestorePath)
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", fmt.Errorf("%w: snapshot_id contains unsupported characters", ErrInvalidRestorePath)
	}
	return id, nil
}

// validateBrowsePath accepts the empty string and "/" as snapshot
// root, otherwise enforces an absolute, traversal-free, NUL-free,
// glob-free path. Mirrors the agent's normalizeBrowsePath so
// rejections are symmetric and operators see consistent errors.
func validateBrowsePath(p string) (string, error) {
	if p == "" || p == "/" {
		return "", nil
	}
	if len(p) > maxRestorePathBytes {
		return "", fmt.Errorf("%w: path too long (max %d bytes)", ErrInvalidRestorePath, maxRestorePathBytes)
	}
	if strings.ContainsRune(p, '\x00') {
		return "", fmt.Errorf("%w: NUL byte rejected", ErrInvalidRestorePath)
	}
	if strings.Contains(p, `\`) {
		return "", fmt.Errorf("%w: backslash rejected", ErrInvalidRestorePath)
	}
	if strings.ContainsAny(p, `*?[]`) {
		return "", fmt.Errorf("%w: glob metacharacter rejected", ErrInvalidRestorePath)
	}
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: absolute path required", ErrInvalidRestorePath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: traversal segment `..` rejected", ErrInvalidRestorePath)
		}
	}
	clean := path.Clean(p)
	if clean == "/" {
		return "", nil
	}
	return clean, nil
}

// validateRestorePath is the stricter validator used for paths the
// operator selected for actual restore — empty/root not allowed.
func validateRestorePath(p string) (string, error) {
	cleaned, err := validateBrowsePath(p)
	if err != nil {
		return "", err
	}
	if cleaned == "" {
		return "", fmt.Errorf("%w: restore path must not be empty or root", ErrInvalidRestorePath)
	}
	return cleaned, nil
}

func validateRestoreKind(k agentv1.RestoreKind) error {
	switch k {
	case agentv1.RestoreKind_RESTORE_KIND_MAILDIR_FOLDER,
		agentv1.RestoreKind_RESTORE_KIND_VCARD,
		agentv1.RestoreKind_RESTORE_KIND_CALENDAR,
		agentv1.RestoreKind_RESTORE_KIND_DATABASE,
		agentv1.RestoreKind_RESTORE_KIND_SITE_FILES:
		return nil
	default:
		return fmt.Errorf("%w: unsupported restore_kind", ErrInvalidRestorePath)
	}
}

func validateRestoreMode(m agentv1.RestoreMode) error {
	switch m {
	case agentv1.RestoreMode_RESTORE_MODE_STAGING, agentv1.RestoreMode_RESTORE_MODE_OVERWRITE:
		return nil
	default:
		return fmt.Errorf("%w: unsupported restore mode", ErrInvalidRestorePath)
	}
}
