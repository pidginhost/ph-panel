package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// MTA-STS (RFC 8461) lets a domain advertise that sending MTAs should
// require TLS (and a matching MX certificate) when delivering mail.
// Two pieces cooperate: a policy file served over HTTPS at
// mta-sts.<domain>/.well-known/mta-sts.txt and the DNS record set
// below, which the panel owns. DNS publication stays opt-in so the
// TXT record is not advertised before that HTTPS policy host works.
const (
	// mtaSTSMaxAge is the policy lifetime in seconds advertised to
	// senders (7 days). The served policy file must use the same
	// value or the id below would not describe the policy senders
	// actually fetch.
	mtaSTSMaxAge = 604800

	// mtaSTSHostLabel is the well-known subdomain RFC 8461 mandates
	// for the policy host; it is not configurable.
	mtaSTSHostLabel = "mta-sts"

	// mtaSTSTXTOwner is the owner name of the policy TXT record. Its
	// id token changes whenever the policy changes, signalling
	// senders to refetch.
	mtaSTSTXTOwner = "_mta-sts"
)

// mtaSTSPolicyID derives the RFC 8461 policy id from the exact fields
// rendered into the served policy file (version, mode, mx, max_age).
// A content hash makes the id deterministic — stable zone diffs — yet
// guaranteed to change the moment any policy field changes, which is
// the one property the spec requires of the id.
func mtaSTSPolicyID(domain, mode string) string {
	mailHost := "mail." + domain
	canonical := fmt.Sprintf("STSv1\nmode:%s\nmx:%s\nmax_age:%d", mode, mailHost, mtaSTSMaxAge)
	sum := sha256.Sum256([]byte(canonical))
	// 20 hex chars is well under the 32-char id limit and ample to
	// avoid collisions across a policy's lifetime of revisions.
	return hex.EncodeToString(sum[:])[:20]
}

// buildMTASTSRecords returns the MTA-STS DNS record set for a mail
// domain: the mta-sts host A/AAAA (so the policy URL resolves to the
// mail node) and the _mta-sts TXT carrying the version and policy id.
// Returns nil when MTA-STS is disabled (mode none/unknown) so callers
// can append unconditionally.
//
// The host records point at the same mail-node IPs as mail.<domain>,
// where the agent serves the matching policy file automatically. No
// records are emitted when the mail node has no known IP, so the
// policy host is never advertised without an address to resolve.
func buildMTASTSRecords(domain, mailIPv4, mailIPv6, mode string) []models.DnsRecord {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	mode = models.NormalizeMTASTSMode(mode)
	if domain == "" || mode == models.MTASTSModeNone || (mailIPv4 == "" && mailIPv6 == "") {
		return nil
	}

	out := make([]models.DnsRecord, 0, 3)
	if mailIPv4 != "" {
		out = append(out, models.DnsRecord{
			Type: "A", Name: mtaSTSHostLabel, TTL: 3600, Content: mailIPv4,
		})
	}
	if mailIPv6 != "" {
		out = append(out, models.DnsRecord{
			Type: "AAAA", Name: mtaSTSHostLabel, TTL: 3600, Content: mailIPv6,
		})
	}
	out = append(out, models.DnsRecord{
		Type: "TXT", Name: mtaSTSTXTOwner, TTL: 3600,
		Content: quoteTXT(fmt.Sprintf("v=STSv1; id=%s", mtaSTSPolicyID(domain, mode))),
	})
	return out
}
