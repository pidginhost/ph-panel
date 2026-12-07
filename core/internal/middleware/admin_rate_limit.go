package middleware

import (
	"net/http"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

// adminMutationsPerMinute is the cap a single admin/reseller user
// can consume on mutating endpoints. Wide enough that a real
// operator clicking through the UI never notices, narrow enough
// that a leaked JWT scripted against /providers or /accounts gets
// throttled within a few seconds. Reads pass unconditionally.
const adminMutationsPerMinute = 60

// AdminMutationRateLimit caps mutating admin/reseller traffic
// per authenticated user via a Redis-backed counter. Reads are
// untouched — the cost concern is operator-coerced bulk writes,
// not list pagination.
//
// MUST be installed AFTER Authenticator so UserIDFromCtx returns
// the authenticated id; an unauthenticated request never reaches
// this middleware in production. nil redis disables the gate
// (test paths and HTTP-only deployments).
func AdminMutationRateLimit(redis *redis_store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if redis == nil {
				next.ServeHTTP(w, r)
				return
			}
			uid := UserIDFromCtx(r.Context())
			if uid.String() == "00000000-0000-0000-0000-000000000000" {
				// Not authenticated yet — let downstream Authenticator
				// reject. Dropping into the limiter without a uid
				// would key every unauthenticated request to the same
				// zero-uuid bucket and lock the whole panel out.
				next.ServeHTTP(w, r)
				return
			}
			n, err := redis.RecordAdminMutation(r.Context(), uid, time.Minute)
			if err != nil {
				// Fail-open on Redis errors so a momentary outage
				// doesn't lock out every operator. Logging would
				// be nice but the middleware doesn't have a slogger
				// in scope today; the next admin push will surface
				// the redis failure via its own error path.
				next.ServeHTTP(w, r)
				return
			}
			if n > adminMutationsPerMinute {
				w.Header().Set("Retry-After", "60")
				http.Error(w,
					`{"error":"rate limit exceeded; too many mutations"}`,
					http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
