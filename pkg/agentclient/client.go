// Package agentclient is the panel's gRPC client for the agent's
// ProvisioningService (SyncState, ApplyChange, ListResources). It is
// the counterpart of internal/grpcsrv, which hosts the panel's
// inbound surface.
//
// One Client instance per agent. The panel's services that need to
// talk to agents (orphan reconciler, outbound ApplyChange replacement
// for node_push, etc.) receive a factory and dial on demand; each
// call site owns the connection lifecycle for its operation.
//
// Construction accepts either Insecure=true (dev / loopback / trusted
// network) or a *tls.Config (production mTLS, built from the panel's
// own CA-signed cert + a root pool containing the CA, and pinned to the
// dialed node by NodeTLS.ForNode). Exactly one of those must be set.
package agentclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// defaultKeepalive matches the agent-side keepalive (30s time, 10s
// timeout) so NAT bindings stay warm. Symmetry with the agent's
// client means neither side is first to time the other out.
var defaultKeepalive = keepalive.ClientParameters{
	Time:                30 * time.Second,
	Timeout:             10 * time.Second,
	PermitWithoutStream: true,
}

// longCallKeepalive is for calls that can send nothing for minutes, such as
// a backup. Agents without a ping policy keep gRPC's server default: they
// close the connection after a few pings less than five minutes apart, which
// cuts the call after about two minutes. tcpKeepalive covers the time between
// these pings.
var longCallKeepalive = keepalive.ClientParameters{
	Time:    6 * time.Minute,
	Timeout: 10 * time.Second,
}

// tcpKeepalive finds a lost host and keeps NAT bindings warm on the timing of
// defaultKeepalive. Unlike an HTTP/2 ping, the agent does not count it.
var tcpKeepalive = net.Dialer{KeepAliveConfig: net.KeepAliveConfig{
	Enable: true, Idle: 30 * time.Second, Interval: 10 * time.Second, Count: 3,
}}

// DialOptions bundles the knobs a caller might want to override.
// Exactly one of Insecure or TLSConfig must be set.
type DialOptions struct {
	// Insecure disables TLS entirely. Intended for dev/loopback and
	// for the short window before an agent has completed bootstrap.
	// MUST be false in any deployment where agent traffic crosses
	// an untrusted network.
	Insecure bool

	// TLSConfig carries the client-side mTLS material: the panel's
	// CA-signed client cert (with its private key) in Certificates,
	// and the CA cert in RootCAs. An agent leaf names its node in the
	// CN, not in a SAN the endpoint's hostname could match; panel
	// callers get this config from NodeTLS.ForNode, which requires the
	// leaf CN to be the dialed node's id.
	TLSConfig *tls.Config

	// Extra is a passthrough for callers that want to add
	// interceptors, different credentials, dial timeouts, etc.
	// Applied after the package's own options so it can override.
	Extra []grpc.DialOption
}

// Client is a thin, typed wrapper around the gRPC connections to one
// agent. Constructed via Dial; owned (and Close()-d) by the caller.
//
// Calls that can stay quiet for minutes run on longConn, all others on conn.
// Each connects on its first call.
//
// Client is safe for concurrent use — a grpc.ClientConn multiplexes RPCs
// over a single connection.
type Client struct {
	closeOnce     sync.Once
	conn          *grpc.ClientConn
	longConn      *grpc.ClientConn
	provisioning  agentv1.ProvisioningServiceClient
	longWork      agentv1.ProvisioningServiceClient
	appInstaller  agentv1.AppInstallerServiceClient
	git           agentv1.GitServiceClient
	files         agentv1.FileServiceClient
	databases     agentv1.DatabaseServiceClient
	mail          agentv1.MailServiceClient
	dns           agentv1.DNSServiceClient
	logs          agentv1.LogServiceClient
	webmailImport agentv1.AgentWebmailImportServiceClient
	migration     agentv1.MigrationServiceClient
	csm           agentv1.CSMServiceClient
	sites         agentv1.SiteServiceClient
}

