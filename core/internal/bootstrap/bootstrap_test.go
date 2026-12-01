package bootstrap_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/bootstrap"
	"github.com/pidginhost/phpanel/core/internal/ca"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// --- fakes ----------------------------------------------------------------

type fakePKIRepo struct {
	mu    sync.Mutex
	items map[models.PKIMaterialKind]*models.PKIMaterial
}

func newFakePKIRepo() *fakePKIRepo {
	return &fakePKIRepo{items: map[models.PKIMaterialKind]*models.PKIMaterial{}}
}

func (r *fakePKIRepo) Load(_ context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.items[kind]
	if !ok {
		return nil, ca.ErrPKIRepoNotFound
	}
	copied := *m
	return &copied, nil
}

func (r *fakePKIRepo) Save(_ context.Context, m *models.PKIMaterial) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *m
	r.items[m.Kind] = &copied
	return nil
}

func (r *fakePKIRepo) LoadOrInsert(_ context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.items[kind]; ok {
		copied := *m
		return &copied, nil
	}
	fresh, err := generate()
	if err != nil {
		return nil, err
	}
	copied := *fresh
	r.items[kind] = &copied
	return fresh, nil
}

type fakeNodeRepo struct {
	node *models.Node

	markedFP       string
	markedNotAfter time.Time
	markedAt       time.Time
	markCalled     bool
	markErr        error
}

func (r *fakeNodeRepo) FindByID(_ context.Context, _ uuid.UUID) (*models.Node, error) {
	return r.node, nil
}

func (r *fakeNodeRepo) MarkBootstrapped(_ context.Context, _ uuid.UUID, fp string, notAfter, at time.Time) error {
	r.markCalled = true
	r.markedFP = fp
	r.markedNotAfter = notAfter
	r.markedAt = at
	return r.markErr
}

type fakeTokenRepo struct {
	issued     map[uuid.UUID]string
	consumed   map[uuid.UUID]string
	consumeErr error // if set, Consume returns this error regardless of state
}

func newFakeTokenRepo() *fakeTokenRepo {
	return &fakeTokenRepo{
		issued:   map[uuid.UUID]string{},
		consumed: map[uuid.UUID]string{},
	}
}

func (r *fakeTokenRepo) Issue(_ context.Context, nodeID uuid.UUID, plaintext string, ttl time.Duration) (*models.BootstrapToken, error) {
	r.issued[nodeID] = plaintext
	sum := sha256.Sum256([]byte(plaintext))
	return &models.BootstrapToken{
		ID:        uuid.New(),
		NodeID:    nodeID,
		TokenHash: sum[:],
		ExpiresAt: time.Now().Add(ttl),
		CreatedAt: time.Now(),
	}, nil
}

func (r *fakeTokenRepo) Consume(_ context.Context, nodeID uuid.UUID, plaintext string) (*models.BootstrapToken, error) {
	if r.consumeErr != nil {
		return nil, r.consumeErr
	}
	want, ok := r.issued[nodeID]
	if !ok || want != plaintext {
		return nil, errors.New("no matching token")
	}
	if _, already := r.consumed[nodeID]; already {
		return nil, errors.New("already consumed")
	}
	r.consumed[nodeID] = plaintext
	now := time.Now()
	return &models.BootstrapToken{
		ID: uuid.New(), NodeID: nodeID, ConsumedAt: &now,
	}, nil
}

// fakeBootstrapClient implements agentv1.BootstrapServiceClient for tests.
// Initiate and Finalize return whatever the test sets before calling.
type fakeBootstrapClient struct {
	agentv1.BootstrapServiceClient // embeds only to satisfy any future methods

	initiateFn func(context.Context, *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error)
	finalizeFn func(context.Context, *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error)

	initiateReq  *agentv1.BootstrapInitiateRequest
	finalizeReq  *agentv1.BootstrapFinalizeRequest
	initiatePeer *peer.Peer
}

func (c *fakeBootstrapClient) Initiate(ctx context.Context, req *agentv1.BootstrapInitiateRequest, opts ...grpc.CallOption) (*agentv1.BootstrapInitiateResponse, error) {
	c.initiateReq = req
	for _, opt := range opts {
		if p, ok := opt.(grpc.PeerCallOption); ok && c.initiatePeer != nil {
			*p.PeerAddr = *c.initiatePeer
		}
	}
	return c.initiateFn(ctx, req)
}

