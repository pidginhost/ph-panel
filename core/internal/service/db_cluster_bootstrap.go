package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/dbclusterboot"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// Sentinel errors the admin API maps to HTTP status codes.
var (
	// ErrClusterNotFound is returned when the cluster id does not exist.
	ErrClusterNotFound = errors.New("db cluster not found")
	// ErrClusterNotBootstrappable is returned for a cluster that cannot be
	// bootstrapped as configured (wrong engine, inactive, no members, or no
	// sealing key).
	ErrClusterNotBootstrappable = errors.New("db cluster cannot be bootstrapped")
	// ErrInsufficientQuorum is returned when too few members are registered
	// to form an etcd quorum and the single-node override was not set.
	ErrInsufficientQuorum = errors.New("insufficient members for etcd quorum")

	// ErrNoPrimary is returned when the Patroni primary cannot be resolved:
	// a multi-member cluster must have exactly one member with role 'leader'.
	ErrNoPrimary = errors.New("cluster has no single designated primary")

	errClusterSecretsChanged = errors.New("cluster secrets changed while bootstrapping")
)

const (
	etcdPeerPort           = 2380
	etcdClientPort         = 2379
	patroniRestPort        = 8008
	patroniPGPort          = 5432
	defaultEtcdVersion     = "3.5.16"
	defaultPatroniVersion  = "3.3.2"
	defaultPostgresVersion = "16"
	defaultWritePort       = 5000
	defaultReadPort        = 5001
	quorumMinMembers       = 3
	secretSealAttempts     = 3
	// VRRP priorities are 1-254. Assign from the top down by push order
	// (primary highest) so ordinary cluster sizes stay distinct.
	keepalivedPriorityBase = 254
	keepalivedPriorityStep = 1
	keepalivedMaxPriority  = 254
	// defaultPushTimeout bounds each per-member BootstrapCluster push so one
	// unreachable member cannot stall the whole bootstrap run.
	defaultPushTimeout = 60 * time.Second
)

// clusterBootstrapRepo is the persistence surface the bootstrap flow needs.
// Satisfied by *repo.DbClusterRepo.
type clusterBootstrapRepo interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.DbCluster, error)
	ListMembers(ctx context.Context, clusterID uuid.UUID) ([]models.DbClusterMember, error)
	UpdateCredentialsEncIfUnchanged(ctx context.Context, id uuid.UUID, previousEnc, credentialsEnc []byte) (bool, error)
}

// secretSealer seals/unseals the cluster secret bundle. Satisfied by
// *crypto.Keyring.
type secretSealer interface {
	Configured() bool
	Encrypt(plaintext []byte) ([]byte, error)
	Decrypt(ciphertext []byte) ([]byte, error)
}

// etcdBootstrapPusher delivers a BootstrapCluster RPC to one member agent.
type etcdBootstrapPusher interface {
	PushEtcdBootstrap(ctx context.Context, nodeID uuid.UUID, req *agentv1.BootstrapClusterRequest) (*agentv1.BootstrapClusterResponse, error)
}

// DbClusterBootstrapService orchestrates the agent-driven cluster bootstrap.
// It mints (once) and seals the etcd PKI plus Patroni credentials, then pushes
// each member its bootstrap desired state over mTLS.
type DbClusterBootstrapService struct {
	clusters      clusterBootstrapRepo
	keyring       secretSealer
	pusher        etcdBootstrapPusher
	newPKI        func() (*dbclusterboot.EtcdPKI, error)
	newPatroni    func() (*dbclusterboot.PatroniSecrets, error)
	newKeepalived func() (*dbclusterboot.KeepalivedSecrets, error)
	etcdVersion   string
	pushTimeout   time.Duration
	logger        *slog.Logger
}

// NewDbClusterBootstrapService builds the service. etcdVersion pins the
// installed etcd package version; empty falls back to the built-in default.
func NewDbClusterBootstrapService(
	clusters clusterBootstrapRepo,
	keyring secretSealer,
	pusher etcdBootstrapPusher,
	etcdVersion string,
	logger *slog.Logger,
) *DbClusterBootstrapService {
	if logger == nil {
		logger = slog.Default()
	}
	if etcdVersion == "" {
		etcdVersion = defaultEtcdVersion
	}
	return &DbClusterBootstrapService{
		clusters:      clusters,
		keyring:       keyring,
		pusher:        pusher,
		newPKI:        dbclusterboot.NewEtcdPKI,
		newPatroni:    dbclusterboot.NewPatroniSecrets,
		newKeepalived: dbclusterboot.NewKeepalivedSecrets,
		etcdVersion:   etcdVersion,
		pushTimeout:   defaultPushTimeout,
		logger:        logger,
	}
}