// Dial opens a connection to the agent at endpoint. endpoint may be
// a bare "host:port" or an "https://host:port" URL — the scheme is
// stripped because gRPC uses the authority independently. opts
// controls transport security and extra options.
//
// Dial is lazy: grpc.NewClient does not open a TCP connection until
// the first RPC. Callers typically call ListResources or similar
// immediately after Dial and let the lazy behaviour surface any
// connectivity problem as the RPC's own error.
func Dial(endpoint string, opts DialOptions) (*Client, error) {
	if endpoint == "" {
		return nil, errors.New("agentclient: endpoint is required")
	}
	target := stripScheme(endpoint)

	var creds credentials.TransportCredentials
	switch {
	case opts.Insecure && opts.TLSConfig != nil:
		return nil, errors.New("agentclient: Insecure=true conflicts with a non-nil TLSConfig")
	case opts.Insecure:
		creds = insecure.NewCredentials()
	case opts.TLSConfig != nil:
		creds = credentials.NewTLS(opts.TLSConfig)
	default:
		return nil, errors.New("agentclient: exactly one of Insecure or TLSConfig must be set")
	}
	conn, err := grpc.NewClient(target, append([]grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(defaultKeepalive),
	}, opts.Extra...)...)
	if err != nil {
		return nil, fmt.Errorf("agentclient: dial %q: %w", target, err)
	}
	longOpts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(longCallKeepalive),
	}
	// A custom dialer turns off gRPC's HTTPS_PROXY support, so leave it out
	// when a proxy serves this agent.
	if proxy, err := http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: target}}); err == nil && proxy == nil {
		longOpts = append(longOpts, grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return tcpKeepalive.DialContext(ctx, "tcp", addr)
		}))
	}
	longConn, err := grpc.NewClient(target, append(longOpts, opts.Extra...)...)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("agentclient: dial %q: %w", target, err)
	}
	return newClient(conn, longConn), nil
}

func newClient(conn, longConn *grpc.ClientConn) *Client {
	return &Client{
		conn:          conn,
		longConn:      longConn,
		provisioning:  agentv1.NewProvisioningServiceClient(conn),
		longWork:      agentv1.NewProvisioningServiceClient(longConn),
		appInstaller:  agentv1.NewAppInstallerServiceClient(longConn),
		git:           agentv1.NewGitServiceClient(longConn),
		files:         agentv1.NewFileServiceClient(longConn),
		databases:     agentv1.NewDatabaseServiceClient(longConn),
		mail:          agentv1.NewMailServiceClient(longConn),
		dns:           agentv1.NewDNSServiceClient(conn),
		logs:          agentv1.NewLogServiceClient(longConn),
		webmailImport: agentv1.NewAgentWebmailImportServiceClient(longConn),
		migration:     agentv1.NewMigrationServiceClient(longConn),
		csm:           agentv1.NewCSMServiceClient(conn),
		sites:         agentv1.NewSiteServiceClient(longConn),
	}
}

// Mail returns the agent's MailService client, used by the panel
// to look up DKIM records when wiring DNS for a mail-bearing
// domain.
func (c *Client) Mail() agentv1.MailServiceClient { return c.mail }

// DNS returns the agent's DNSService client, used by admin DNS
// health/drill-down views.
func (c *Client) DNS() agentv1.DNSServiceClient { return c.dns }

// Logs returns the agent's LogService client, used by tenant log
// viewer/download endpoints.
func (c *Client) Logs() agentv1.LogServiceClient { return c.logs }

// WebmailImport returns the agent's mTLS-only
// AgentWebmailImportService client used by the Phase 7-B panel-to-agent
// migrator (phpanelctl migrate-webmail-tenant). Reachable only over
// the agent's mTLS-gated gRPC listener: tenant Basic auth and the
// user's IMAP password are not involved.
func (c *Client) WebmailImport() agentv1.AgentWebmailImportServiceClient {
	return c.webmailImport
}

// Migration returns the agent's MigrationService client, used by the
// cPanel migration runner to stage a source archive on the destination
// node, pull back the metadata tar the plan is built from, and apply the
// bulk data. The account's archive never passes through the panel: only
// the metadata tar does.
func (c *Client) Migration() agentv1.MigrationServiceClient { return c.migration }

// CSM returns the agent's CSMService client, used by the admin API to list
// and lift a node's CSM firewall blocks. The agent reaches CSM's web API on
// loopback, so the panel never talks to CSM directly.
func (c *Client) CSM() agentv1.CSMServiceClient { return c.csm }

