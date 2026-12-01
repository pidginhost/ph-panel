package service

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/dbclusterboot"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// fakeBootstrapRepo is an in-memory clusterBootstrapRepo.
type fakeBootstrapRepo struct {
	cluster     *models.DbCluster
	members     []models.DbClusterMember
	updatedEnc  []byte
	updateCalls int
	findErr     error
	conflictEnc []byte
}

func (f *fakeBootstrapRepo) FindByID(_ context.Context, _ uuid.UUID) (*models.DbCluster, error) {
	return f.cluster, f.findErr
}

func (f *fakeBootstrapRepo) ListMembers(_ context.Context, _ uuid.UUID) ([]models.DbClusterMember, error) {
	return f.members, nil
}

func (f *fakeBootstrapRepo) UpdateCredentialsEnc(_ context.Context, _ uuid.UUID, enc []byte) error {
	f.updateCalls++
	f.updatedEnc = enc
	// Reflect the write back onto the cluster so a re-read sees the bundle.
	if f.cluster != nil {
		f.cluster.CredentialsEnc = enc
	}
	return nil
}

func (f *fakeBootstrapRepo) UpdateCredentialsEncIfUnchanged(_ context.Context, _ uuid.UUID, previousEnc, enc []byte) (bool, error) {
	f.updateCalls++
	if f.conflictEnc != nil {
		f.updatedEnc = f.conflictEnc
		if f.cluster != nil {
			f.cluster.CredentialsEnc = f.conflictEnc
		}
		f.conflictEnc = nil
		return false, nil
	}
	var current []byte
	if f.cluster != nil {
		current = f.cluster.CredentialsEnc
	}
	if !bytes.Equal(current, previousEnc) {
		return false, nil
	}
	f.updatedEnc = enc
	// Reflect the write back onto the cluster so a re-read sees the bundle.
	if f.cluster != nil {
		f.cluster.CredentialsEnc = enc
	}
	return true, nil
}

// plainSealer is a no-op sealer: it round-trips bytes so tests can inspect the
// "sealed" bundle. It mirrors the Keyring interface the service depends on.
type plainSealer struct{ configured bool }

func (p plainSealer) Configured() bool                 { return p.configured }
func (p plainSealer) Encrypt(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }
func (p plainSealer) Decrypt(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

type capturedPush struct {
	nodeID uuid.UUID
	req    *agentv1.BootstrapClusterRequest
}

type fakePusher struct {
	pushes  []capturedPush
	respFor func(nodeID uuid.UUID) (*agentv1.BootstrapClusterResponse, error)
}

func (f *fakePusher) PushEtcdBootstrap(_ context.Context, nodeID uuid.UUID, req *agentv1.BootstrapClusterRequest) (*agentv1.BootstrapClusterResponse, error) {
	f.pushes = append(f.pushes, capturedPush{nodeID: nodeID, req: req})
	if f.respFor != nil {
		return f.respFor(nodeID)
	}
	resp := &agentv1.BootstrapClusterResponse{Phase: "done", EtcdHealthy: true, MemberName: req.GetEtcd().GetMemberName()}
	if p := req.GetPatroni(); p != nil {
		resp.PatroniRunning = true
		if p.GetBootstrapPrimary() {
			resp.PatroniRole = "leader"
		} else {
			resp.PatroniRole = "replica"
		}
	}
	if req.GetHaproxy() != nil {
		resp.HaproxyRunning = true
	}
	if req.GetKeepalived() != nil {
		resp.VipActive = req.GetKeepalived().GetPriority() == keepalivedPriorityBase // only the first (primary) push
	}
	return resp, nil
}

func threeMembers() []models.DbClusterMember {
	return []models.DbClusterMember{
		{NodeID: uuid.New(), PatroniName: "m1", RestURL: "http://10.0.0.1:8008", Role: models.DbClusterMemberRoleLeader},
		{NodeID: uuid.New(), PatroniName: "m2", RestURL: "http://10.0.0.2:8008", Role: models.DbClusterMemberRoleReplica},
		{NodeID: uuid.New(), PatroniName: "m3", RestURL: "http://10.0.0.3:8008", Role: models.DbClusterMemberRoleReplica},
	}
}

func decodeEtcd(t *testing.T, sealed []byte) *dbclusterboot.EtcdPKI {
	t.Helper()
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(sealed, &envelope))
	raw, ok := envelope["etcd"]
	require.True(t, ok, "sealed envelope must carry etcd secrets")
	var pki dbclusterboot.EtcdPKI
	require.NoError(t, json.Unmarshal(raw, &pki))
	return &pki
}

