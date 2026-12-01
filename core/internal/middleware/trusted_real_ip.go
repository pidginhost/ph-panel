package middleware

import (
	"net"
	"net/http"
	"strings"
)

// TrustedRealIP returns a middleware that overwrites r.RemoteAddr with
// the first valid client IP found in `X-Forwarded-For` (or `X-Real-IP`),
// but ONLY when the immediate peer's IP is in trustedCIDRs.
//
// This replaces the unconditional chi `middleware.RealIP`, which trusts
// any caller that bothers to set the header. An attacker against a
// directly-exposed panel can otherwise spoof their source IP and bypass
// per-token IP allowlists.
//
// trustedCIDRs is parsed once. Unparseable entries are silently skipped
// — the operator's typo narrows the trusted set rather than widening
// it, which is the correct fail-safe direction for this knob.
//
// Empty trustedCIDRs disables the rewrite entirely: r.RemoteAddr stays
// at the raw TCP peer address. That is the safe default for a panel on
// the public internet without a proxy layer.
func TrustedRealIP(trustedCIDRs []string) func(http.Handler) http.Handler {
	trusted := parseTrustedCIDRs(trustedCIDRs)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(trusted) > 0 && peerIsTrusted(r.RemoteAddr, trusted) {
				if forwarded := firstForwardedIP(r.Header); forwarded != "" {
					// Preserve the port if present so downstream
					// rate-limit / logging code that splits on `:`
					// continues to work.
					if _, port, err := net.SplitHostPort(r.RemoteAddr); err == nil {
						r.RemoteAddr = net.JoinHostPort(forwarded, port)
					} else {
						r.RemoteAddr = forwarded
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func parseTrustedCIDRs(raw []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			ip := net.ParseIP(item)
			if ip == nil {
				continue
			}
			if ip.To4() != nil {
				item += "/32"
			} else {
				item += "/128"
			}
		}
		_, network, err := net.ParseCIDR(item)
		if err != nil {
			continue
		}
		out = append(out, network)
	}
	return out
}

func peerIsTrusted(remoteAddr string, trusted []*net.IPNet) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, n := range trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// firstForwardedIP returns the first parseable client IP from
// X-Forwarded-For (left-to-right; the original client per the
// XFF convention), falling back to X-Real-IP if XFF is absent.
// Returns "" if neither header carries a valid IP.
func firstForwardedIP(h http.Header) string {
	if xff := h.Get("X-Forwarded-For"); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			candidate := strings.TrimSpace(part)
			if net.ParseIP(candidate) != nil {
				return candidate
			}
		}
	}
	if xrip := h.Get("X-Real-IP"); xrip != "" {
		candidate := strings.TrimSpace(xrip)
		if net.ParseIP(candidate) != nil {
			return candidate
		}
	}
	return ""
}