// Sites returns the agent's SiteService client, used to upload, deploy,
// activate and remove the versions of static sites.
func (c *Client) Sites() agentv1.SiteServiceClient { return c.sites }

// Conn exposes the gRPC connection for long calls so callers that
// embed a *Client (e.g. service.FilesClient) can construct other
// service clients without re-dialing. The connection lifetime is
// owned by the Client; callers must NOT call Close on it.
func (c *Client) Conn() *grpc.ClientConn { return c.longConn }

// NewClientFromConn wraps a pre-built grpc.ClientConn. Exposed so
// tests (bufconn) and specialised callers (pooled conns) can bypass
// the Dial path. The caller owns the connection and must Close it —
// this wrapper does not take ownership.
func NewClientFromConn(conn *grpc.ClientConn) *Client {
	return newClient(conn, conn)
}

// Close releases the underlying connections. Safe to call multiple
// times; subsequent calls are no-ops. Has no effect on connections
// created via NewClientFromConn — the external owner is responsible
// for those.
func (c *Client) Close() error {
	if c.conn == c.longConn {
		// NewClientFromConn borrows a single connection for both roles.
		return nil
	}
	var err error
	c.closeOnce.Do(func() {
		err = errors.Join(c.conn.Close(), c.longConn.Close())
	})
	return err
}

// ListResources enumerates the agent's current resource inventory.
// Used by the orphan-reconciliation job.
func (c *Client) ListResources(ctx context.Context) (*agentv1.ListResourcesResponse, error) {
	return c.provisioning.ListResources(ctx, &agentv1.ListResourcesRequest{})
}

// GetResource returns the agent's full per-type detail for one
// resource. The orphan-adoption flow calls this so the panel can
// pre-fill its DB row from the agent's truth (document_root,
// engine, password_hash, etc.) instead of the operator typing it
// from memory. Errors map to the agent's gRPC status codes —
// callers should switch on codes.NotFound / codes.InvalidArgument
// to distinguish "no such resource" from "bad request".
func (c *Client) GetResource(ctx context.Context, tenantID, resourceType, resourceID string) (*agentv1.GetResourceResponse, error) {
	return c.provisioning.GetResource(ctx, &agentv1.GetResourceRequest{
		TenantId:     tenantID,
		ResourceType: resourceType,
		ResourceId:   resourceID,
	})
}

// ApplyChange applies a single granular mutation. operation_id is a
// fresh UUID per user-initiated operation; retries of the same
// operation reuse the id so the agent can dedupe.
func (c *Client) ApplyChange(ctx context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	return c.provisioning.ApplyChange(ctx, req)
}

// Provisioning exposes the raw ProvisioningService client for callers
// that drive a server-streaming RPC directly (backup archive download).
// Mirrors Files()/Mail()/DNS().
func (c *Client) Provisioning() agentv1.ProvisioningServiceClient { return c.longWork }

// SyncState pushes a full desired state to the agent. Used for bulk
// reconciliation (for example on node onboarding).
func (c *Client) SyncState(ctx context.Context, state *agentv1.DesiredState) (*agentv1.SyncResult, error) {
	return c.longWork.SyncState(ctx, state)
}

// SetFleetConfig pushes panel-owned, fleet-scoped settings (today
// just the ACME registration email) to the agent. The agent persists
// the values in bbolt; consumers (renewer, future fleet-knob users)
// read with fallback to local agent.yaml.
func (c *Client) SetFleetConfig(ctx context.Context, req *agentv1.FleetConfigRequest) (*agentv1.FleetConfigResult, error) {
	return c.provisioning.SetFleetConfig(ctx, req)
}

// SetRuntimes pushes the panel-managed runtime catalog to the
// agent. Idempotent — the agent reconciles its
// /etc/phpanel/runtimes/operator/ dir against the request payload.
func (c *Client) SetRuntimes(ctx context.Context, req *agentv1.SetRuntimesRequest) (*agentv1.SetRuntimesResult, error) {
	return c.longWork.SetRuntimes(ctx, req)
}

