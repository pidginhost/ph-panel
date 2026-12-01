package models

import (
	"errors"
	"time"
)

// Agent certificate trust and renewal errors.
var (
	ErrAgentNodeRevoked    = errors.New("node is revoked")
	ErrAgentLeafNotTrusted = errors.New("agent leaf is not the one recorded for the node")
	ErrAgentCertChanged    = errors.New("agent certificate trust changed during renewal")
)

// AgentCertTrust is what the panel trusts for one node's agent leaf.
// Revocation is per certificate, not only per node: a chain-valid leaf
// the CA signed for the node earlier (before a renewal or a
// re-bootstrap) is refused once it stops being the recorded one.
type AgentCertTrust struct {
	RevokedAt *time.Time
	// Fingerprint is the node's current leaf ("sha256:<hex>" of the
	// DER); nil until bootstrap completes on the panel side.
	Fingerprint *string
	// PrevFingerprint is the leaf that authenticated the last renewal,
	// accepted while the time is before PrevValidUntil.
	PrevFingerprint *string
	PrevValidUntil  *time.Time
}

// Check decides whether an agent presenting the leaf with fingerprint
// may authenticate as this node at now.
func (t AgentCertTrust) Check(fingerprint string, now time.Time) error {
	if t.RevokedAt != nil {
		return ErrAgentNodeRevoked
	}
	if t.Fingerprint != nil && *t.Fingerprint != "" && fingerprint == *t.Fingerprint {
		return nil
	}
	if t.PrevFingerprint != nil && *t.PrevFingerprint != "" && fingerprint == *t.PrevFingerprint &&
		t.PrevValidUntil != nil && now.Before(*t.PrevValidUntil) {
		return nil
	}
	return ErrAgentLeafNotTrusted
}

// AgentCertRotation is the row write of one renewal: the new leaf
// becomes current, and the leaf that authenticated the renewal stays
// accepted until PrevValidUntil. ExpectedFingerprint identifies the
// generation that authorized the renewal so a concurrent bootstrap or
// renewal cannot be overwritten.
type AgentCertRotation struct {
	ExpectedFingerprint *string
	Fingerprint         string
	NotAfter            time.Time
	IssuedAt            time.Time
	PrevFingerprint     string
	PrevValidUntil      time.Time
}