func (c *fakeBootstrapClient) Finalize(ctx context.Context, req *agentv1.BootstrapFinalizeRequest, _ ...grpc.CallOption) (*agentv1.BootstrapFinalizeResponse, error) {
	c.finalizeReq = req
	return c.finalizeFn(ctx, req)
}

// fakeDialer returns a fixed fakeBootstrapClient and tracks what addr/TLS
// it was handed so tests can assert on the panel-side setup.
type fakeDialer struct {
	client   *fakeBootstrapClient
	seenAddr string
	seenTLS  *tls.Config
}

func (d *fakeDialer) Dial(_ context.Context, addr string, tlsConfig *tls.Config) (agentv1.BootstrapServiceClient, io.Closer, error) {
	d.seenAddr = addr
	d.seenTLS = tlsConfig
	return d.client, io.NopCloser(nil), nil
}

// --- helpers --------------------------------------------------------------

func newCAManager(t *testing.T) *ca.Manager {
	t.Helper()
	m, err := ca.LoadOrGenerate(context.Background(), newFakePKIRepo())
	require.NoError(t, err)
	return m
}

func makeAgentCSR(t *testing.T, cn, hostname string) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: cn},
		DNSNames: []string{hostname},
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, k)
	require.NoError(t, err)
	return der
}

// --- TokenService tests ---------------------------------------------------

func TestTokenService_Issue_ReturnsTokenAndFingerprint(t *testing.T) {
	mgr := newCAManager(t)
	repo := newFakeTokenRepo()
	svc := bootstrap.NewTokenService(repo, mgr)

	nodeID := uuid.New()
	tok, fp, err := svc.Issue(context.Background(), nodeID, 15*time.Minute)
	require.NoError(t, err)
	assert.Len(t, tok, 64, "token is 32 bytes hex-encoded")
	assert.Equal(t, mgr.Fingerprint(), fp)
	assert.Equal(t, tok, repo.issued[nodeID])
}

func TestTokenService_Issue_RejectsZeroTTL(t *testing.T) {
	svc := bootstrap.NewTokenService(newFakeTokenRepo(), newCAManager(t))
	_, _, err := svc.Issue(context.Background(), uuid.New(), 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ttl")
}

// --- Bootstrapper tests ---------------------------------------------------

func TestBootstrapper_HappyPath(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "https://10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "plain", time.Minute)

	csrDER := makeAgentCSR(t, "phpanel-agent", "agent-host.example.com")

	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{
					Csr:      csrDER,
					Hostname: "agent-host.example.com",
					Os:       "linux",
				}, nil
			},
			finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
				return &agentv1.BootstrapFinalizeResponse{}, nil
			},
		},
	}

	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)
	require.NoError(t, b.Bootstrap(context.Background(), nodeID, "plain"))

	// Agent URL stripped of scheme.
	assert.Equal(t, "10.0.0.1:9090", dialer.seenAddr)

	// Finalize carried a PEM cert signed by the CA, the CA PEM, and the node UUID.
	require.NotNil(t, dialer.client.finalizeReq)
	assert.Equal(t, nodeID.String(), dialer.client.finalizeReq.GetAgentId())
	assert.Equal(t, mgr.CertPEM(), dialer.client.finalizeReq.GetCaCert())

	block, _ := pem.Decode(dialer.client.finalizeReq.GetSignedCert())
	require.NotNil(t, block)
	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, nodeID.String(), leaf.Subject.CommonName)

	// Node was marked bootstrapped with the cert's fingerprint + NotAfter.
	assert.True(t, nodes.markCalled)
	sum := sha256.Sum256(leaf.Raw)
	assert.Equal(t, fmt.Sprintf("sha256:%x", sum[:]), nodes.markedFP)
	assert.WithinDuration(t, leaf.NotAfter, nodes.markedNotAfter, time.Second)

	// Token was consumed.
	assert.Equal(t, "plain", tokens.consumed[nodeID])
}

