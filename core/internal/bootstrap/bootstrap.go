// Package bootstrap drives the panel side of the agent mTLS bootstrap:
// minting one-time tokens, dialing an unregistered agent, walking the
// Initiate → sign-CSR → Finalize handshake, and persisting the issued
// cert metadata onto the node row.
//
// The agent hosts BootstrapService (see phpanel-server-agent/internal/server/
// bootstrap.go). During bootstrap the agent listens on TLS with a self-
// signed bootstrap cert; the panel dials it with InsecureSkipVerify (the
// agent's identity is not yet anchored) but must present a client cert
// chain that ends in the panel's root CA — the agent pins the CA by
// fingerprint, which the admin seeded into the agent's config out of band.
package bootstrap

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/idna"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/ca"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// TokenRepo is the narrow slice of repo.BootstrapTokenRepo this package
// needs. Declared here to keep bootstrap testable with an in-memory fake.
type TokenRepo interface {
	Issue(ctx context.Context, nodeID uuid.UUID, plaintext string, ttl time.Duration) (*models.BootstrapToken, error)
	Consume(ctx context.Context, nodeID uuid.UUID, plaintext string) (*models.BootstrapToken, error)
}

// NodeRepo is the subset of repo.NodeRepo used during bootstrap.
type NodeRepo interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.Node, error)
	MarkBootstrapped(ctx context.Context, id uuid.UUID, fingerprint string, notAfter, bootstrappedAt time.Time) error
}

// TokenService mints the plaintext bootstrap tokens the admin copies into
// the agent's config. Separated from Bootstrapper because token issuance
// and the bootstrap dance happen at different points in the operator flow
// — token first (install-time), dance second (after agent comes online).
type TokenService struct {
	tokens TokenRepo
	ca     *ca.Manager
}

// NewTokenService constructs a TokenService over the given repo and CA.
func NewTokenService(tokens TokenRepo, caMgr *ca.Manager) *TokenService {
	return &TokenService{tokens: tokens, ca: caMgr}
}

// Issue mints a fresh cryptographically random 32-byte token, persists
// its SHA-256 hash against the given node, and returns the plaintext plus
// the CA fingerprint the admin pastes into the agent's bootstrap config.
func (s *TokenService) Issue(ctx context.Context, nodeID uuid.UUID, ttl time.Duration) (token, fingerprint string, err error) {
	if ttl <= 0 {
		return "", "", errors.New("bootstrap: ttl must be positive")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("bootstrap: generate token: %w", err)
	}
	plaintext := hex.EncodeToString(raw)
	if _, err := s.tokens.Issue(ctx, nodeID, plaintext, ttl); err != nil {
		return "", "", err
	}
	return plaintext, s.ca.Fingerprint(), nil
}

// Dialer abstracts the gRPC connection to the agent during bootstrap so
// tests can plug in a fake without standing up a real gRPC server.
type Dialer interface {
	Dial(ctx context.Context, addr string, tlsConfig *tls.Config) (agentv1.BootstrapServiceClient, io.Closer, error)
}

// GRPCDialer is the production Dialer — uses grpc.NewClient with the
// supplied TLS config.
type GRPCDialer struct{}

// Dial opens a gRPC connection with the provided TLS config and returns
// a BootstrapServiceClient plus an io.Closer that releases the conn.
func (GRPCDialer) Dial(_ context.Context, addr string, tlsConfig *tls.Config) (agentv1.BootstrapServiceClient, io.Closer, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		return nil, nil, fmt.Errorf("bootstrap: dial %q: %w", addr, err)
	}
	return agentv1.NewBootstrapServiceClient(conn), conn, nil
}

// Bootstrapper runs the Initiate → sign → Finalize handshake against an
// unregistered agent and persists the resulting cert metadata.
type Bootstrapper struct {
	nodes  NodeRepo
	tokens TokenRepo
	ca     *ca.Manager
	dialer Dialer
}

// NewBootstrapper wires the collaborators. A nil dialer falls back to the
// production GRPCDialer so tests can pass nil where they do not care.
func NewBootstrapper(nodes NodeRepo, tokens TokenRepo, caMgr *ca.Manager, d Dialer) *Bootstrapper {
	if d == nil {
		d = GRPCDialer{}
	}
	return &Bootstrapper{nodes: nodes, tokens: tokens, ca: caMgr, dialer: d}
}