// BootstrapOptions tunes a bootstrap run.
type BootstrapOptions struct {
	// AllowSingleNode permits bootstrapping fewer than the quorum minimum
	// (an explicit dev-only escape hatch); production clusters need >=3.
	AllowSingleNode bool
}

// MemberBootstrapResult is one member's outcome.
type MemberBootstrapResult struct {
	NodeID         uuid.UUID `json:"node_id"`
	PatroniName    string    `json:"patroni_name"`
	Phase          string    `json:"phase,omitempty"`
	EtcdHealthy    bool      `json:"etcd_healthy"`
	IsPrimary      bool      `json:"is_primary"`
	PatroniRunning bool      `json:"patroni_running"`
	PatroniRole    string    `json:"patroni_role,omitempty"`
	HAProxyRunning bool      `json:"haproxy_running"`
	VIPActive      bool      `json:"vip_active"`
	Error          string    `json:"error,omitempty"`
}

// BootstrapResult is the per-member summary of a bootstrap run.
type BootstrapResult struct {
	ClusterID uuid.UUID               `json:"cluster_id"`
	Members   []MemberBootstrapResult `json:"members"`
}

// Bootstrap validates the cluster, mints+seals the cluster secrets (reusing an
// existing sealed bundle so re-triggers keep certs and credentials stable), and
// pushes each member its bootstrap desired state. Pre-flight failures return an
// error; per-member push failures are captured in the result so a partial ring
// still reports progress.
func (s *DbClusterBootstrapService) Bootstrap(ctx context.Context, clusterID uuid.UUID, opts BootstrapOptions) (*BootstrapResult, error) {
	var lastErr error
	for attempt := 0; attempt < secretSealAttempts; attempt++ {
		result, err := s.bootstrapOnce(ctx, clusterID, opts)
		if errors.Is(err, errClusterSecretsChanged) {
			lastErr = err
			continue
		}
		return result, err
	}
	return nil, fmt.Errorf("seal cluster secrets: %w", lastErr)
}

