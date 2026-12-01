package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

type ipBucket struct {
	start time.Time
	count int
}

// IPRateLimiter is a process-local fixed-window limiter keyed by client IP.
// It is intentionally coarse: Redis-backed user/API-token limits still own
// workflow-specific enforcement, while this catches obvious high-volume abuse
// before it reaches handlers.
type IPRateLimiter struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu        sync.Mutex
	buckets   map[string]ipBucket
	lastSweep time.Time
}

// NewIPRateLimiter builds a reusable limiter. limit <= 0 or window <= 0 makes
// Middleware pass traffic through unchanged.
func NewIPRateLimiter(limit int, window time.Duration) *IPRateLimiter {
	return &IPRateLimiter{
		limit:   limit,
		window:  window,
		now:     time.Now,
		buckets: make(map[string]ipBucket),
	}
}

func PerIPRateLimit(limit int, window time.Duration) func(http.Handler) http.Handler {
	return NewIPRateLimiter(limit, window).Middleware
}

func (l *IPRateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l == nil || l.limit <= 0 || l.window <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		if !l.allow(RateLimitKey(r.RemoteAddr)) {
			w.Header().Set("Retry-After", strconv.Itoa(int(l.window.Seconds())))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (l *IPRateLimiter) allow(ip string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= l.window {
		for k, b := range l.buckets {
			if now.Sub(b.start) >= 2*l.window {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}

	b := l.buckets[ip]
	if b.start.IsZero() || now.Sub(b.start) >= l.window {
		l.buckets[ip] = ipBucket{start: now, count: 1}
		return true
	}
	if b.count >= l.limit {
		return false
	}
	b.count++
	l.buckets[ip] = b
	return true
}

// RateLimitKey is the client key a per-IP limit counts against: the
// address for IPv4 and its /64 for IPv6. An IPv6 host is routinely given
// a whole /64, so a per-address key would let it rotate past any limit.
func RateLimitKey(remoteAddr string) string {
	host := clientIP(remoteAddr)
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	if remoteAddr == "" {
		return "unknown"
	}
	return remoteAddr
}