func activeCluster() *models.DbCluster {
	return &models.DbCluster{
		ID:     uuid.New(),
		Engine: models.DbClusterEnginePostgreSQL,
		Status: models.DbClusterStatusActive,
	}
}

func newService(repo *fakeBootstrapRepo, pusher *fakePusher) *DbClusterBootstrapService {
	return NewDbClusterBootstrapService(repo, plainSealer{configured: true}, pusher, "3.5.16", nil)
}

func TestBootstrap_ThreeMembers_MintsSealsPushes(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	svc := newService(repo, pusher)

	result, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.Len(t, result.Members, 3)
	for _, m := range result.Members {
		assert.Equal(t, "done", m.Phase)
		assert.True(t, m.EtcdHealthy)
		assert.Empty(t, m.Error)
	}

	// Secrets were sealed exactly once and persisted.
	assert.Equal(t, 1, repo.updateCalls)
	require.NotEmpty(t, repo.updatedEnc)
	sealedEtcd := decodeEtcd(t, repo.updatedEnc)
	require.NotNil(t, sealedEtcd)
	assert.Len(t, sealedEtcd.Members, 3)

	// Each member got a faithful spec.
	require.Len(t, pusher.pushes, 3)
	for _, p := range pusher.pushes {
		etcd := p.req.GetEtcd()
		require.NotNil(t, etcd)
		assert.Equal(t, repo.cluster.ID.String(), p.req.GetClusterId())
		assert.Len(t, etcd.GetInitialCluster(), 3)
		assert.Equal(t, sealedEtcd.ClusterToken, etcd.GetClusterToken())
		assert.Equal(t, "3.5.16", etcd.GetVersion())
		assert.Equal(t, int32(2380), etcd.GetPeerPort())
		assert.NotEmpty(t, etcd.GetTls().GetCaCert())
		assert.NotEmpty(t, etcd.GetTls().GetServerKey())
		// Server cert must be the one minted for this member.
		assert.Equal(t, sealedEtcd.Members[etcd.GetMemberName()].ServerCertPEM, etcd.GetTls().GetServerCert())
		// Peer URL is https on the member's rest_url host + etcd peer port.
		var ownPeer string
		for _, peer := range etcd.GetInitialCluster() {
			if peer.GetName() == etcd.GetMemberName() {
				ownPeer = peer.GetPeerUrl()
			}
		}
		assert.Contains(t, ownPeer, ":2380")
		assert.Contains(t, ownPeer, "https://10.0.0.")
	}
}

func TestBootstrap_ReusesExistingPKI(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	svc := newService(repo, pusher)

	// First run mints + seals.
	_, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	firstToken := tokenFromSealed(t, repo.updatedEnc)

	// Force a mint failure: a second run must NOT mint, proving reuse.
	svc.newPKI = func() (*dbclusterboot.EtcdPKI, error) { return nil, errors.New("must not mint") }
	_, err = svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	assert.Equal(t, firstToken, tokenFromSealed(t, repo.updatedEnc), "token must be stable across re-bootstrap")
}