func (s *DbClusterBootstrapService) bootstrapOnce(ctx context.Context, clusterID uuid.UUID, opts BootstrapOptions) (*BootstrapResult, error) {
	cluster, err := s.clusters.FindByID(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("load cluster: %w", err)
	}
	if cluster == nil {
		return nil, ErrClusterNotFound
	}
	if cluster.Engine != models.DbClusterEnginePostgreSQL {
		return nil, fmt.Errorf("%w: bootstrap supports PostgreSQL clusters only, got %q", ErrClusterNotBootstrappable, cluster.Engine)
	}
	if cluster.Status != models.DbClusterStatusActive {
		return nil, fmt.Errorf("%w: cluster status is %q", ErrClusterNotBootstrappable, cluster.Status)
	}

	members, err := s.clusters.ListMembers(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("%w: cluster has no members", ErrClusterNotBootstrappable)
	}
	if len(members) < quorumMinMembers && !opts.AllowSingleNode {
		return nil, fmt.Errorf("%w: %d members registered, etcd quorum needs at least %d (or set allow_single_node)",
			ErrInsufficientQuorum, len(members), quorumMinMembers)
	}

	if !s.keyring.Configured() {
		return nil, fmt.Errorf("%w: encryption key not configured; cannot seal cluster secrets", ErrClusterNotBootstrappable)
	}

	// Resolve each member's advertise host before minting secrets, so
	// deterministic config errors fail without updating credentials_enc.
	hosts := make(map[uuid.UUID]string, len(members))
	for _, m := range members {
		host, err := hostFromRestURL(m.RestURL)
		if err != nil {
			return nil, fmt.Errorf("member %q (%s): %w", m.PatroniName, m.NodeID, err)
		}
		hosts[m.NodeID] = host
	}

	// The single primary runs Patroni's initdb + becomes the first leader (F2).
	primary, err := primaryMember(members)
	if err != nil {
		return nil, err
	}

	initialCluster := make([]*agentv1.EtcdPeer, 0, len(members))
	etcdEndpoints := make([]string, 0, len(members))
	for _, m := range members {
		initialCluster = append(initialCluster, &agentv1.EtcdPeer{
			Name:    m.PatroniName,
			PeerUrl: etcdURL(hosts[m.NodeID], etcdPeerPort),
		})
		etcdEndpoints = append(etcdEndpoints, etcdURL(hosts[m.NodeID], etcdClientPort))
	}
	pgVersion, patroniVersion := clusterVersions(cluster)
	// watchdog.mode=required fences a multi-node cluster (section 7); a
	// single-node dev cluster has no failover to fence, so it stays automatic.
	watchdog := watchdogModeForMembers(members)
	// F4 routing: HAProxy backends are every member; keepalived floats the VIP.
	// Routing is attached only when the operator configured a VIP interface
	// (the NIC the agent cannot guess); otherwise the cluster bootstraps the
	// etcd + Patroni core exactly as before.
	routing := clusterRoutingConfig(cluster)
	haproxyBackends := haproxyBackendsFor(members, hosts)
	pushOrder := bootstrapPushOrder(members, primary.NodeID)
	if err := validateRoutingConfig(cluster, routing, haproxyBackends, len(pushOrder)); err != nil {
		return nil, err
	}

	pki, patroniSecrets, keepalivedSecrets, envelope, previousEnc, err := s.loadOrMintSecrets(cluster, routing.enabled())
	if err != nil {
		return nil, err
	}

	// Ensure each member has a cert under the cluster CA before we seal and
	// push.
	for _, m := range members {
		if err := pki.EnsureMember(m.PatroniName, hosts[m.NodeID]); err != nil {
			return nil, fmt.Errorf("member %q: %w", m.PatroniName, err)
		}
	}

	if err := s.sealSecrets(ctx, cluster.ID, previousEnc, envelope, pki, patroniSecrets, keepalivedSecrets); err != nil {
		return nil, err
	}

	result := &BootstrapResult{ClusterID: cluster.ID}
	for i, m := range pushOrder {
		res := MemberBootstrapResult{NodeID: m.NodeID, PatroniName: m.PatroniName}
		isPrimary := m.NodeID == primary.NodeID
		res.IsPrimary = isPrimary
		member, ok := pki.Members[m.PatroniName]
		if !ok {
			res.Error = "missing minted certificate"
			result.Members = append(result.Members, res)
			continue
		}
		req := &agentv1.BootstrapClusterRequest{
			ClusterId: cluster.ID.String(),
			Etcd: &agentv1.EtcdBootstrapSpec{
				MemberName:     m.PatroniName,
				AdvertiseHost:  hosts[m.NodeID],
				PeerPort:       etcdPeerPort,
				ClientPort:     etcdClientPort,
				InitialCluster: initialCluster,
				ClusterToken:   pki.ClusterToken,
				Version:        s.etcdVersion,
				Tls: &agentv1.EtcdTLS{
					CaCert:     pki.CACertPEM,
					ServerCert: member.ServerCertPEM,
					ServerKey:  member.ServerKeyPEM,
					ClientCert: pki.ClientCertPEM,
					ClientKey:  pki.ClientKeyPEM,
				},
			},
		}
		// F3: every member runs Patroni. The primary carries the bootstrap
		// section (initdb + DCS tuning); replicas omit it and join the leader
		// via Patroni's pg_basebackup. All reuse the same sealed secrets +
		// etcd client TLS.
		req.Patroni = patroniSpec(cluster, m, hosts[m.NodeID], etcdEndpoints,
			pki, patroniSecrets, pgVersion, patroniVersion, isPrimary, watchdog)
		// F4: when a VIP interface is configured, every member also runs the
		// HAProxy router + keepalived VRRP for the floating write/read VIP.
		if routing.enabled() {
			req.Haproxy = haproxySpec(cluster, routing, haproxyBackends)
			req.Keepalived = keepalivedSpec(cluster, routing, keepalivedSecrets, keepalivedPriorityBase-i*keepalivedPriorityStep)
		}
		resp, err := s.pushMember(ctx, m.NodeID, req)
		if err != nil {
			s.logger.Error("cluster bootstrap: member push failed",
				"cluster_id", cluster.ID, "member", m.PatroniName, "error", err)
			res.Error = err.Error()
			result.Members = append(result.Members, res)
			continue
		}
		res.Phase = resp.GetPhase()
		res.EtcdHealthy = resp.GetEtcdHealthy()
		res.PatroniRunning = resp.GetPatroniRunning()
		res.PatroniRole = resp.GetPatroniRole()
		res.HAProxyRunning = resp.GetHaproxyRunning()
		res.VIPActive = resp.GetVipActive()
		result.Members = append(result.Members, res)
	}
	return result, nil
}