// The agent controls the hostname it reports. A leaf signed by the fleet
// CA must carry the name the operator recorded for the node, or none.
func TestBootstrapper_LeafNamesTheRecordedHostname(t *testing.T) {
	for _, tc := range []struct {
		recorded string
		want     []string
	}{
		{recorded: "node1.example.com", want: []string{"node1.example.com"}},
		{recorded: "b\u00fccher.example", want: []string{"xn--bcher-kva.example"}},
		{recorded: "NODE.B\u00dcCHER.example", want: []string{"node.xn--bcher-kva.example"}},
		{recorded: "xn--bcher-kva.example", want: []string{"xn--bcher-kva.example"}},
		{recorded: "node1", want: []string{"node1"}},
		{recorded: "node1.internal", want: []string{"node1.internal"}},
		{recorded: "", want: nil},
	} {
		t.Run("recorded="+tc.recorded, func(t *testing.T) {
			mgr := newCAManager(t)
			nodeID := uuid.New()
			nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, Hostname: tc.recorded, AgentURL: "https://192.0.2.1:9090"}}
			tokens := newFakeTokenRepo()
			_, _ = tokens.Issue(context.Background(), nodeID, "plain", time.Minute)
			csrDER := makeAgentCSR(t, "phpanel-agent", "panel.example.com")
			dialer := &fakeDialer{client: &fakeBootstrapClient{
				initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
					return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "panel.example.com"}, nil
				},
				finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
					return &agentv1.BootstrapFinalizeResponse{}, nil
				},
			}}

			require.NoError(t, bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer).Bootstrap(context.Background(), nodeID, "plain"))

			block, _ := pem.Decode(dialer.client.finalizeReq.GetSignedCert())
			require.NotNil(t, block)
			leaf, err := x509.ParseCertificate(block.Bytes)
			require.NoError(t, err)
			assert.Equal(t, tc.want, leaf.DNSNames)
			assert.Equal(t, nodeID.String(), leaf.Subject.CommonName)
			assert.Equal(t, tc.recorded, nodes.node.Hostname, "certificate encoding must not rewrite the node record")
			assert.True(t, nodes.markCalled)
			assert.Equal(t, "plain", tokens.consumed[nodeID])
		})
	}
}

func TestBootstrapper_InvalidRecordedHostnameDoesNotFinalize(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{
		ID: nodeID, Hostname: "node\u200d.example", AgentURL: "https://192.0.2.1:9090",
	}}
	tokens := newFakeTokenRepo()
	_, err := tokens.Issue(t.Context(), nodeID, "plain", time.Minute)
	require.NoError(t, err)
	csrDER := makeAgentCSR(t, "phpanel-agent", "panel.example.com")
	client := &fakeBootstrapClient{
		initiateFn: func(context.Context, *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
			return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "panel.example.com"}, nil
		},
		finalizeFn: func(context.Context, *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
			return &agentv1.BootstrapFinalizeResponse{}, nil
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, &fakeDialer{client: client})

	err = b.Bootstrap(t.Context(), nodeID, "plain")
	require.ErrorContains(t, err, "bootstrap: node hostname")
	assert.Nil(t, client.finalizeReq, "invalid IDNA must not fall back to an agent-supplied name")
	assert.False(t, nodes.markCalled)
	assert.Empty(t, tokens.consumed)
}

func TestBootstrapper_NodeNotFound(t *testing.T) {
	mgr := newCAManager(t)
	nodes := &fakeNodeRepo{} // node == nil
	tokens := newFakeTokenRepo()
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, &fakeDialer{client: &fakeBootstrapClient{}})

	err := b.Bootstrap(context.Background(), uuid.New(), "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestBootstrapper_EmptyAgentURL(t *testing.T) {
	mgr := newCAManager(t)
	nodes := &fakeNodeRepo{node: &models.Node{AgentURL: ""}}
	tokens := newFakeTokenRepo()
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, &fakeDialer{client: &fakeBootstrapClient{}})

	err := b.Bootstrap(context.Background(), uuid.New(), "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent_url is empty")
}

func TestBootstrapper_InitiateError(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return nil, errors.New("invalid bootstrap token")
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "initiate")
	assert.False(t, nodes.markCalled, "MarkBootstrapped must not be called when Initiate fails")
	assert.Empty(t, tokens.consumed, "token must remain available for retry when Initiate fails")
}

func TestBootstrapper_EmptyCSRFromAgent(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{}, nil // no CSR
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty CSR")
}