func TestBootstrap_MintsPKIWhenEnvelopeCarriesNullEtcd(t *testing.T) {
	initial := map[string]json.RawMessage{"etcd": json.RawMessage(`null`)}
	initialEnc, err := json.Marshal(initial)
	require.NoError(t, err)
	cluster := activeCluster()
	cluster.CredentialsEnc = initialEnc
	repo := &fakeBootstrapRepo{cluster: cluster, members: threeMembers()}
	pusher := &fakePusher{}

	_, err = newService(repo, pusher).Bootstrap(context.Background(), cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.Len(t, pusher.pushes, 3)

	sealedEtcd := decodeEtcd(t, repo.updatedEnc)
	require.NotEmpty(t, sealedEtcd.CACertPEM)
	require.Len(t, sealedEtcd.Members, 3)
}

func TestBootstrap_PreservesUnmanagedEnvelopeFields(t *testing.T) {
	// haproxy is a future (F4) key this phase does not manage; it must survive
	// a re-seal verbatim. A pre-existing patroni secret must be reused, not
	// re-minted.
	initial := map[string]json.RawMessage{
		"haproxy": json.RawMessage(`{"stats_password":"kept"}`),
		"patroni": json.RawMessage(`{"superuser_password":"existing-super","replication_username":"replicator","replication_password":"existing-repl","rest_username":"patroni","rest_password":"existing-rest"}`),
	}
	initialEnc, err := json.Marshal(initial)
	require.NoError(t, err)
	cluster := activeCluster()
	cluster.CredentialsEnc = initialEnc
	repo := &fakeBootstrapRepo{cluster: cluster, members: threeMembers()}
	pusher := &fakePusher{}

	svc := newService(repo, pusher)
	svc.newPatroni = func() (*dbclusterboot.PatroniSecrets, error) { return nil, errors.New("must not mint patroni") }
	_, err = svc.Bootstrap(context.Background(), cluster.ID, BootstrapOptions{})
	require.NoError(t, err)

	var sealed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(repo.updatedEnc, &sealed))
	require.JSONEq(t, `{"stats_password":"kept"}`, string(sealed["haproxy"]))
	require.NotEmpty(t, sealed["etcd"])

	// The pre-existing Patroni superuser password is reused and pushed to the primary.
	primaryPush := primaryPatroniPush(t, pusher)
	assert.Equal(t, "existing-super", primaryPush.GetPatroni().GetSecrets().GetSuperuserPassword())
}

func TestBootstrap_CompletesPartialPatroniEnvelope(t *testing.T) {
	initial := map[string]json.RawMessage{
		"patroni": json.RawMessage(`{"replication_password":"existing-repl"}`),
	}
	initialEnc, err := json.Marshal(initial)
	require.NoError(t, err)
	cluster := activeCluster()
	cluster.CredentialsEnc = initialEnc
	repo := &fakeBootstrapRepo{cluster: cluster, members: threeMembers()}
	pusher := &fakePusher{}
	svc := newService(repo, pusher)
	svc.newPatroni = func() (*dbclusterboot.PatroniSecrets, error) {
		return &dbclusterboot.PatroniSecrets{
			SuperuserPassword:   "minted-super",
			ReplicationUsername: "replicator",
			ReplicationPassword: "minted-repl",
			RestUsername:        "patroni",
			RestPassword:        "minted-rest",
		}, nil
	}

	_, err = svc.Bootstrap(context.Background(), cluster.ID, BootstrapOptions{})
	require.NoError(t, err)

	primaryPush := primaryPatroniPush(t, pusher)
	secrets := primaryPush.GetPatroni().GetSecrets()
	assert.Equal(t, "minted-super", secrets.GetSuperuserPassword())
	assert.Equal(t, "replicator", secrets.GetReplicationUsername())
	assert.Equal(t, "existing-repl", secrets.GetReplicationPassword())
	assert.Equal(t, "patroni", secrets.GetRestUsername())
	assert.Equal(t, "minted-rest", secrets.GetRestPassword())

	var sealed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(repo.updatedEnc, &sealed))
	var sealedPatroni dbclusterboot.PatroniSecrets
	require.NoError(t, json.Unmarshal(sealed["patroni"], &sealedPatroni))
	assert.Equal(t, "existing-repl", sealedPatroni.ReplicationPassword)
	assert.Equal(t, "minted-rest", sealedPatroni.RestPassword)
}