// primaryMember resolves the bootstrap primary: a single-member cluster's lone
// member, otherwise the one member registered with role 'leader'.
func primaryMember(members []models.DbClusterMember) (*models.DbClusterMember, error) {
	if len(members) == 1 {
		return &members[0], nil
	}
	var leaders []models.DbClusterMember
	for i := range members {
		if strings.EqualFold(strings.TrimSpace(members[i].Role), models.DbClusterMemberRoleLeader) {
			leaders = append(leaders, members[i])
		}
	}
	if len(leaders) != 1 {
		return nil, fmt.Errorf("%w: designate exactly one member with role 'leader' (found %d)", ErrNoPrimary, len(leaders))
	}
	return &leaders[0], nil
}

func bootstrapPushOrder(members []models.DbClusterMember, primaryID uuid.UUID) []models.DbClusterMember {
	ordered := make([]models.DbClusterMember, 0, len(members))
	for _, m := range members {
		if m.NodeID == primaryID {
			ordered = append(ordered, m)
			break
		}
	}
	for _, m := range members {
		if m.NodeID != primaryID {
			ordered = append(ordered, m)
		}
	}
	return ordered
}

// clusterVersions reads the pinned PostgreSQL + Patroni versions from the
// cluster config JSONB, falling back to the built-in defaults.
func clusterVersions(cluster *models.DbCluster) (pgVersion, patroniVersion string) {
	pgVersion, patroniVersion = defaultPostgresVersion, defaultPatroniVersion
	if len(cluster.Config) == 0 {
		return pgVersion, patroniVersion
	}
	var cfg struct {
		PostgresVersion string `json:"postgres_version"`
		PatroniVersion  string `json:"patroni_version"`
	}
	if err := json.Unmarshal(cluster.Config, &cfg); err == nil {
		if strings.TrimSpace(cfg.PostgresVersion) != "" {
			pgVersion = strings.TrimSpace(cfg.PostgresVersion)
		}
		if strings.TrimSpace(cfg.PatroniVersion) != "" {
			patroniVersion = strings.TrimSpace(cfg.PatroniVersion)
		}
	}
	return pgVersion, patroniVersion
}

func patroniSpec(
	cluster *models.DbCluster,
	member models.DbClusterMember,
	host string,
	etcdEndpoints []string,
	pki *dbclusterboot.EtcdPKI,
	secrets *dbclusterboot.PatroniSecrets,
	pgVersion, patroniVersion string,
	bootstrapPrimary bool,
	watchdogMode string,
) *agentv1.PatroniBootstrapSpec {
	return &agentv1.PatroniBootstrapSpec{
		Scope:            cluster.ID.String(),
		MemberName:       member.PatroniName,
		AdvertiseHost:    host,
		RestPort:         patroniRestPort,
		PostgresPort:     patroniPGPort,
		EtcdEndpoints:    etcdEndpoints,
		PatroniVersion:   patroniVersion,
		PostgresVersion:  pgVersion,
		BootstrapPrimary: bootstrapPrimary,
		SyncMode:         cluster.SyncMode,
		WatchdogMode:     watchdogMode,
		Secrets: &agentv1.PatroniSecrets{
			SuperuserPassword:   secrets.SuperuserPassword,
			ReplicationUsername: secrets.ReplicationUsername,
			ReplicationPassword: secrets.ReplicationPassword,
			RestUsername:        secrets.RestUsername,
			RestPassword:        secrets.RestPassword,
		},
		EtcdTls: &agentv1.PatroniEtcdTLS{
			CaCert:     pki.CACertPEM,
			ClientCert: pki.ClientCertPEM,
			ClientKey:  pki.ClientKeyPEM,
		},
	}
}

// watchdogModeForMembers returns the Patroni watchdog mode: a multi-node
// cluster fences with watchdog.mode=required (section 7); a single-node dev
// cluster has no failover to fence and stays automatic.
func watchdogModeForMembers(members []models.DbClusterMember) string {
	if len(members) <= 1 {
		return "automatic"
	}
	return "required"
}

// routingConfig is the F4 VIP-routing desired-state read from cluster.Config.
type routingConfig struct {
	vipInterface      string
	virtualRouterID   int
	haproxyVersion    string
	keepalivedVersion string
}