func TestBootstrapper_FinalizeError_NodeNotMarked(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	csrDER := makeAgentCSR(t, "phpanel-agent", "host")
	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "host"}, nil
			},
			finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
				return nil, errors.New("already finalized")
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "finalize")
	assert.False(t, nodes.markCalled)
	assert.Empty(t, tokens.consumed)
}

func TestBootstrapper_ConsumeFailure_StillReturnsNil(t *testing.T) {
	// Rationale: Finalize on the agent has already succeeded, so the node
	// is functionally bootstrapped. MarkBootstrapped persisted the cert
	// metadata. Failing the whole operation because token cleanup flaked
	// would leave operators with a registered agent the panel refuses to
	// talk to; the token expires on its own.
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	tokens.consumeErr = errors.New("db connection reset")
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	csrDER := makeAgentCSR(t, "phpanel-agent", "host")
	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "host"}, nil
			},
			finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
				return &agentv1.BootstrapFinalizeResponse{}, nil
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.NoError(t, err)
	assert.True(t, nodes.markCalled, "node must still be marked bootstrapped")
}

func TestBootstrapper_MarkFailure_ReturnsError(t *testing.T) {
	// If MarkBootstrapped fails, the panel has no record of the cert the
	// agent now holds — the caller cannot safely treat the node as ready.
	// Surface the error; token cleanup is not attempted.
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{
		node:    &models.Node{ID: nodeID, AgentURL: "10.0.0.1:9090"},
		markErr: errors.New("db connection reset"),
	}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	csrDER := makeAgentCSR(t, "phpanel-agent", "host")
	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "host"}, nil
			},
			finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
				return &agentv1.BootstrapFinalizeResponse{}, nil
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "record node state")
	assert.Empty(t, tokens.consumed, "token must not be consumed if MarkBootstrapped failed")
}

func TestBootstrapper_AlreadyFinalized_NodeAlreadyMarked_NoOp(t *testing.T) {
	// Retry after a clean prior success: Initiate returns FailedPrecondition.
	// The peer must still hold the leaf recorded by the panel.
	mgr := newCAManager(t)
	nodeID := uuid.New()
	leaf := signedAgentLeaf(t, mgr, nodeID)
	fp := ca.CertFingerprint(leaf.Raw)
	prior := time.Now().Add(-time.Hour)
	nodes := &fakeNodeRepo{node: &models.Node{
		ID: nodeID, AgentURL: "10.0.0.1:9090",
		BootstrappedAt: &prior, AgentCertFP: &fp,
	}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiatePeer: agentPeer(leaf),
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return nil, status.Error(codes.FailedPrecondition, "already finalized")
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.NoError(t, err, "retry on an already-bootstrapped node must be a no-op")
	assert.False(t, nodes.markCalled)
}

func signedAgentLeaf(t *testing.T, mgr *ca.Manager, nodeID uuid.UUID) *x509.Certificate {
	t.Helper()
	certPEM, err := mgr.SignCSR(makeAgentCSR(t, nodeID.String(), "host"), ca.SignOpts{
		CommonName: nodeID.String(), IsClient: true,
	})
	require.NoError(t, err)
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return leaf
}

func agentPeer(leaf *x509.Certificate) *peer.Peer {
	return &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		// The bootstrap transport skips verification. The retry path must
		// verify this chain before accepting an already-finalized response.
		PeerCertificates: []*x509.Certificate{leaf},
	}}}
}