func TestBootstrap_ReloadsPKIWhenConcurrentSealWins(t *testing.T) {
	cluster := activeCluster()
	winnerPKI, err := dbclusterboot.NewEtcdPKI()
	require.NoError(t, err)
	winnerEnc := sealedPKI(t, winnerPKI)
	repo := &fakeBootstrapRepo{
		cluster:     cluster,
		members:     threeMembers(),
		conflictEnc: winnerEnc,
	}
	pusher := &fakePusher{}

	_, err = newService(repo, pusher).Bootstrap(context.Background(), cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.GreaterOrEqual(t, repo.updateCalls, 2)
	require.Len(t, pusher.pushes, 3)
	for _, push := range pusher.pushes {
		assert.Equal(t, winnerPKI.ClusterToken, push.req.GetEtcd().GetClusterToken())
	}
}

func TestBootstrap_PushesPrimaryFirst(t *testing.T) {
	members := threeMembers()
	members[0].Role = models.DbClusterMemberRoleReplica
	members[2].Role = models.DbClusterMemberRoleLeader
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: members}
	pusher := &fakePusher{}

	result, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.Len(t, pusher.pushes, 3)
	assert.Equal(t, members[2].NodeID, pusher.pushes[0].nodeID)
	require.NotNil(t, pusher.pushes[0].req.GetPatroni())
	assert.True(t, pusher.pushes[0].req.GetPatroni().GetBootstrapPrimary(), "primary pushed first as bootstrap primary")
	require.Len(t, result.Members, 3)
	assert.Equal(t, members[2].NodeID, result.Members[0].NodeID)
	assert.True(t, result.Members[0].IsPrimary)
}

func TestBootstrap_AllMembersGetPatroniSpec(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	result, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)

	// F3: every member gets a Patroni spec; exactly one (role='leader' m1) is
	// the bootstrap primary, the rest join as replicas.
	require.Len(t, pusher.pushes, 3)
	var primaryReqs, replicaReqs int
	for _, p := range pusher.pushes {
		pat := p.req.GetPatroni()
		require.NotNil(t, pat, "member %q must get a patroni spec", p.req.GetEtcd().GetMemberName())
		assert.Equal(t, repo.cluster.ID.String(), pat.GetScope())
		assert.Equal(t, "16", pat.GetPostgresVersion())
		assert.Equal(t, "3.3.2", pat.GetPatroniVersion())
		assert.Len(t, pat.GetEtcdEndpoints(), 3)
		assert.Contains(t, pat.GetEtcdEndpoints()[0], ":2379")
		// Secrets + etcd TLS are the same sealed material for every member.
		assert.NotEmpty(t, pat.GetSecrets().GetSuperuserPassword())
		assert.NotEmpty(t, pat.GetSecrets().GetReplicationPassword())
		assert.NotEmpty(t, pat.GetEtcdTls().GetCaCert())
		assert.NotEmpty(t, pat.GetEtcdTls().GetClientKey())
		// F4: a multi-node cluster fences with watchdog.mode=required.
		assert.Equal(t, "required", pat.GetWatchdogMode())
		// No VIP interface configured here, so no F4 routing is attached.
		assert.Nil(t, p.req.GetHaproxy())
		assert.Nil(t, p.req.GetKeepalived())
		if pat.GetBootstrapPrimary() {
			primaryReqs++
			assert.Equal(t, "m1", pat.GetMemberName())
		} else {
			replicaReqs++
		}
	}
	assert.Equal(t, 1, primaryReqs, "exactly one bootstrap primary")
	assert.Equal(t, 2, replicaReqs, "remaining members join as replicas")

	// Per-member result distinguishes the primary (leader) from replicas.
	var primaries int
	for _, m := range result.Members {
		assert.True(t, m.PatroniRunning, "member %q should report patroni running", m.PatroniName)
		if m.IsPrimary {
			primaries++
			assert.Equal(t, "leader", m.PatroniRole)
		} else {
			assert.Equal(t, "replica", m.PatroniRole)
		}
	}
	assert.Equal(t, 1, primaries)
}