// enabled reports whether the operator configured a VIP interface — the one
// piece (the NIC name) the agent cannot infer. Without it, F4 routing is left
// off and the cluster bootstraps its etcd + Patroni core unchanged.
func (r routingConfig) enabled() bool { return r.vipInterface != "" }

// resolveVRID returns the configured VRRP router id, or a stable value derived
// from the cluster id when unset, so re-triggers keep the same VRID.
func (r routingConfig) resolveVRID(cluster *models.DbCluster) int {
	if r.virtualRouterID >= 1 && r.virtualRouterID <= 255 {
		return r.virtualRouterID
	}
	return int(cluster.ID[0])%255 + 1
}

func clusterRoutingConfig(cluster *models.DbCluster) routingConfig {
	rc := routingConfig{}
	if len(cluster.Config) == 0 {
		return rc
	}
	var cfg struct {
		VIPInterface      string `json:"vip_interface"`
		VirtualRouterID   int    `json:"virtual_router_id"`
		HAProxyVersion    string `json:"haproxy_version"`
		KeepalivedVersion string `json:"keepalived_version"`
	}
	if err := json.Unmarshal(cluster.Config, &cfg); err == nil {
		rc.vipInterface = cfg.VIPInterface
		rc.virtualRouterID = cfg.VirtualRouterID
		rc.haproxyVersion = cfg.HAProxyVersion
		rc.keepalivedVersion = cfg.KeepalivedVersion
	}
	return rc
}

