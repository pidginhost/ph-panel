package models

import (
	"errors"
	"testing"
	"time"
)

func TestAgentCertTrustCheck(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	current, previous, other := "sha256:current", "sha256:previous", "sha256:other"
	later, earlier := now.Add(time.Minute), now.Add(-time.Minute)
	revokedAt := now.Add(-time.Hour)

	tests := []struct {
		name  string
		trust AgentCertTrust
		fp    string
		want  error
	}{
		{"current leaf", AgentCertTrust{Fingerprint: &current}, current, nil},
		{"no recorded leaf", AgentCertTrust{}, current, ErrAgentLeafNotTrusted},
		{"other leaf", AgentCertTrust{Fingerprint: &current}, other, ErrAgentLeafNotTrusted},
		{"empty fingerprint never matches a missing record", AgentCertTrust{}, "", ErrAgentLeafNotTrusted},
		{"previous leaf inside overlap",
			AgentCertTrust{Fingerprint: &current, PrevFingerprint: &previous, PrevValidUntil: &later}, previous, nil},
		{"previous leaf once overlap ends",
			AgentCertTrust{Fingerprint: &current, PrevFingerprint: &previous, PrevValidUntil: &earlier}, previous, ErrAgentLeafNotTrusted},
		{"previous leaf at the exact end of overlap",
			AgentCertTrust{Fingerprint: &current, PrevFingerprint: &previous, PrevValidUntil: &now}, previous, ErrAgentLeafNotTrusted},
		{"previous leaf without an overlap bound",
			AgentCertTrust{Fingerprint: &current, PrevFingerprint: &previous}, previous, ErrAgentLeafNotTrusted},
		{"revoked node, current leaf",
			AgentCertTrust{Fingerprint: &current, RevokedAt: &revokedAt}, current, ErrAgentNodeRevoked},
		{"revoked node, previous leaf",
			AgentCertTrust{Fingerprint: &current, PrevFingerprint: &previous, PrevValidUntil: &later, RevokedAt: &revokedAt},
			previous, ErrAgentNodeRevoked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.trust.Check(tt.fp, now); !errors.Is(got, tt.want) {
				t.Fatalf("Check(%q) = %v, want %v", tt.fp, got, tt.want)
			}
		})
	}
}