// Bootstrap carries the node through the full handshake. plaintextToken
// is the operator-supplied token issued earlier by TokenService. On
// success the node row is marked bootstrapped and the token is consumed.
func (b *Bootstrapper) Bootstrap(ctx context.Context, nodeID uuid.UUID, plaintextToken string) error {
	node, err := b.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("bootstrap: load node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("bootstrap: node %s: not found", nodeID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("bootstrap: node %s: agent_url is empty", nodeID)
	}

	// Bootstrap dial doesn't need a specific SAN: InsecureSkipVerify is
	// on, the agent pins the CA by fingerprint. Pass empty sans; the
	// stored cert's baseline "phpanel-core" is enough to satisfy the
	// handshake's structural checks.
	panelCert, err := b.ca.EnsurePanelCert(ctx, ca.PanelCertSANs{})
	if err != nil {
		return err
	}

	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{*panelCert},
		// The agent's bootstrap listener uses a self-signed cert; we cannot
		// verify its identity until after Finalize. Authentication is
		// enforced by the token + CA-fingerprint pin on the agent side.
		// #nosec G402 -- bootstrap-only dial, agent is pinned by token + CA fingerprint on its side
		InsecureSkipVerify: true, //nolint:gosec // see above
		MinVersion:         tls.VersionTLS13,
	}

	client, closer, err := b.dialer.Dial(ctx, stripScheme(node.AgentURL), tlsConfig)
	if err != nil {
		return err
	}
	defer func() { _ = closer.Close() }()

	var agentPeer peer.Peer
	initResp, err := client.Initiate(ctx, &agentv1.BootstrapInitiateRequest{Token: plaintextToken}, grpc.Peer(&agentPeer))
	if err != nil {
		// The agent rejects Initiate with FailedPrecondition when it has
		// already completed a prior Finalize. A timestamp from an older
		// bootstrap does not prove that the panel recorded the leaf the
		// agent now holds: a re-bootstrap can fail on the panel write.
		if st, ok := status.FromError(err); ok && st.Code() == codes.FailedPrecondition {
			if node.BootstrappedAt != nil {
				if err := b.checkFinalizedPeer(ctx, node, agentPeer); err != nil {
					return fmt.Errorf("bootstrap: agent reports already finalized but its certificate is not trusted for node %s; "+
						"verify the agent certificate and reconcile the panel record or re-bootstrap: %w", nodeID, err)
				}
				slog.Info("bootstrap: already completed, no action",
					"node_id", nodeID, "bootstrapped_at", *node.BootstrappedAt)
				return nil
			}
			return fmt.Errorf("bootstrap: agent reports already finalized but panel has no record for node %s — "+
				"the prior bootstrap committed on the agent but failed on the panel; "+
				"resolve by redeploying the agent with a fresh key or by manually setting nodes.bootstrapped_at "+
				"and nodes.agent_cert_fingerprint to the leaf the agent holds", nodeID)
		}
		return fmt.Errorf("bootstrap: initiate: %w", err)
	}
	if len(initResp.GetCsr()) == 0 {
		return errors.New("bootstrap: agent returned empty CSR")
	}

	// The SAN comes from the operator's node record, never from the
	// hostname the agent reports: a fleet-CA leaf must not let one agent
	// claim another host's name.
	dnsNames, err := dnsNamesFor(node.Hostname)
	if err != nil {
		return fmt.Errorf("bootstrap: node hostname: %w", err)
	}
	signedPEM, err := b.ca.SignCSR(initResp.GetCsr(), ca.SignOpts{
		CommonName: nodeID.String(),
		DNSNames:   dnsNames,
		IsClient:   true, // agent acts as both server (receives) and client (dials)
	})
	if err != nil {
		return err
	}

	_, err = client.Finalize(ctx, &agentv1.BootstrapFinalizeRequest{
		AgentId:    nodeID.String(),
		SignedCert: signedPEM,
		CaCert:     b.ca.CertPEM(),
	})
	if err != nil {
		return fmt.Errorf("bootstrap: finalize: %w", err)
	}

	leaf, err := parseLeaf(signedPEM)
	if err != nil {
		return fmt.Errorf("bootstrap: parse signed cert: %w", err)
	}
	fp := ca.CertFingerprint(leaf.Raw)

	// MarkBootstrapped is the critical panel-side write — it's how the
	// rest of the panel learns the agent is reachable over mTLS. Consume
	// is bookkeeping. Order matters: if MarkBootstrapped fails we must
	// error (caller cannot safely treat the node as ready); if Consume
	// fails we log and continue (the token will just expire).
	if err := b.nodes.MarkBootstrapped(ctx, nodeID, fp, leaf.NotAfter, time.Now().UTC()); err != nil {
		return fmt.Errorf("bootstrap: record node state: %w", err)
	}
	if _, err := b.tokens.Consume(ctx, nodeID, plaintextToken); err != nil {
		slog.Warn("bootstrap: failed to consume token after successful finalize; token will expire naturally",
			"node_id", nodeID, "error", err)
	}
	return nil
}

func (b *Bootstrapper) checkFinalizedPeer(ctx context.Context, node *models.Node, p peer.Peer) error {
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return errors.New("no TLS peer information")
	}
	// The initial bootstrap dial accepts self-signed peers. Reuse the
	// registered-agent verifier before trusting an idempotent response.
	nodeTLS, err := b.ca.AgentNodeTLS(ctx, ca.PanelCertSANs{})
	if err != nil {
		return fmt.Errorf("build agent verifier: %w", err)
	}
	if err := nodeTLS.ForNode(node.ID.String()).VerifyConnection(tlsInfo.State); err != nil {
		return fmt.Errorf("verify agent certificate: %w", err)
	}
	return node.AgentCertTrust().Check(ca.CertFingerprint(tlsInfo.State.PeerCertificates[0].Raw), time.Now())
}

func parseLeaf(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, errors.New("not valid PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

// dnsNamesFor returns the SAN DNS names for an agent cert: the node's
// recorded hostname in ASCII IDNA form, or none when it is unset.
// X.509 DNS names must be ASCII even when the stored hostname is not.
// Panel dials pin the leaf CN to the node id, so a SAN is optional.
func dnsNamesFor(hostname string) ([]string, error) {
	if hostname == "" {
		return nil, nil
	}
	ascii, err := idna.Lookup.ToASCII(hostname)
	if err != nil {
		return nil, err
	}
	return []string{ascii}, nil
}

// stripScheme removes any URL scheme prefix so grpc.NewClient can treat
// the remainder as a host:port authority.
func stripScheme(endpoint string) string {
	for _, scheme := range []string{"https://", "http://", "grpc://", "grpcs://"} {
		if len(endpoint) > len(scheme) && endpoint[:len(scheme)] == scheme {
			return endpoint[len(scheme):]
		}
	}
	return endpoint
}
