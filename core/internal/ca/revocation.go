package ca

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AgentCertLookup is the narrow interface the VerifyPeerCertificate
// hook needs. repo.NodeRepo satisfies it; tests can stub in-memory. It
// returns nil for a node id that has no row: a deleted node's agent
// still holds a leaf that chains to the CA and carries a well-formed
// node id, so the hook refuses it rather than treating "unknown" as
// "not revoked".
type AgentCertLookup interface {
	AgentCertTrust(ctx context.Context, nodeID uuid.UUID) (*models.AgentCertTrust, error)
}

// CertFingerprint is the identifier the panel records for an agent
// leaf at bootstrap and on every renewal: "sha256:" and the hex SHA-256
// of the certificate's DER.
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return fmt.Sprintf("sha256:%x", sum[:])
}

// VerifyPeerCertificateRevoked returns a tls.Config.VerifyPeerCertificate
// hook that accepts an agent's client leaf only if it is the leaf the
// panel currently trusts for that node.
//
// The hook runs AFTER standard chain verification, so the cert has
// already been checked to chain to the panel's CA. That proves the CA
// signed it at some point, not that the node still trusts it, so the
// hook parses the leaf's CN as a node UUID, loads the node's trust row,
// and refuses the connection when:
//   - the node no longer exists (deleted nodes are revoked);
//   - the node is revoked;
//   - the leaf is neither the recorded one nor, inside its overlap
//     window, the one the last renewal replaced. A leaf copied off the
//     host before a renewal or re-bootstrap stops working here.
//
// A leaf whose CN is not a valid UUID is rejected — every legitimate
// agent cert issued by bootstrap.SignCSR stamps the node id into CN,
// so a non-UUID CN indicates either a custom-signed cert (outside our
// trust model) or a cert issued by an older version we should have
// already rotated. Fail closed rather than letting it through.
//
// DB errors during the lookup are surfaced as a connection failure
// (not a silent pass-through) because the alternative — accepting a
// possibly-revoked cert when the DB is flaky — violates the security
// property the check is meant to enforce.
//
// lookupTimeout bounds the DB lookup so a slow or hung database does
// not hold the TLS handshake open indefinitely. 2s is the default in
// cmd/phpanel/main.go; tests may shorten it.
func VerifyPeerCertificateRevoked(lookup AgentCertLookup, lookupTimeout time.Duration, logger *slog.Logger) func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
	if logger == nil {
		logger = slog.Default()
	}
	if lookupTimeout <= 0 {
		lookupTimeout = 2 * time.Second
	}
	return func(_ [][]byte, verifiedChains [][]*x509.Certificate) error {
		if len(verifiedChains) == 0 || len(verifiedChains[0]) == 0 {
			// Should be unreachable — tls invokes this callback only
			// after standard verification succeeded — but refusing is
			// the right posture rather than dereferencing nil.
			return errors.New("ca: no verified chain available for revocation check")
		}
		leaf := verifiedChains[0][0]
		cn := leaf.Subject.CommonName
		nodeID, err := uuid.Parse(cn)
		if err != nil {
			logger.Warn("revocation check: non-UUID CommonName on client cert",
				"cn", cn, "error", err)
			return fmt.Errorf("ca: client cert CN %q is not a node id", cn)
		}

		ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
		defer cancel()
		trust, err := lookup.AgentCertTrust(ctx, nodeID)
		if err != nil {
			logger.Error("revocation check: DB lookup failed, refusing connection",
				"node_id", nodeID, "error", err)
			return fmt.Errorf("ca: revocation check failed: %w", err)
		}
		if trust == nil {
			logger.Warn("revocation check: refusing connection for a node that does not exist",
				"node_id", nodeID)
			return fmt.Errorf("ca: node %s does not exist", nodeID)
		}
		fingerprint := CertFingerprint(leaf.Raw)
		switch err := trust.Check(fingerprint, time.Now()); {
		case err == nil:
			return nil
		case errors.Is(err, models.ErrAgentNodeRevoked):
			logger.Warn("revocation check: refusing connection from revoked node",
				"node_id", nodeID)
			return fmt.Errorf("ca: node %s is revoked", nodeID)
		default:
			logger.Warn("revocation check: refusing a leaf the node no longer trusts",
				"node_id", nodeID, "fingerprint", fingerprint)
			return fmt.Errorf("ca: node %s: %w", nodeID, err)
		}
	}
}
