package control

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"
	"github.com/pidginhost/phpanel/core/internal/ca"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// fakeNodeRepo is an in-memory NodeRenewRepo for the rate-limit
// tests. updateCalls is checked to confirm the gate either let the
// renewal through (1) or rejected it before persistence (0).
type fakeNodeRepo struct {
	node         *models.Node
	updateCalls  int
	lastIssuedAt time.Time
	lastNotAfter time.Time
	lastRotation models.AgentCertRotation
	updateErr    error
}

func (f *fakeNodeRepo) FindByID(_ context.Context, _ uuid.UUID) (*models.Node, error) {
	return f.node, nil
}

func (f *fakeNodeRepo) UpdateAgentCert(_ context.Context, _ uuid.UUID, rot models.AgentCertRotation) error {
	f.updateCalls++
	f.lastRotation = rot
	f.lastNotAfter = rot.NotAfter
	f.lastIssuedAt = rot.IssuedAt
	return f.updateErr
}

// fakeSigner returns the supplied PEM unchanged so the handler has
// something to fingerprint.
type fakeSigner struct{ out []byte }

func (f *fakeSigner) SignCSR(_ []byte, _ ca.SignOpts) ([]byte, error) { return f.out, nil }

// peerCtxForCN injects a peer.Peer with TLSInfo whose VerifiedChains
// carry a leaf with the given CN — minimal scaffolding for the
// peerCommonName helper that gates RenewCert. The leaf's raw bytes are
// fixed per CN so presentedLeafFP names the leaf the caller presents.
func peerCtxForCN(t *testing.T, cn string) context.Context {
	t.Helper()
	leaf := &x509.Certificate{Raw: presentedLeafDER(cn), Subject: pkix.Name{CommonName: cn}}
	state := tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf}},
	}
	return peer.NewContext(context.Background(), &peer.Peer{
		AuthInfo: credentials.TLSInfo{State: state},
	})
}

func presentedLeafDER(cn string) []byte { return []byte("presented-leaf/" + cn) }

// presentedLeafFP is the fingerprint of the leaf peerCtxForCN presents,
// i.e. what the node row records when that leaf is the current one.
func presentedLeafFP(nodeID uuid.UUID) *string {
	fp := ca.CertFingerprint(presentedLeafDER(nodeID.String()))
	return &fp
}

func silentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func mintCSR(t *testing.T, nodeID uuid.UUID) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: nodeID.String()}}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	require.NoError(t, err)
	return der
}

func mintLeafPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "renewed-leaf"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// TestRenewCert_RateLimitUsesStoredIssuedAt is the C1 regression. The
// rate-limit window must close on the stored agent_cert_issued_at,
// not on a `not_after - constant_validity` approximation. A node
// whose cert has a non-1y validity must still be rate-limited
// correctly.
func TestRenewCert_RateLimitUsesStoredIssuedAt(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now().UTC()

	// Stored cert: issued 2 hours ago with a 30-day (NOT 1-year)
	// validity. The pre-fix math would have computed an issuance
	// almost a year in the future and either rejected blindly or
	// admitted the renewal based on the wrong constant.
	issued := now.Add(-2 * time.Hour)
	notAfter := now.Add(30 * 24 * time.Hour)
	r := &fakeNodeRepo{
		node: &models.Node{
			ID:                nodeID,
			AgentCertFP:       presentedLeafFP(nodeID),
			AgentCertNotAfter: &notAfter,
			AgentCertIssuedAt: &issued,
		},
	}
	svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
	svc.now = func() time.Time { return now }

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.Error(t, err)
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	assert.Zero(t, r.updateCalls, "rate-limited renewal must not persist")
}

// TestRenewCert_RateLimitClearAfterInterval covers the happy path: a
// cert issued more than MinRenewalInterval ago is renewable, and the
// new issuance timestamp lands on the row.
func TestRenewCert_RateLimitClearAfterInterval(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now().UTC()

	issued := now.Add(-26 * time.Hour) // outside 24h MinRenewalInterval
	notAfter := now.Add(28 * 24 * time.Hour)
	r := &fakeNodeRepo{
		node: &models.Node{
			ID:                nodeID,
			AgentCertFP:       presentedLeafFP(nodeID),
			AgentCertNotAfter: &notAfter,
			AgentCertIssuedAt: &issued,
		},
	}
	svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
	svc.now = func() time.Time { return now }

	resp, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 1, r.updateCalls)
	assert.WithinDuration(t, now, r.lastIssuedAt, time.Second,
		"persisted issued_at must be the renewal time, not the previous issuance")
}

// TestRenewCert_FallbackToBootstrappedAt covers the migration case:
// a row with agent_cert_issued_at NULL but bootstrapped_at populated
// (hand-edited or pre-migration data) must still be rate-limited.
func TestRenewCert_FallbackToBootstrappedAt(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now().UTC()

	bootAt := now.Add(-2 * time.Hour)
	notAfter := now.Add(363 * 24 * time.Hour)
	r := &fakeNodeRepo{
		node: &models.Node{
			ID:                nodeID,
			AgentCertFP:       presentedLeafFP(nodeID),
			AgentCertNotAfter: &notAfter,
			AgentCertIssuedAt: nil,
			BootstrappedAt:    &bootAt,
		},
	}
	svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
	svc.now = func() time.Time { return now }

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.Error(t, err)
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))
}

