package middleware

import (
	"net"
	"net/http"
	"strings"
)

// TrustedRealIP returns a middleware that overwrites r.RemoteAddr with
// the client IP its proxies report in `X-Forwarded-For` (or `X-Real-IP`),
// but ONLY when the immediate peer's IP is in trustedCIDRs. See forwardedIP
// for which entry counts.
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
				if forwarded := forwardedIP(r.Header, trusted); forwarded != "" {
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
	return ipIsTrusted(net.ParseIP(host), trusted)
}

func ipIsTrusted(ip net.IP, trusted []*net.IPNet) bool {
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

// forwardedIP returns the client address the trusted proxies report, or ""
// when they report none.
//
// Each proxy appends the address it saw to X-Forwarded-For, after whatever
// the client sent. So the list is read from the right: trusted proxies are
// skipped and the first other address is the client. Everything left of it
// is the client's own text. When every entry is trusted, the client itself
// is in a trusted range and the leftmost entry is its address. A malformed
// entry ends the search with "", because what is left of it cannot be
// attributed to a proxy.
//
// X-Real-IP is read only when X-Forwarded-For is absent: a proxy that sets
// just X-Forwarded-For may pass the client's own X-Real-IP through.
func forwardedIP(h http.Header, trusted []*net.IPNet) string {
	if lines := h.Values("X-Forwarded-For"); len(lines) > 0 {
		hops := strings.Split(strings.Join(lines, ","), ",")
		client := ""
		for i := len(hops) - 1; i >= 0; i-- {
			hop := strings.TrimSpace(hops[i])
			ip := net.ParseIP(hop)
			if ip == nil {
				return ""
			}
			client = hop
			if !ipIsTrusted(ip, trusted) {
				break
			}
		}
		return client
	}
	candidate := strings.TrimSpace(h.Get("X-Real-IP"))
	if net.ParseIP(candidate) == nil {
		return ""
	}
	return candidate
}