// primaryPatroniPush returns the single push carrying a bootstrap-primary
// Patroni spec, failing the test if there is not exactly one.
func primaryPatroniPush(t *testing.T, pusher *fakePusher) *agentv1.BootstrapClusterRequest {
	t.Helper()
	var primary *agentv1.BootstrapClusterRequest
	var count int
	for _, p := range pusher.pushes {
		if p.req.GetPatroni().GetBootstrapPrimary() {
			primary = p.req
			count++
		}
	}
	require.Equal(t, 1, count, "exactly one bootstrap-primary push expected")
	return primary
}

func TestBootstrap_NoPrimaryDesignated(t *testing.T) {
	members := threeMembers()
	for i := range members {
		members[i].Role = models.DbClusterMemberRoleReplica
	}
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: members}
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrNoPrimary)
}

func TestBootstrap_MultipleLeadersRejected(t *testing.T) {
	members := threeMembers()
	members[1].Role = models.DbClusterMemberRoleLeader // two leaders
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: members}
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrNoPrimary)
}

func TestBootstrap_SingleNodeIsPrimary(t *testing.T) {
	members := threeMembers()[:1]
	members[0].Role = models.DbClusterMemberRoleReplica // no leader designated
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: members}
	pusher := &fakePusher{}
	result, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{AllowSingleNode: true})
	require.NoError(t, err)
	require.Len(t, result.Members, 1)
	assert.True(t, result.Members[0].IsPrimary)
	require.Len(t, pusher.pushes, 1)
	assert.NotNil(t, pusher.pushes[0].req.GetPatroni())
}

func TestBootstrap_ClusterVersionsFromConfig(t *testing.T) {
	c := activeCluster()
	c.Config = json.RawMessage(`{"postgres_version":"15","patroni_version":"3.2.1"}`)
	repo := &fakeBootstrapRepo{cluster: c, members: threeMembers()}
	pusher := &fakePusher{}
	_, err := newService(repo, pusher).Bootstrap(context.Background(), c.ID, BootstrapOptions{})
	require.NoError(t, err)
	for _, p := range pusher.pushes {
		if p.req.GetPatroni() != nil {
			assert.Equal(t, "15", p.req.GetPatroni().GetPostgresVersion())
			assert.Equal(t, "3.2.1", p.req.GetPatroni().GetPatroniVersion())
		}
	}
}

func routingCluster() *models.DbCluster {
	c := activeCluster()
	c.EndpointHost = "10.0.0.100"
	c.WritePort = 5000
	c.ReadPort = 5001
	c.Config = json.RawMessage(`{"vip_interface":"ens18","virtual_router_id":51,"haproxy_version":"2.8.5-1","keepalived_version":"2.2.8-1"}`)
	return c
}