func TestRenewCert_RejectsMissingNotAfter(t *testing.T) {
	nodeID := uuid.New()
	r := &fakeNodeRepo{node: &models.Node{ID: nodeID, AgentCertFP: presentedLeafFP(nodeID)}}
	svc := NewService(nil, nil, r, &fakeSigner{}, silentLogger())

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestRenewCert_RejectsUnknownNode(t *testing.T) {
	nodeID := uuid.New()
	r := &fakeNodeRepo{node: nil}
	svc := NewService(nil, nil, r, &fakeSigner{}, silentLogger())

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// renewableNode is a node whose recorded leaf is the one peerCtxForCN
// presents and whose last issuance is outside the rate limit.
func renewableNode(nodeID uuid.UUID, now time.Time) *models.Node {
	issued := now.Add(-(MinRenewalInterval + 2*time.Hour))
	notAfter := now.Add(28 * 24 * time.Hour)
	return &models.Node{
		ID:                nodeID,
		AgentCertFP:       presentedLeafFP(nodeID),
		AgentCertNotAfter: &notAfter,
		AgentCertIssuedAt: &issued,
	}
}

// The leaf that authenticated the renewal is the one the agent holds
// until it has stored the new cert, so it stays accepted for a bounded
// overlap. The new leaf becomes the current one.
func TestRenewCert_KeepsThePresentingLeafForTheOverlap(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now().UTC()
	issuedPEM := mintLeafPEM(t)
	r := &fakeNodeRepo{node: renewableNode(nodeID, now)}
	svc := NewService(nil, nil, r, &fakeSigner{out: issuedPEM}, silentLogger())
	svc.now = func() time.Time { return now }

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.NoError(t, err)
	require.Equal(t, 1, r.updateCalls)

	wantNew, err := fingerprintLeafPEM(issuedPEM)
	require.NoError(t, err)
	assert.Equal(t, wantNew, r.lastRotation.Fingerprint)
	assert.Equal(t, r.node.AgentCertFP, r.lastRotation.ExpectedFingerprint)
	assert.Equal(t, *presentedLeafFP(nodeID), r.lastRotation.PrevFingerprint)
	assert.Equal(t, now.Add(PreviousLeafOverlap), r.lastRotation.PrevValidUntil)
}

// A renewal whose response never reached the agent leaves the agent on
// the previous leaf. Its retry, authenticated by that leaf, must work,
// and the leaf it presents (not the undelivered one) stays the
// previous leaf.
func TestRenewCert_AcceptsThePreviousLeafInsideTheOverlap(t *testing.T) {
	nodeID := uuid.New()
	now := time.Now().UTC()
	node := renewableNode(nodeID, now)
	undelivered := "sha256:undelivered"
	openUntil := now.Add(time.Hour)
	node.AgentCertFP = &undelivered
	node.AgentCertPrevFP = presentedLeafFP(nodeID)
	node.AgentCertPrevValidUntil = &openUntil
	r := &fakeNodeRepo{node: node}
	svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
	svc.now = func() time.Time { return now }

	_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
		NodeId: nodeID.String(),
		Csr:    mintCSR(t, nodeID),
	})
	require.NoError(t, err)
	require.Equal(t, 1, r.updateCalls)
	assert.Equal(t, *presentedLeafFP(nodeID), r.lastRotation.PrevFingerprint,
		"the leaf the agent actually holds must stay accepted")
	assert.Equal(t, openUntil, r.lastRotation.PrevValidUntil,
		"retrying must not extend the previous leaf's original overlap")
	assert.Equal(t, &undelivered, r.lastRotation.ExpectedFingerprint,
		"a retry must compare the recorded generation, not the presenting leaf")
}

func TestRenewCert_PersistFailureReturnsNoCertificate(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code codes.Code
	}{
		{"trust changed", fmt.Errorf("persist: %w", models.ErrAgentCertChanged), codes.Aborted},
		{"database failure", errors.New("database unavailable"), codes.Internal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeID := uuid.New()
			now := time.Now().UTC()
			r := &fakeNodeRepo{node: renewableNode(nodeID, now), updateErr: tc.err}
			svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
			svc.now = func() time.Time { return now }
			resp, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
				NodeId: nodeID.String(), Csr: mintCSR(t, nodeID),
			})
			require.Error(t, err)
			assert.Equal(t, tc.code, status.Code(err))
			assert.Nil(t, resp, "a signed but uncommitted certificate must not reach the agent")
			assert.Equal(t, 1, r.updateCalls)
		})
	}
}

// Only the recorded leaf, or the previous one inside its overlap, may
// renew: any other leaf the CA once signed for this node is dead.
func TestRenewCert_RejectsALeafTheNodeNoLongerTrusts(t *testing.T) {
	now := time.Now().UTC()
	superseded := func(n *models.Node) {
		other := "sha256:someone-else"
		n.AgentCertFP = &other
	}
	expiredOverlap := func(n *models.Node) {
		other := "sha256:current"
		closedAt := now.Add(-time.Second)
		n.AgentCertFP = &other
		n.AgentCertPrevFP = presentedLeafFP(n.ID)
		n.AgentCertPrevValidUntil = &closedAt
	}
	for name, mutate := range map[string]func(*models.Node){
		"superseded":      superseded,
		"overlap expired": expiredOverlap,
	} {
		t.Run(name, func(t *testing.T) {
			nodeID := uuid.New()
			node := renewableNode(nodeID, now)
			mutate(node)
			r := &fakeNodeRepo{node: node}
			svc := NewService(nil, nil, r, &fakeSigner{out: mintLeafPEM(t)}, silentLogger())
			svc.now = func() time.Time { return now }

			_, err := svc.RenewCert(peerCtxForCN(t, nodeID.String()), &panelv1.CertRenewalRequest{
				NodeId: nodeID.String(),
				Csr:    mintCSR(t, nodeID),
			})
			require.Error(t, err)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.Zero(t, r.updateCalls)
		})
	}
}