func validateRoutingConfig(cluster *models.DbCluster, routing routingConfig, backends []*agentv1.HAProxyBackend, memberCount int) error {
	if !routing.enabled() {
		return nil
	}
	switch {
	case !validRoutingVIP(cluster.EndpointHost):
		return fmt.Errorf("%w: endpoint_host must be a literal VIP address when vip_interface is configured", ErrClusterNotBootstrappable)
	case !validRoutingInterface(routing.vipInterface):
		return fmt.Errorf("%w: vip_interface is invalid", ErrClusterNotBootstrappable)
	case routing.virtualRouterID != 0 && (routing.virtualRouterID < 1 || routing.virtualRouterID > 255):
		return fmt.Errorf("%w: virtual_router_id must be 1-255", ErrClusterNotBootstrappable)
	case routing.haproxyVersion != "" && !validRoutingPackageVersion(routing.haproxyVersion):
		return fmt.Errorf("%w: haproxy_version is invalid", ErrClusterNotBootstrappable)
	case routing.keepalivedVersion != "" && !validRoutingPackageVersion(routing.keepalivedVersion):
		return fmt.Errorf("%w: keepalived_version is invalid", ErrClusterNotBootstrappable)
	case memberCount > keepalivedMaxPriority:
		return fmt.Errorf("%w: keepalived supports at most %d distinct VRRP member priorities", ErrClusterNotBootstrappable, keepalivedMaxPriority)
	}
	writePort, readPort := resolveWritePort(cluster), resolveReadPort(cluster)
	switch {
	case !validRoutingPort(writePort):
		return fmt.Errorf("%w: write_port is invalid", ErrClusterNotBootstrappable)
	case !validRoutingPort(readPort):
		return fmt.Errorf("%w: read_port is invalid", ErrClusterNotBootstrappable)
	case writePort == readPort:
		return fmt.Errorf("%w: write_port and read_port must differ for HAProxy routing", ErrClusterNotBootstrappable)
	case len(backends) == 0:
		return fmt.Errorf("%w: routing requires at least one backend", ErrClusterNotBootstrappable)
	}
	seen := make(map[string]struct{}, len(backends))
	for _, b := range backends {
		name := b.GetName()
		switch {
		case !validRoutingName(name):
			return fmt.Errorf("%w: backend name %q is invalid", ErrClusterNotBootstrappable, name)
		case !validRoutingAdvertiseHost(b.GetHost()):
			return fmt.Errorf("%w: backend %q host is invalid", ErrClusterNotBootstrappable, name)
		case !validRoutingPort(int(b.GetPostgresPort())):
			return fmt.Errorf("%w: backend %q postgres_port is invalid", ErrClusterNotBootstrappable, name)
		case !validRoutingPort(int(b.GetPatroniRestPort())):
			return fmt.Errorf("%w: backend %q patroni_rest_port is invalid", ErrClusterNotBootstrappable, name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("%w: duplicate backend name %q", ErrClusterNotBootstrappable, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

func validRoutingVIP(value string) bool {
	if strings.TrimSpace(value) != value {
		return false
	}
	_, err := netip.ParseAddr(value)
	return err == nil
}

func validRoutingScalar(value string, maxLen int) bool {
	if value == "" || len(value) > maxLen || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validRoutingPackageVersion(value string) bool {
	if !validRoutingScalar(value, 128) {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == ':' || r == '~' || r == '+' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func validRoutingName(name string) bool {
	if name == "" || len(name) > 128 || name == "." || name == ".." {
		return false
	}
	for i, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			continue
		}
		if i > 0 && (r == '-' || r == '_' || r == '.') {
			continue
		}
		return false
	}
	return true
}

func validRoutingAdvertiseHost(host string) bool {
	if host == "" || len(host) > 255 || strings.TrimSpace(host) != host {
		return false
	}
	for _, r := range host {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '/', '\\', ',', '?', '#', '[', ']', '@':
			return false
		}
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if strings.Contains(host, ":") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func validRoutingInterface(name string) bool {
	if name == "" || len(name) > 64 || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-' || r == ':':
		default:
			return false
		}
	}
	return true
}

func validRoutingPort(port int) bool {
	return port > 0 && port <= 65535
}

func haproxyBackendsFor(members []models.DbClusterMember, hosts map[uuid.UUID]string) []*agentv1.HAProxyBackend {
	backends := make([]*agentv1.HAProxyBackend, 0, len(members))
	for _, m := range members {
		backends = append(backends, &agentv1.HAProxyBackend{
			Name:            m.PatroniName,
			Host:            hosts[m.NodeID],
			PostgresPort:    patroniPGPort,
			PatroniRestPort: patroniRestPort,
		})
	}
	return backends
}

func haproxySpec(cluster *models.DbCluster, routing routingConfig, backends []*agentv1.HAProxyBackend) *agentv1.HAProxyBootstrapSpec {
	return &agentv1.HAProxyBootstrapSpec{
		Version:   routing.haproxyVersion,
		WritePort: clampInt32(resolveWritePort(cluster)),
		ReadPort:  clampInt32(resolveReadPort(cluster)),
		Backends:  backends,
	}
}

func keepalivedSpec(cluster *models.DbCluster, routing routingConfig, secrets *dbclusterboot.KeepalivedSecrets, priority int) *agentv1.KeepalivedBootstrapSpec {
	if priority < 1 {
		priority = 1
	}
	return &agentv1.KeepalivedBootstrapSpec{
		Version:         routing.keepalivedVersion,
		Vip:             cluster.EndpointHost,
		Interface:       routing.vipInterface,
		VirtualRouterId: clampInt32(routing.resolveVRID(cluster)),
		Priority:        clampInt32(priority),
		AuthPass:        secrets.AuthPass,
		CheckPort:       clampInt32(resolveWritePort(cluster)),
	}
}

// clampInt32 narrows a small bounded int (ports, VRRP id/priority) to the proto
// int32, clamping defensively so the conversion can never overflow.
func clampInt32(v int) int32 {
	if v < 0 {
		return 0
	}
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(v) // #nosec G115 -- clamped to [0, math.MaxInt32] above
}

func resolveWritePort(cluster *models.DbCluster) int {
	if cluster.WritePort > 0 {
		return cluster.WritePort
	}
	return defaultWritePort
}

func resolveReadPort(cluster *models.DbCluster) int {
	if cluster.ReadPort > 0 {
		return cluster.ReadPort
	}
	return defaultReadPort
}

func (s *DbClusterBootstrapService) pushMember(ctx context.Context, nodeID uuid.UUID, req *agentv1.BootstrapClusterRequest) (*agentv1.BootstrapClusterResponse, error) {
	if s.pushTimeout <= 0 {
		return s.pusher.PushEtcdBootstrap(ctx, nodeID, req)
	}
	pctx, cancel := context.WithTimeout(ctx, s.pushTimeout)
	defer cancel()
	return s.pusher.PushEtcdBootstrap(pctx, nodeID, req)
}

// loadOrMintSecrets reads the sealed secret envelope, minting any missing
// piece (etcd PKI for F1, Patroni credentials for F2, and optionally the F4
// keepalived auth pass) without disturbing the others. previousEnc is the
// ciphertext the seal must compare-and-swap against.
func (s *DbClusterBootstrapService) loadOrMintSecrets(cluster *models.DbCluster, includeKeepalived bool) (*dbclusterboot.EtcdPKI, *dbclusterboot.PatroniSecrets, *dbclusterboot.KeepalivedSecrets, map[string]json.RawMessage, []byte, error) {
	previousEnc := cloneBytes(cluster.CredentialsEnc)
	envelope := map[string]json.RawMessage{}
	if len(cluster.CredentialsEnc) > 0 {
		plain, err := s.keyring.Decrypt(cluster.CredentialsEnc)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("decrypt cluster secrets: %w", err)
		}
		if err := json.Unmarshal(plain, &envelope); err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("decode cluster secrets: %w", err)
		}
	}

	pki, err := loadOrMintEtcd(envelope, s.newPKI)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	patroni, err := loadOrMintPatroni(envelope, s.newPatroni)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	var keepalived *dbclusterboot.KeepalivedSecrets
	if includeKeepalived {
		keepalived, err = loadOrMintKeepalived(envelope, s.newKeepalived)
		if err != nil {
			return nil, nil, nil, nil, nil, err
		}
	}
	return pki, patroni, keepalived, envelope, previousEnc, nil
}

// loadOrMintKeepalived reuses a sealed VRRP auth pass when present (so the VIP
// secret stays stable across re-triggers) and mints one otherwise.
func loadOrMintKeepalived(envelope map[string]json.RawMessage, mint func() (*dbclusterboot.KeepalivedSecrets, error)) (*dbclusterboot.KeepalivedSecrets, error) {
	if raw, ok := envelope["keepalived"]; ok && secretEnvelopeValuePresent(raw) {
		var secrets dbclusterboot.KeepalivedSecrets
		if err := json.Unmarshal(raw, &secrets); err != nil {
			return nil, fmt.Errorf("decode keepalived secrets: %w", err)
		}
		if validKeepalivedAuthPass(secrets.AuthPass) {
			return &secrets, nil
		}
	}
	secrets, err := mint()
	if err != nil {
		return nil, fmt.Errorf("mint keepalived secrets: %w", err)
	}
	if !validKeepalivedAuthPass(secrets.AuthPass) {
		return nil, fmt.Errorf("mint keepalived secrets: minted auth pass is invalid")
	}
	return secrets, nil
}

func validKeepalivedAuthPass(value string) bool {
	if value == "" || len(value) > 8 || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '{', '}', '"', '\'', '#', '\\':
			return false
		}
	}
	return true
}

func loadOrMintEtcd(envelope map[string]json.RawMessage, mint func() (*dbclusterboot.EtcdPKI, error)) (*dbclusterboot.EtcdPKI, error) {
	if raw, ok := envelope["etcd"]; ok && secretEnvelopeValuePresent(raw) {
		var pki dbclusterboot.EtcdPKI
		if err := json.Unmarshal(raw, &pki); err != nil {
			return nil, fmt.Errorf("decode etcd secrets: %w", err)
		}
		if pki.Members == nil {
			pki.Members = map[string]dbclusterboot.MemberPKI{}
		}
		return &pki, nil
	}
	pki, err := mint()
	if err != nil {
		return nil, fmt.Errorf("mint etcd PKI: %w", err)
	}
	return pki, nil
}

func loadOrMintPatroni(envelope map[string]json.RawMessage, mint func() (*dbclusterboot.PatroniSecrets, error)) (*dbclusterboot.PatroniSecrets, error) {
	if raw, ok := envelope["patroni"]; ok && secretEnvelopeValuePresent(raw) {
		var secrets dbclusterboot.PatroniSecrets
		if err := json.Unmarshal(raw, &secrets); err != nil {
			return nil, fmt.Errorf("decode patroni secrets: %w", err)
		}
		if patroniSecretsComplete(&secrets) {
			return &secrets, nil
		}
		fallback, err := mint()
		if err != nil {
			return nil, fmt.Errorf("complete patroni secrets: %w", err)
		}
		completed, err := completePatroniSecrets(&secrets, fallback)
		if err != nil {
			return nil, fmt.Errorf("complete patroni secrets: %w", err)
		}
		return completed, nil
	}
	secrets, err := mint()
	if err != nil {
		return nil, fmt.Errorf("mint patroni secrets: %w", err)
	}
	if err := validatePatroniSecrets(secrets); err != nil {
		return nil, fmt.Errorf("mint patroni secrets: %w", err)
	}
	return secrets, nil
}

func secretEnvelopeValuePresent(raw json.RawMessage) bool {
	return len(raw) > 0 && strings.TrimSpace(string(raw)) != "null"
}

func patroniSecretsComplete(secrets *dbclusterboot.PatroniSecrets) bool {
	return validatePatroniSecrets(secrets) == nil
}

func completePatroniSecrets(existing, fallback *dbclusterboot.PatroniSecrets) (*dbclusterboot.PatroniSecrets, error) {
	if err := validatePatroniSecrets(fallback); err != nil {
		return nil, err
	}
	out := *existing
	if out.SuperuserPassword == "" {
		out.SuperuserPassword = fallback.SuperuserPassword
	}
	if out.ReplicationUsername == "" {
		out.ReplicationUsername = fallback.ReplicationUsername
	}
	if out.ReplicationPassword == "" {
		out.ReplicationPassword = fallback.ReplicationPassword
	}
	if out.RestUsername == "" {
		out.RestUsername = fallback.RestUsername
	}
	if out.RestPassword == "" {
		out.RestPassword = fallback.RestPassword
	}
	if err := validatePatroniSecrets(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func validatePatroniSecrets(secrets *dbclusterboot.PatroniSecrets) error {
	switch {
	case secrets == nil:
		return fmt.Errorf("patroni secrets are missing")
	case !validPatroniSecret(secrets.SuperuserPassword):
		return fmt.Errorf("patroni superuser password is missing")
	case secrets.ReplicationUsername != "replicator":
		return fmt.Errorf("patroni replication username is invalid")
	case !validPatroniSecret(secrets.ReplicationPassword):
		return fmt.Errorf("patroni replication password is missing")
	case secrets.RestUsername != "patroni":
		return fmt.Errorf("patroni rest username is invalid")
	case !validPatroniSecret(secrets.RestPassword):
		return fmt.Errorf("patroni rest password is missing")
	default:
		return nil
	}
}

func validPatroniSecret(value string) bool {
	if value == "" || len(value) > 4096 || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// sealSecrets re-seals the managed secrets into the envelope (preserving any
// other keys) and persists it with an optimistic compare-and-swap so a
// concurrent bootstrap cannot clobber freshly minted material.
func (s *DbClusterBootstrapService) sealSecrets(ctx context.Context, clusterID uuid.UUID, previousEnc []byte, envelope map[string]json.RawMessage, pki *dbclusterboot.EtcdPKI, patroni *dbclusterboot.PatroniSecrets, keepalived *dbclusterboot.KeepalivedSecrets) error {
	etcdRaw, err := json.Marshal(pki) // #nosec G117 -- marshaled only into the encrypted cluster secret envelope
	if err != nil {
		return fmt.Errorf("encode etcd secrets: %w", err)
	}
	patroniRaw, err := json.Marshal(patroni) // #nosec G117 -- marshaled only into the encrypted cluster secret envelope
	if err != nil {
		return fmt.Errorf("encode patroni secrets: %w", err)
	}
	nextEnvelope := make(map[string]json.RawMessage, len(envelope)+3)
	for k, v := range envelope {
		nextEnvelope[k] = cloneBytes(v)
	}
	nextEnvelope["etcd"] = etcdRaw
	nextEnvelope["patroni"] = patroniRaw
	if keepalived != nil {
		keepalivedRaw, err := json.Marshal(keepalived) // #nosec G117 -- marshaled only into the encrypted cluster secret envelope
		if err != nil {
			return fmt.Errorf("encode keepalived secrets: %w", err)
		}
		nextEnvelope["keepalived"] = keepalivedRaw
	}
	plain, err := json.Marshal(nextEnvelope)
	if err != nil {
		return fmt.Errorf("encode cluster secrets: %w", err)
	}
	sealed, err := s.keyring.Encrypt(plain)
	if err != nil {
		return fmt.Errorf("seal cluster secrets: %w", err)
	}
	updated, err := s.clusters.UpdateCredentialsEncIfUnchanged(ctx, clusterID, previousEnc, sealed)
	if err != nil {
		return fmt.Errorf("persist sealed cluster secrets: %w", err)
	}
	if !updated {
		return errClusterSecretsChanged
	}
	return nil
}

func cloneBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte(nil), b...)
}

// hostFromRestURL extracts the cluster-network host from a member's Patroni
// REST URL, which the etcd peer/client URLs and serving cert are built on.
func hostFromRestURL(restURL string) (string, error) {
	u, err := url.Parse(restURL)
	if err != nil {
		return "", fmt.Errorf("parse rest_url: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("rest_url %q has no host", restURL)
	}
	return host, nil
}

func etcdURL(host string, port int) string {
	return "https://" + net.JoinHostPort(host, strconv.Itoa(port))
}
