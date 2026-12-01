package csm

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
)

// findingIdentity is the key CSM itself dedupes a finding by (Finding.Key
// in CSM's internal/alert/alert.go), rebuilt from the webhook fields. CSM
// re-sends a condition it still sees once its own alert is a day old, so
// keying the panel row the same way makes a repeat land on the row it
// already has. The timestamp is never part of it.
func findingIdentity(f findingPayload) string {
	if f.DedupKey != "" {
		// A leading namespace keeps an explicit key from colliding with a
		// message that happens to read "dedup:...".
		return "dedup:" + f.Check + ":" + f.DedupKey
	}
	if key := sourceIPKey(f); key != "" {
		return key
	}
	if f.Details == "" {
		return f.Check + ":" + f.Message
	}
	return f.Check + ":" + f.Message + ":" + detailsHash(f.Details)
}

// remoteFindingID bounds the identity to a fixed-width column value.
func remoteFindingID(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:16])
}

func detailsHash(details string) string {
	sum := sha256.Sum256([]byte(details))
	return hex.EncodeToString(sum[:4])
}

// sourceIPKey mirrors CSM's sourceIPKey: for these checks one attacker is
// one finding, whatever the message says. PHP Shield keys also carry the
// severity, so a block from an address that was only observed before is a
// new event.
func sourceIPKey(f findingPayload) string {
	severityScoped := false
	switch f.Check {
	case "admin_panel_bruteforce", "wp_login_bruteforce", "wp_user_enumeration", "xmlrpc_abuse",
		"http_request_flood", "http_scanner_profile", "http_claimed_bot_unverified", "http_ua_spoof",
		"ftp_bruteforce":
	case "php_shield_webshell", "php_shield_block", "php_shield_eval":
		severityScoped = true
	default:
		return ""
	}
	ip := normalizeFindingIP(f.SourceIP)
	if ip == "" {
		ip = sourceIPFromMessage(f.Message)
	}
	if ip == "" {
		return ""
	}
	if severityScoped {
		return f.Check + ":ip:" + ip + ":" + severityName(f.Severity)
	}
	return f.Check + ":ip:" + ip
}

// severityName is CSM's Severity.String().
func severityName(sev int) string {
	switch sev {
	case 0:
		return "WARNING"
	case 1:
		return "HIGH"
	case 2:
		return "CRITICAL"
	}
	return "UNKNOWN"
}

// normalizeFindingIP is CSM's: it accepts host:port and bracketed forms and
// spells the address the way net.IP does, IPv4-mapped addresses as IPv4.
func normalizeFindingIP(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	ip := net.ParseIP(strings.Trim(raw, "[]"))
	if ip == nil {
		return ""
	}
	return ip.String()
}

// sourceIPFromMessage is CSM's fallback for detectors that name the source
// only in the message text.
func sourceIPFromMessage(msg string) string {
	for _, sep := range []string{" from ", ": "} {
		idx := strings.LastIndex(msg, sep)
		if idx < 0 {
			continue
		}
		fields := strings.Fields(msg[idx+len(sep):])
		if len(fields) == 0 {
			continue
		}
		if ip := normalizeFindingIP(strings.TrimRight(fields[0], ",:;)([]")); ip != "" {
			return ip
		}
	}
	return ""
}

// attackerAddress is the cross-host attacker key of CSM's fleet correlation
// contract (alert.AttackerAddress): source_ip when present, otherwise the
// single subnet of a mail or SMTP spray. Other checks' subnets, such as a
// crawl's, are response targets and never an attacker.
func attackerAddress(f findingPayload) string {
	if src := strings.TrimSpace(f.SourceIP); src != "" {
		return canonicalAttacker(src)
	}
	switch f.Check {
	case "mail_subnet_spray", "smtp_subnet_spray":
		if len(f.CIDRs) == 1 {
			return canonicalAttacker(f.CIDRs[0])
		}
	}
	return ""
}

// canonicalAttacker spells an address or subnet one way, so the same
// attacker reported by two nodes groups together.
func canonicalAttacker(raw string) string {
	raw = strings.TrimSpace(raw)
	if ip := normalizeFindingIP(raw); ip != "" {
		return ip
	}
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		return prefix.Masked().String()
	}
	return raw
}
