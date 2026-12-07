package ca_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// stubChecker is a test double for ca.AgentCertLookup. Records the last
// queried id and returns whatever trust / err was preconfigured; a nil
// trust stands for a node that does not exist.
type stubChecker struct {
	trust  *models.AgentCertTrust
	err    error
	lastID uuid.UUID
}

func (s *stubChecker) AgentCertTrust(_ context.Context, nodeID uuid.UUID) (*models.AgentCertTrust, error) {
	s.lastID = nodeID
	return s.trust, s.err
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// leafFor stands in for a verified agent leaf: the hook reads only the
// CommonName and hashes the raw DER, so the bytes need not be a real
// certificate. Distinct generations of one node's leaf differ in Raw.
func leafFor(cn, generation string) *x509.Certificate {
	return &x509.Certificate{
		Raw:     []byte(cn + "/" + generation),
		Subject: pkix.Name{CommonName: cn},
	}
}

func chainOf(leaf *x509.Certificate) [][]*x509.Certificate {
	return [][]*x509.Certificate{{leaf}}
}

// chainWithCN builds a single-cert verifiedChain whose leaf has the
// supplied CommonName. The cert doesn't need to be signed — the hook
// runs post-chain-verification and consumes only the leaf's Subject
// and raw bytes.
func chainWithCN(cn string) [][]*x509.Certificate {
	return chainOf(leafFor(cn, "current"))
}

// trustingCurrent is the trust row of a node whose recorded leaf is
// the "current" generation leafFor produces.
func trustingCurrent(cn string) *models.AgentCertTrust {
	fp := ca.CertFingerprint(leafFor(cn, "current").Raw)
	return &models.AgentCertTrust{Fingerprint: &fp}
}

func TestVerifyPeerCertificateRevoked_FreshCertPasses(t *testing.T) {
	nodeID := uuid.New()
	checker := &stubChecker{trust: trustingCurrent(nodeID.String())}

	verify := ca.VerifyPeerCertificateRevoked(checker, time.Second, quietLogger())
	err := verify(nil, chainWithCN(nodeID.String()))
	if err != nil {
		t.Fatalf("fresh cert must pass, got %v", err)
	}
	if checker.lastID != nodeID {
		t.Errorf("lookup id: got %s, want %s", checker.lastID, nodeID)
	}
}

func TestVerifyPeerCertificateRevoked_RevokedCertRejected(t *testing.T) {
	nodeID := uuid.New()
	trust := trustingCurrent(nodeID.String())
	revokedAt := time.Now().Add(-time.Minute)
	trust.RevokedAt = &revokedAt
	checker := &stubChecker{trust: trust}

	verify := ca.VerifyPeerCertificateRevoked(checker, time.Second, quietLogger())
	err := verify(nil, chainWithCN(nodeID.String()))
	if err == nil {
		t.Fatal("revoked cert must be rejected")
	}
	if !strings.Contains(err.Error(), nodeID.String()) {
		t.Errorf("error should mention node id, got %v", err)
	}
}

// A deleted node has no row. Its agent's leaf still chains to the CA
// and still carries a well-formed node id, so nothing earlier in the
// handshake refuses it.
func TestVerifyPeerCertificateRevoked_DeletedNodeRejected(t *testing.T) {
	nodeID := uuid.New()
	verify := ca.VerifyPeerCertificateRevoked(&stubChecker{trust: nil}, time.Second, quietLogger())

	err := verify(nil, chainWithCN(nodeID.String()))
	if err == nil {
		t.Fatal("a leaf for a node that no longer exists must be rejected")
	}
	if !strings.Contains(err.Error(), nodeID.String()) {
		t.Errorf("error should mention node id, got %v", err)
	}
}

// Renewal and re-bootstrap issue a new leaf and record its fingerprint.
// Any other leaf the CA once signed for the node, such as one copied
// off the host before the rotation, must stop working.
func TestVerifyPeerCertificateRevoked_SupersededLeafRejected(t *testing.T) {
	nodeID := uuid.New()
	checker := &stubChecker{trust: trustingCurrent(nodeID.String())}
	verify := ca.VerifyPeerCertificateRevoked(checker, time.Second, quietLogger())

	err := verify(nil, chainOf(leafFor(nodeID.String(), "stolen-before-rotation")))
	if err == nil {
		t.Fatal("a leaf other than the recorded one must be rejected")
	}
}

// A node row that never recorded a leaf (bootstrap did not complete on
// the panel side) trusts no leaf at all.
func TestVerifyPeerCertificateRevoked_NoRecordedLeafRejected(t *testing.T) {
	nodeID := uuid.New()
	checker := &stubChecker{trust: &models.AgentCertTrust{}}
	verify := ca.VerifyPeerCertificateRevoked(checker, time.Second, quietLogger())

	if err := verify(nil, chainWithCN(nodeID.String())); err == nil {
		t.Fatal("a node without a recorded leaf must not accept one")
	}
}

// The leaf a renewal replaced keeps working until its overlap window
// ends, so an agent that never received the renewal response can still
// reach the panel and renew again. After the window it is refused.
func TestVerifyPeerCertificateRevoked_PreviousLeafOnlyWithinOverlap(t *testing.T) {
	nodeID := uuid.New()
	previous := leafFor(nodeID.String(), "previous")
	prevFP := ca.CertFingerprint(previous.Raw)

	open := trustingCurrent(nodeID.String())
	openUntil := time.Now().Add(time.Hour)
	open.PrevFingerprint, open.PrevValidUntil = &prevFP, &openUntil
	verify := ca.VerifyPeerCertificateRevoked(&stubChecker{trust: open}, time.Second, quietLogger())
	if err := verify(nil, chainOf(previous)); err != nil {
		t.Fatalf("the replaced leaf must work inside its overlap window: %v", err)
	}

	closed := trustingCurrent(nodeID.String())
	closedAt := time.Now().Add(-time.Second)
	closed.PrevFingerprint, closed.PrevValidUntil = &prevFP, &closedAt
	verify = ca.VerifyPeerCertificateRevoked(&stubChecker{trust: closed}, time.Second, quietLogger())
	if err := verify(nil, chainOf(previous)); err == nil {
		t.Fatal("the replaced leaf must be refused once its overlap window ends")
	}
}

func TestVerifyPeerCertificateRevoked_NonUUIDCNRejected(t *testing.T) {
	// Legitimate agent certs stamp the node UUID into CN. A non-UUID
	// CN means either a hand-crafted cert outside our trust model or
	// an older cert we should have rotated. Fail closed.
	verify := ca.VerifyPeerCertificateRevoked(&stubChecker{}, time.Second, quietLogger())
	err := verify(nil, chainWithCN("phpanel-core"))
	if err == nil {
		t.Fatal("non-UUID CN must be rejected")
	}
}

func TestVerifyPeerCertificateRevoked_EmptyChainRejected(t *testing.T) {
	verify := ca.VerifyPeerCertificateRevoked(&stubChecker{}, time.Second, quietLogger())
	if err := verify(nil, nil); err == nil {
		t.Error("nil verifiedChains must be rejected")
	}
	if err := verify(nil, [][]*x509.Certificate{}); err == nil {
		t.Error("empty verifiedChains must be rejected")
	}
	if err := verify(nil, [][]*x509.Certificate{{}}); err == nil {
		t.Error("empty chain inside verifiedChains must be rejected")
	}
}

func TestVerifyPeerCertificateRevoked_DBErrorRefusesConnection(t *testing.T) {
	// DB errors surface as a connection failure rather than a silent
	// pass-through: accepting a possibly-revoked cert when the DB is
	// flaky violates the security property the check enforces.
	nodeID := uuid.New()
	checker := &stubChecker{err: errors.New("db down")}

	verify := ca.VerifyPeerCertificateRevoked(checker, time.Second, quietLogger())
	err := verify(nil, chainWithCN(nodeID.String()))
	if err == nil {
		t.Fatal("DB error must refuse the connection, not let it through")
	}
}

func TestVerifyPeerCertificateRevoked_ZeroTimeoutFallsBackToDefault(t *testing.T) {
	// Callers who accidentally pass zero get the constructor default
	// rather than an immediate context-deadline-exceeded. Exercises
	// the guard in the factory.
	nodeID := uuid.New()
	verify := ca.VerifyPeerCertificateRevoked(&stubChecker{trust: trustingCurrent(nodeID.String())}, 0, quietLogger())
	err := verify(nil, chainWithCN(nodeID.String()))
	if err != nil {
		t.Errorf("zero timeout must fall back to default, got %v", err)
	}
}

// The fingerprint the hook compares is the one bootstrap and RenewCert
// record: "sha256:" and the hex SHA-256 of the leaf's DER.
func TestCertFingerprintFormat(t *testing.T) {
	sum := sha256.Sum256([]byte("der"))
	if got, want := ca.CertFingerprint([]byte("der")), fmt.Sprintf("sha256:%x", sum[:]); got != want {
		t.Fatalf("CertFingerprint = %q, want %q", got, want)
	}
}
