package http

import (
	"context"
	"net"
	"net/http"
	"strings"
)

// RealIP extracts the originating client IP from an HTTP request while
// respecting a configured set of trusted proxy CIDR ranges. The contract
// is intentionally strict: X-Forwarded-For is only honoured when the
// direct TCP peer (req.RemoteAddr) is itself inside the trusted set, so
// an attacker who lands a request straight at the listener cannot spoof
// its source IP by setting a header.
type RealIP struct {
	trusted []*net.IPNet
}

// NewRealIP compiles the given CIDR strings into a trusted-proxy set.
// An empty slice is valid and produces a RealIP that always returns the
// direct TCP peer (the safe default for deployments without a fronting
// proxy). Malformed CIDRs return an error so the caller fails fast at
// startup rather than silently disabling forwarded-IP handling.
func NewRealIP(cidrs []string) (*RealIP, error) {
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, err
		}
		nets = append(nets, n)
	}
	return &RealIP{trusted: nets}, nil
}

// Middleware records the trusted-proxy-normalized client IP in request
// context for both unauthenticated and authenticated handlers. Login
// rate limiting and audit code should read ClientIPFromContext rather
// than parsing req.RemoteAddr or X-Forwarded-For themselves.
func (r *RealIP) Middleware() func(http.Handler) http.Handler {
	if r == nil {
		panic("webmail/http: RealIP.Middleware requires a non-nil RealIP")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if ip := r.ClientIP(req); ip != nil {
				ctx = context.WithValue(ctx, ctxClient, ip)
			}
			// Forwarded headers mean something only from a trusted proxy;
			// requestIsSecure reads this before believing X-Forwarded-Proto.
			if r.peerTrusted(req) {
				ctx = context.WithValue(ctx, ctxTrustedPeer, true)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	}
}

// ClientIP returns the originating client IP for req.
//
// Algorithm:
//  1. Parse the direct peer (req.RemoteAddr). If that fails, return nil
//     so the caller can decide how to handle an unparseable peer.
//  2. If the direct peer is NOT in the trusted set, ignore
//     X-Forwarded-For entirely and return the peer. This is the case
//     where the request hit the listener directly; trusting the header
//     here would let any client claim any source IP.
//  3. If the direct peer IS trusted, walk X-Forwarded-For from right to
//     left and return the first untrusted IP. The list shape is
//     "client, proxy1, proxy2, ..." so the right-most untrusted entry
//     is the closest hop we still believe; everything to its left is
//     attacker-controlled and must be discarded.
//  4. If X-Forwarded-For is malformed, fall back to the direct peer.
//     Skipping malformed hops would let an attacker hide an untrusted
//     boundary and make a left-side spoofed value look trustworthy.
//  5. If every X-Forwarded-For entry is trusted (or the header is
//     missing), fall back to the direct peer.
func (r *RealIP) ClientIP(req *http.Request) net.IP {
	remote, _, _ := net.SplitHostPort(req.RemoteAddr)
	ip := net.ParseIP(remote)
	if ip == nil {
		return nil
	}
	if !r.isTrusted(ip) {
		return ip
	}
	xff := strings.Join(req.Header.Values("X-Forwarded-For"), ",")
	if xff == "" {
		return ip
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		part := strings.TrimSpace(parts[i])
		if part == "" {
			return ip
		}
		candidate := net.ParseIP(part)
		if candidate == nil {
			return ip
		}
		if !r.isTrusted(candidate) {
			return candidate
		}
	}
	return ip
}

// peerTrusted reports whether the direct TCP peer is a trusted proxy.
func (r *RealIP) peerTrusted(req *http.Request) bool {
	remote, _, _ := net.SplitHostPort(req.RemoteAddr)
	ip := net.ParseIP(remote)
	return ip != nil && r.isTrusted(ip)
}

func (r *RealIP) isTrusted(ip net.IP) bool {
	for _, n := range r.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