// SetApps pushes the panel-managed app manifest catalog to the agent.
// Idempotent — the agent reconciles its app manifest store against the
// request payload, writing new/updated manifests and removing any that
// are no longer present.
func (c *Client) SetApps(ctx context.Context, req *agentv1.SetAppsRequest) (*agentv1.SetAppsResult, error) {
	return c.provisioning.SetApps(ctx, req)
}

// InstallApp drives the agent's AppInstallerService to install an
// application (identified by slug + version) on a tenant's docroot.
// The caller is responsible for provisioning the database first via
// ApplyChange{Database CREATE}; this RPC handles the app-specific
// extract / configure / install steps on the agent side.
func (c *Client) InstallApp(ctx context.Context, req *agentv1.InstallAppRequest) (*agentv1.InstallAppResponse, error) {
	return c.appInstaller.InstallApp(ctx, req)
}

// InstallAppStatus polls the agent for the terminal state of an async
// install job. The job_id comes from a prior InstallApp call. When the
// agent has restarted and lost in-memory state, it returns Found=false.
func (c *Client) InstallAppStatus(ctx context.Context, req *agentv1.InstallAppStatusRequest) (*agentv1.InstallAppStatusResponse, error) {
	return c.appInstaller.InstallAppStatus(ctx, req)
}

// InitBackupRepo idempotently initialises the panel-configured
// restic repo on the agent. Runs once per node before the first
// BackupTenant call against a fresh S3 prefix.
func (c *Client) InitBackupRepo(ctx context.Context, req *agentv1.InitRepoRequest) (*agentv1.InitRepoResult, error) {
	return c.longWork.InitRepo(ctx, req)
}

// BackupTenant kicks one tenant snapshot end-to-end on the agent
// (DB dump → restic backup → stage cleanup) and returns the
// snapshot id + bytes + sha256 for the panel catalog row. Per-step
// failures come back with success=false + failed_step rather than
// a gRPC error so the panel marks the catalog row failed without
// retrying the whole pipeline.
func (c *Client) BackupTenant(ctx context.Context, req *agentv1.BackupTenantRequest) (*agentv1.BackupTenantResult, error) {
	return c.longWork.BackupTenant(ctx, req)
}

// RestoreTenant rolls a tenant back to a snapshot. The panel MUST
// have flipped the tenant to suspended (and pushed DesiredState)
// before this call so the agent's runtime + web stack do not
// observe a half-restored /home/<user>.
func (c *Client) RestoreTenant(ctx context.Context, req *agentv1.RestoreTenantRequest) (*agentv1.RestoreTenantResult, error) {
	return c.longWork.RestoreTenant(ctx, req)
}

// ForgetBackup runs `restic forget --prune` for one snapshot id.
// Idempotent: forgetting a snapshot already gone returns success
// with already_forgotten=true.
func (c *Client) ForgetBackup(ctx context.Context, req *agentv1.ForgetBackupRequest) (*agentv1.ForgetBackupResult, error) {
	return c.longWork.ForgetBackup(ctx, req)
}

// SetBackupConfig pushes the per-node backup configuration (restic
// repo URL, S3 endpoint + credentials, encryption passphrase) to
// the agent. Idempotent — empty fields preserve stored values, the
// enabled boolean is authoritative.
func (c *Client) SetBackupConfig(ctx context.Context, req *agentv1.SetBackupConfigRequest) (*agentv1.SetBackupConfigResult, error) {
	return c.provisioning.SetBackupConfig(ctx, req)
}

// ListBackupSnapshots returns the snapshot inventory restic has for
// a tenant on the agent's node. Backs the admin restore picker's
// date selector.
func (c *Client) ListBackupSnapshots(ctx context.Context, req *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
	return c.longWork.ListBackupSnapshots(ctx, req)
}

// BrowseBackupSnapshot returns the in-snapshot directory listing at
// path. Empty path = snapshot root. The agent rejects `..` segments
// but the panel rejects path traversal AGAIN at its boundary as
// defence-in-depth so a compromised agent can't be tricked into a
// traversal by a clever path from the panel UI either.
func (c *Client) BrowseBackupSnapshot(ctx context.Context, req *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
	return c.longWork.BrowseBackupSnapshot(ctx, req)
}