func TestBootstrap_RoutingAttachedWhenVIPInterfaceConfigured(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: routingCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	result, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.Len(t, pusher.pushes, 3)

	priorities := map[int32]struct{}{}
	for _, p := range pusher.pushes {
		h := p.req.GetHaproxy()
		require.NotNil(t, h, "every member gets an haproxy spec")
		assert.Equal(t, "2.8.5-1", h.GetVersion())
		assert.Equal(t, int32(5000), h.GetWritePort())
		assert.Equal(t, int32(5001), h.GetReadPort())
		require.Len(t, h.GetBackends(), 3)
		assert.Equal(t, int32(8008), h.GetBackends()[0].GetPatroniRestPort())
		assert.Equal(t, int32(5432), h.GetBackends()[0].GetPostgresPort())

		k := p.req.GetKeepalived()
		require.NotNil(t, k, "every member gets a keepalived spec")
		assert.Equal(t, "10.0.0.100", k.GetVip())
		assert.Equal(t, "ens18", k.GetInterface())
		assert.Equal(t, int32(51), k.GetVirtualRouterId())
		assert.Equal(t, "2.2.8-1", k.GetVersion())
		assert.NotEmpty(t, k.GetAuthPass())
		assert.LessOrEqual(t, len(k.GetAuthPass()), 8)
		assert.Equal(t, int32(5000), k.GetCheckPort())
		_, dup := priorities[k.GetPriority()]
		assert.False(t, dup, "priorities must be distinct per member")
		priorities[k.GetPriority()] = struct{}{}
	}

	// The primary is pushed first and holds the VIP in the fake; its routing
	// state is surfaced per member.
	assert.True(t, result.Members[0].IsPrimary)
	assert.True(t, result.Members[0].HAProxyRunning)
	assert.True(t, result.Members[0].VIPActive)

	// The VRRP auth pass is sealed under its own envelope key.
	var sealed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(repo.updatedEnc, &sealed))
	require.NotEmpty(t, sealed["keepalived"])
}

func TestBootstrap_NoRoutingWithoutVIPInterface(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	svc := newService(repo, pusher)
	svc.newKeepalived = func() (*dbclusterboot.KeepalivedSecrets, error) {
		return nil, errors.New("must not mint keepalived without routing")
	}

	_, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	for _, p := range pusher.pushes {
		assert.Nil(t, p.req.GetHaproxy())
		assert.Nil(t, p.req.GetKeepalived())
	}

	var sealed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(repo.updatedEnc, &sealed))
	assert.NotContains(t, sealed, "keepalived")
}

func TestBootstrap_RoutingDerivesVRIDWhenUnset(t *testing.T) {
	c := routingCluster()
	c.Config = json.RawMessage(`{"vip_interface":"eth0"}`)
	repo := &fakeBootstrapRepo{cluster: c, members: threeMembers()}
	pusher := &fakePusher{}
	_, err := newService(repo, pusher).Bootstrap(context.Background(), c.ID, BootstrapOptions{})
	require.NoError(t, err)
	vrid := pusher.pushes[0].req.GetKeepalived().GetVirtualRouterId()
	assert.GreaterOrEqual(t, vrid, int32(1))
	assert.LessOrEqual(t, vrid, int32(255))
	for _, p := range pusher.pushes {
		assert.Equal(t, vrid, p.req.GetKeepalived().GetVirtualRouterId(), "VRID stable across members")
		// No version configured -> unpinned (latest distro) install.
		assert.Empty(t, p.req.GetHaproxy().GetVersion())
		assert.Empty(t, p.req.GetKeepalived().GetVersion())
	}
}

func TestBootstrap_RoutingRejectsInvalidConfigBeforeSealOrPush(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(cluster *models.DbCluster, members []models.DbClusterMember)
	}{
		{
			name: "VIP is not an IP address",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.EndpointHost = "db.example.com"
			},
		},
		{
			name: "bad VIP interface",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.Config = json.RawMessage(`{"vip_interface":"eth 0"}`)
			},
		},
		{
			name: "whitespace VIP interface",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.Config = json.RawMessage(`{"vip_interface":" "}`)
			},
		},
		{
			name: "bad virtual router id",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.Config = json.RawMessage(`{"vip_interface":"ens18","virtual_router_id":999}`)
			},
		},
		{
			name: "bad package version",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.Config = json.RawMessage(`{"vip_interface":"ens18","haproxy_version":"2.8$bad"}`)
			},
		},
		{
			name: "padded package version",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.Config = json.RawMessage(`{"vip_interface":"ens18","keepalived_version":" 2.2.8-1 "}`)
			},
		},
		{
			name: "equal write and read ports",
			mutate: func(cluster *models.DbCluster, _ []models.DbClusterMember) {
				cluster.ReadPort = cluster.WritePort
			},
		},
		{
			name: "unsafe backend name",
			mutate: func(_ *models.DbCluster, members []models.DbClusterMember) {
				members[0].PatroniName = "bad name"
			},
		},
		{
			name: "unsafe backend host",
			mutate: func(_ *models.DbCluster, members []models.DbClusterMember) {
				members[1].RestURL = "http://bad_host:8008"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := routingCluster()
			members := threeMembers()
			tt.mutate(cluster, members)
			repo := &fakeBootstrapRepo{cluster: cluster, members: members}
			pusher := &fakePusher{}

			_, err := newService(repo, pusher).Bootstrap(context.Background(), cluster.ID, BootstrapOptions{})
			require.ErrorIs(t, err, ErrClusterNotBootstrappable)
			assert.Zero(t, repo.updateCalls)
			assert.Empty(t, repo.updatedEnc)
			assert.Empty(t, pusher.pushes)
		})
	}
}