func TestBootstrapper_AlreadyFinalized_ChecksPresentedLeaf(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	current := signedAgentLeaf(t, mgr, nodeID)
	old := signedAgentLeaf(t, mgr, nodeID)
	wrongNode := signedAgentLeaf(t, mgr, uuid.New())
	foreign := signedAgentLeaf(t, newCAManager(t), nodeID)
	now := time.Now()
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	currentFP, oldFP := ca.CertFingerprint(current.Raw), ca.CertFingerprint(old.Raw)
	wrongNodeFP, foreignFP := ca.CertFingerprint(wrongNode.Raw), ca.CertFingerprint(foreign.Raw)
	for _, tc := range []struct {
		name      string
		peer      *peer.Peer
		fp        *string
		prevUntil *time.Time
		revokedAt *time.Time
		wantOK    bool
	}{
		{"rebootstrap persisted only on agent", agentPeer(current), &oldFP, nil, nil, false},
		{"missing fingerprint", agentPeer(current), nil, nil, nil, false},
		{"missing peer", nil, &currentFP, nil, nil, false},
		{"missing leaf", &peer.Peer{AuthInfo: credentials.TLSInfo{}}, &currentFP, nil, nil, false},
		{"revoked node", agentPeer(current), &currentFP, nil, &past, false},
		{"previous leaf inside overlap", agentPeer(old), &currentFP, &future, nil, true},
		{"previous leaf outside overlap", agentPeer(old), &currentFP, &past, nil, false},
		{"wrong node", agentPeer(wrongNode), &wrongNodeFP, nil, nil, false},
		{"wrong CA", agentPeer(foreign), &foreignFP, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := &fakeNodeRepo{node: &models.Node{
				ID: nodeID, AgentURL: "10.0.0.1:9090", BootstrappedAt: &past,
				AgentCertFP: tc.fp, AgentCertPrevFP: &oldFP,
				AgentCertPrevValidUntil: tc.prevUntil, RevokedAt: tc.revokedAt,
			}}
			tokens := newFakeTokenRepo()
			client := &fakeBootstrapClient{
				initiatePeer: tc.peer,
				initiateFn: func(context.Context, *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
					return nil, status.Error(codes.FailedPrecondition, "already finalized")
				},
			}
			b := bootstrap.NewBootstrapper(nodes, tokens, mgr, &fakeDialer{client: client})
			err := b.Bootstrap(t.Context(), nodeID, "tok")
			if tc.wantOK {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "an old bootstrap timestamp does not prove the agent is trusted")
				assert.Contains(t, err.Error(), "already finalized")
			}
			assert.False(t, nodes.markCalled, "retry must not enroll an untrusted leaf")
			assert.Nil(t, client.finalizeReq)
			assert.Empty(t, tokens.consumed)
		})
	}
}

func TestBootstrapper_AlreadyFinalized_NodeNotMarked_SurfacesSplitBrain(t *testing.T) {
	// Agent thinks it's done but panel has no record — a prior bootstrap
	// committed on the agent but the panel-side write failed. Operators
	// need to know this specifically so they can recover.
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{
		ID: nodeID, AgentURL: "10.0.0.1:9090",
		BootstrappedAt: nil, // never marked
	}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return nil, status.Error(codes.FailedPrecondition, "already finalized")
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)

	err := b.Bootstrap(context.Background(), nodeID, "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already finalized but panel has no record")
}

func TestBootstrapper_PanelCertInTLSConfig(t *testing.T) {
	mgr := newCAManager(t)
	nodeID := uuid.New()
	nodes := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentURL: "grpc://10.0.0.1:9090"}}
	tokens := newFakeTokenRepo()
	_, _ = tokens.Issue(context.Background(), nodeID, "tok", time.Minute)

	csrDER := makeAgentCSR(t, "phpanel-agent", "host")
	dialer := &fakeDialer{
		client: &fakeBootstrapClient{
			initiateFn: func(_ context.Context, _ *agentv1.BootstrapInitiateRequest) (*agentv1.BootstrapInitiateResponse, error) {
				return &agentv1.BootstrapInitiateResponse{Csr: csrDER, Hostname: "host"}, nil
			},
			finalizeFn: func(_ context.Context, _ *agentv1.BootstrapFinalizeRequest) (*agentv1.BootstrapFinalizeResponse, error) {
				return &agentv1.BootstrapFinalizeResponse{}, nil
			},
		},
	}
	b := bootstrap.NewBootstrapper(nodes, tokens, mgr, dialer)
	require.NoError(t, b.Bootstrap(context.Background(), nodeID, "tok"))

	// TLS config must carry a 2-cert chain ending at the CA so the agent
	// can fingerprint-verify it.
	require.NotNil(t, dialer.seenTLS)
	require.Len(t, dialer.seenTLS.Certificates, 1)
	chain := dialer.seenTLS.Certificates[0].Certificate
	require.Len(t, chain, 2)
	assert.Equal(t, mgr.CertDER(), chain[1], "last cert in chain must be the CA")

	// Scheme must have been stripped so grpc.NewClient gets a bare authority.
	assert.Equal(t, "10.0.0.1:9090", dialer.seenAddr)
}