// RestoreBackupPaths kicks off a granular restore of one or more
// in-snapshot paths. Mode controls overwrite vs staging semantics;
// the panel is responsible for flipping the tenant to suspended
// before calling with mode=OVERWRITE.
func (c *Client) RestoreBackupPaths(ctx context.Context, req *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
	return c.longWork.RestoreBackupPaths(ctx, req)
}

// InstallWordPress drives the agent's AppInstallerService to lay
// down a fresh WordPress install on a tenant's docroot. The panel
// is responsible for provisioning the database first (via
// ApplyChange{Database CREATE}); this RPC handles the WP-side
// extract / wp-config / wp-cli install.
func (c *Client) InstallWordPress(ctx context.Context, req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
	return c.appInstaller.InstallWordPress(ctx, req)
}

func (c *Client) UpdateWordPress(ctx context.Context, req *agentv1.UpdateWordPressRequest) (*agentv1.UpdateWordPressResponse, error) {
	return c.appInstaller.UpdateWordPress(ctx, req)
}

func (c *Client) WordPressInventory(ctx context.Context, req *agentv1.WordPressInventoryRequest) (*agentv1.WordPressInventoryResponse, error) {
	return c.appInstaller.WordPressInventory(ctx, req)
}

// UninstallWordPress wipes the WordPress filesystem layout from a
// tenant docroot via the agent's AppInstallerService. Database
// removal is the panel's responsibility (ApplyChange{Database
// DELETE}); this RPC only owns the file tree.
func (c *Client) UninstallWordPress(ctx context.Context, req *agentv1.UninstallWordPressRequest) (*agentv1.UninstallWordPressResponse, error) {
	return c.appInstaller.UninstallWordPress(ctx, req)
}

// UninstallApp removes a generic app's filesystem layout from a tenant
// docroot via the agent's AppInstallerService. Database removal is the
// panel's responsibility; this RPC only owns the file tree.
func (c *Client) UninstallApp(ctx context.Context, req *agentv1.UninstallAppRequest) (*agentv1.UninstallAppResponse, error) {
	return c.appInstaller.UninstallApp(ctx, req)
}

// Git repository RPCs drive the agent's GitService. The panel owns the
// repository metadata; these perform the on-demand actions as the
// tenant Linux user.
func (c *Client) CreateGitRepository(ctx context.Context, req *agentv1.CreateRepositoryRequest) (*agentv1.GitRepositoryResponse, error) {
	return c.git.CreateRepository(ctx, req)
}

func (c *Client) ListGitRepositories(ctx context.Context, req *agentv1.ListRepositoriesRequest) (*agentv1.ListRepositoriesResponse, error) {
	return c.git.ListRepositories(ctx, req)
}

func (c *Client) PullGitRepository(ctx context.Context, req *agentv1.PullRepositoryRequest) (*agentv1.GitRepositoryResponse, error) {
	return c.git.PullRepository(ctx, req)
}

func (c *Client) DeployGitRepository(ctx context.Context, req *agentv1.DeployRepositoryRequest) (*agentv1.GitRepositoryResponse, error) {
	return c.git.DeployRepository(ctx, req)
}

func (c *Client) DeleteGitRepository(ctx context.Context, req *agentv1.DeleteRepositoryRequest) (*agentv1.DeleteRepositoryResponse, error) {
	return c.git.DeleteRepository(ctx, req)
}

// Databases returns the agent's DatabaseService client. Used by
// the panel's db-manager proxy to forward per-tenant SQL execution
// over the same mTLS channel as the rest of the agent calls.
func (c *Client) Databases() agentv1.DatabaseServiceClient { return c.databases }

// Files returns the agent's FileService client. Used by the panel's
// file-manager proxy to forward per-tenant file ops over the
// existing mTLS channel — see core/internal/api/account/files_proxy.go.
func (c *Client) Files() agentv1.FileServiceClient { return c.files }

// stripScheme turns "https://host:port" or "grpc://host:port" into
// "host:port" because grpc.NewClient wants the authority without a
// URL scheme. Leaves bare "host:port" values untouched.
func stripScheme(endpoint string) string {
	for _, scheme := range []string{"https://", "http://", "grpc://", "grpcs://"} {
		if strings.HasPrefix(endpoint, scheme) {
			return strings.TrimPrefix(endpoint, scheme)
		}
	}
	return endpoint
}