func TestBootstrap_RoutingAssignsDistinctPrioritiesForLargeCluster(t *testing.T) {
	members := make([]models.DbClusterMember, 25)
	for i := range members {
		role := models.DbClusterMemberRoleReplica
		if i == 0 {
			role = models.DbClusterMemberRoleLeader
		}
		members[i] = models.DbClusterMember{
			NodeID:      uuid.New(),
			PatroniName: "m" + strconv.Itoa(i+1),
			RestURL:     "http://10.0.1." + strconv.Itoa(i+1) + ":8008",
			Role:        role,
		}
	}
	repo := &fakeBootstrapRepo{cluster: routingCluster(), members: members}
	pusher := &fakePusher{}

	_, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	require.Len(t, pusher.pushes, len(members))

	seen := map[int32]struct{}{}
	for i, p := range pusher.pushes {
		priority := p.req.GetKeepalived().GetPriority()
		assert.Equal(t, int32(keepalivedPriorityBase-i*keepalivedPriorityStep), priority)
		_, dup := seen[priority]
		assert.False(t, dup, "priority %d assigned more than once", priority)
		seen[priority] = struct{}{}
	}
}

func TestBootstrap_RoutingRejectsMoreMembersThanDistinctVRRPPriorities(t *testing.T) {
	members := make([]models.DbClusterMember, keepalivedMaxPriority+1)
	for i := range members {
		role := models.DbClusterMemberRoleReplica
		if i == 0 {
			role = models.DbClusterMemberRoleLeader
		}
		members[i] = models.DbClusterMember{
			NodeID:      uuid.New(),
			PatroniName: "m" + strconv.Itoa(i+1),
			RestURL:     "http://db" + strconv.Itoa(i+1) + ".cluster.local:8008",
			Role:        role,
		}
	}
	repo := &fakeBootstrapRepo{cluster: routingCluster(), members: members}
	pusher := &fakePusher{}

	_, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrClusterNotBootstrappable)
	assert.Zero(t, repo.updateCalls)
	assert.Empty(t, pusher.pushes)
}

func TestBootstrap_KeepalivedSecretReusedAcrossReBootstrap(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: routingCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	svc := newService(repo, pusher)
	_, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	first := pusher.pushes[0].req.GetKeepalived().GetAuthPass()
	require.NotEmpty(t, first)

	// A second run must reuse the sealed auth pass, never re-mint.
	svc.newKeepalived = func() (*dbclusterboot.KeepalivedSecrets, error) {
		return nil, errors.New("must not mint keepalived")
	}
	pusher.pushes = nil
	_, err = svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)
	assert.Equal(t, first, pusher.pushes[0].req.GetKeepalived().GetAuthPass(), "auth pass stable across re-bootstrap")
}

