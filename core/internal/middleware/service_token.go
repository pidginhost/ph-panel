package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
)

// ServiceTokenAuth guards co-located service-to-service endpoints with a
// shared bearer token. It is deliberately distinct from the user-facing
// JWT / API-token authenticators: the caller is a trusted internal
// service (e.g. the webmail app writing mail filters), not an end user,
// so there is no user, role, or account scope to load.
//
// It fails closed: when no token is configured the guarded routes
// answer 503 rather than accepting any credential, so a missing secret
// can never silently open the surface. The compare is constant-time to
// avoid leaking the token through timing.
func ServiceTokenAuth(expected string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if expected == "" {
				httputil.RespondError(w, http.StatusServiceUnavailable, "service_auth_not_configured")
				return
			}
			got := extractBearerToken(r)
			if !serviceTokenMatches(expected, got) {
				httputil.RespondError(w, http.StatusUnauthorized, "invalid_service_token")
				return
			}
			next.ServeHTTP(w, r.WithContext(r.Context()))
		})
	}
}

func serviceTokenMatches(expected, got string) bool {
	expectedSum := sha256.Sum256([]byte(expected))
	gotSum := sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(gotSum[:], expectedSum[:]) == 1
}