func TestBootstrap_SingleNodeWatchdogStaysAutomatic(t *testing.T) {
	members := threeMembers()[:1]
	members[0].Role = models.DbClusterMemberRoleReplica
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: members}
	pusher := &fakePusher{}
	_, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{AllowSingleNode: true})
	require.NoError(t, err)
	require.Len(t, pusher.pushes, 1)
	assert.Equal(t, "automatic", pusher.pushes[0].req.GetPatroni().GetWatchdogMode())
}

func TestBootstrap_QuorumEnforcement(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()[:2]}
	svc := newService(repo, &fakePusher{})

	_, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrInsufficientQuorum)

	// Single-node override permits one member.
	repo.members = threeMembers()[:1]
	result, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{AllowSingleNode: true})
	require.NoError(t, err)
	assert.Len(t, result.Members, 1)
}

func TestBootstrap_RejectsNonPostgres(t *testing.T) {
	c := activeCluster()
	c.Engine = models.DbClusterEngineMariaDB
	repo := &fakeBootstrapRepo{cluster: c, members: threeMembers()}
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), c.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrClusterNotBootstrappable)
}

func TestBootstrap_RejectsInactive(t *testing.T) {
	c := activeCluster()
	c.Status = models.DbClusterStatusDisabled
	repo := &fakeBootstrapRepo{cluster: c, members: threeMembers()}
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), c.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrClusterNotBootstrappable)
}

func TestBootstrap_NotFound(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: nil}
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), uuid.New(), BootstrapOptions{})
	require.ErrorIs(t, err, ErrClusterNotFound)
}

func TestBootstrap_RequiresSealingKey(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	svc := NewDbClusterBootstrapService(repo, plainSealer{configured: false}, &fakePusher{}, "3.5.16", nil)
	_, err := svc.Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.ErrorIs(t, err, ErrClusterNotBootstrappable)
}

func TestBootstrap_PerMemberPushError_IsReported(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	failNode := repo.members[1].NodeID
	pusher := &fakePusher{respFor: func(nodeID uuid.UUID) (*agentv1.BootstrapClusterResponse, error) {
		if nodeID == failNode {
			return nil, errors.New("dial failed")
		}
		return &agentv1.BootstrapClusterResponse{Phase: "etcd-up"}, nil
	}}
	result, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err) // a failed member does not abort the whole run
	require.Len(t, result.Members, 3)

	var failed *MemberBootstrapResult
	for i := range result.Members {
		if result.Members[i].NodeID == failNode {
			failed = &result.Members[i]
		}
	}
	require.NotNil(t, failed)
	assert.Contains(t, failed.Error, "dial failed")
	// All three members were attempted.
	assert.Len(t, pusher.pushes, 3)
}

func TestBootstrap_RejectsMemberWithoutHost(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	repo.members[0].RestURL = "://bogus"
	_, err := newService(repo, &fakePusher{}).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.Error(t, err)
}

func tokenFromSealed(t *testing.T, sealed []byte) string {
	t.Helper()
	return decodeEtcd(t, sealed).ClusterToken
}

func sealedPKI(t *testing.T, pki *dbclusterboot.EtcdPKI) []byte {
	t.Helper()
	etcdRaw, err := json.Marshal(pki)
	require.NoError(t, err)
	sealed, err := json.Marshal(map[string]json.RawMessage{"etcd": etcdRaw})
	require.NoError(t, err)
	return sealed
}

// Sanity: the minted member cert really verifies against the bundle CA, so the
// agent will accept the relayed material.
func TestBootstrap_MintedCertChainsToCA(t *testing.T) {
	repo := &fakeBootstrapRepo{cluster: activeCluster(), members: threeMembers()}
	pusher := &fakePusher{}
	_, err := newService(repo, pusher).Bootstrap(context.Background(), repo.cluster.ID, BootstrapOptions{})
	require.NoError(t, err)

	etcd := pusher.pushes[0].req.GetEtcd()
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(etcd.GetTls().GetCaCert()))
	block, _ := pem.Decode(etcd.GetTls().GetServerCert())
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	_, err = cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	require.NoError(t, err)
}
