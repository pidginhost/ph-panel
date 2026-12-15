package middleware

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	CtxAPITokenScopes contextKey = "api_token_scopes"
	CtxAPITokenID     contextKey = "api_token_id"
	CtxAuthMethod     contextKey = "auth_method"

	AuthMethodJWT      = "jwt"
	AuthMethodAPIToken = "api_token"
)

// APITokenScopesFromCtx returns the scopes attached to an API token auth, or nil for JWT.
func APITokenScopesFromCtx(ctx context.Context) []string {
	scopes, _ := ctx.Value(CtxAPITokenScopes).([]string)
	return scopes
}

// APITokenIDFromCtx returns the id of the API token that authenticated
// the request, or nil for a session.
func APITokenIDFromCtx(ctx context.Context) *uuid.UUID {
	id, ok := ctx.Value(CtxAPITokenID).(uuid.UUID)
	if !ok {
		return nil
	}
	return &id
}

// AuthMethodFromCtx returns "jwt" or "api_token".
func AuthMethodFromCtx(ctx context.Context) string {
	m, _ := ctx.Value(CtxAuthMethod).(string)
	return m
}

// APITokenAuthenticator accepts API tokens (detected by the "phpt_"
// prefix) and browser sessions. A session goes through the same
// jwtAuth.authenticate as Authenticator, revocation blocklist included.
// Both paths reload the current user so deletion, suspension, and role
// changes invalidate stale credentials on the next request.
func APITokenAuthenticator(tokenRepo *repo.APITokenRepo, users *repo.UserRepo, jwtSecrets []string, redis *redis_store.Store) func(http.Handler) http.Handler {
	return apiTokenAuthenticator(tokenRepo, newJWTAuth(jwtSecrets, users, redis))
}

func apiTokenAuthenticator(tokenRepo *repo.APITokenRepo, a jwtAuth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenString := extractBearerToken(r)
			if tokenString == "" {
				http.Error(w, `{"error":"missing or invalid authorization header"}`, http.StatusUnauthorized)
				return
			}

			if auth.IsAPIToken(tokenString) {
				if tokenRepo == nil || a.users == nil {
					http.Error(w, `{"error":"auth backend unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				handleAPITokenAuth(w, r, next, tokenRepo, a.users, tokenString)
				return
			}

			ctx, ok := a.authenticate(w, r, tokenString)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func handleAPITokenAuth(w http.ResponseWriter, r *http.Request, next http.Handler,
	tokenRepo *repo.APITokenRepo, userRepo userFinder, rawToken string) {

	hash := auth.HashAPIToken(rawToken)
	token, err := tokenRepo.FindByHash(r.Context(), hash)
	if err != nil || token == nil {
		http.Error(w, `{"error":"invalid api token"}`, http.StatusUnauthorized)
		return
	}

	// Check expiry
	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		http.Error(w, `{"error":"api token expired"}`, http.StatusUnauthorized)
		return
	}

	// Enforce the per-token CIDR allowlist. Empty = any origin
	// (backwards-compatible with tokens issued before this feature);
	// non-empty rejects any request whose RemoteAddr — already
	// normalised by the RealIP middleware higher in the chain — is
	// not covered by any configured range. 403 rather than 401 because
	// the credential was valid; it just came from the wrong origin,
	// which is authorisation rather than authentication.
	if len(token.AllowedIPs) > 0 && !tokenAllowsRequestIP(token.AllowedIPs, r.RemoteAddr) {
		http.Error(w, `{"error":"api token not allowed from this origin"}`, http.StatusForbidden)
		return
	}

	// Load user to get role, email, username
	user, err := userRepo.FindByID(r.Context(), token.UserID)
	if err != nil || user == nil || user.Status != models.StatusActive {
		http.Error(w, `{"error":"token user not found or inactive"}`, http.StatusUnauthorized)
		return
	}

	ctx := r.Context()
	ctx = context.WithValue(ctx, CtxUserID, user.ID)
	ctx = context.WithValue(ctx, CtxRole, user.Role)
	ctx = context.WithValue(ctx, CtxEmail, user.Email)
	ctx = context.WithValue(ctx, CtxUsername, user.Username)
	ctx = context.WithValue(ctx, CtxAuthMethod, AuthMethodAPIToken)
	ctx = context.WithValue(ctx, CtxAPITokenScopes, []string(token.Scopes))
	ctx = context.WithValue(ctx, CtxAPITokenID, token.ID)

	// Async update last_used_at. Deliberately detached from the
	// request context so the timestamp write still lands if the
	// client cancels immediately after authenticating — last_used_at
	// should record "the token was presented" regardless of whether
	// the downstream handler completed.
	go func() { // #nosec G118 -- detached by design, see comment above
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tokenRepo.UpdateLastUsed(bgCtx, token.ID) //nolint:errcheck
	}()

	next.ServeHTTP(w, r.WithContext(ctx))
}

// hasScope checks if the token scopes contain at least one of the required scopes.
// Supports wildcard "*" scope.
func hasScope(tokenScopes []string, required []string) bool {
	for _, ts := range tokenScopes {
		if ts == "*" {
			return true
		}
		for _, req := range required {
			if ts == req {
				return true
			}
		}
	}
	return false
}

// HasDomainScope checks if the token has access to a specific domain.
// Returns true if: JWT auth, wildcard scope, dns:read/dns:write, or dns:domain:<domainID>.
func HasDomainScope(ctx context.Context, domainID uuid.UUID, write bool) bool {
	if AuthMethodFromCtx(ctx) != AuthMethodAPIToken {
		return true
	}

	scopes := APITokenScopesFromCtx(ctx)
	requiredAccess := "dns:read"
	if write {
		requiredAccess = "dns:write"
	}

	for _, s := range scopes {
		if s == "*" || s == requiredAccess {
			return true
		}
		// dns:write implies dns:read
		if !write && s == "dns:write" {
			return true
		}
	}
	return hasDomainIDScope(scopes, "dns:domain:", domainID)
}

// hasDomainIDScope reports whether scopes hold prefix followed by
// domainID. Token creation accepts every UUID form understood by Parse,
// so identities are compared rather than their spelling on the wire.
func hasDomainIDScope(scopes []string, prefix string, domainID uuid.UUID) bool {
	for _, s := range scopes {
		if rawID, ok := strings.CutPrefix(s, prefix); ok {
			id, err := uuid.Parse(rawID)
			if err == nil && id == domainID {
				return true
			}
		}
	}
	return false
}

// tokenAllowsRequestIP returns true when remoteAddr falls within any
// of the supplied CIDR ranges. remoteAddr is the raw `RemoteAddr`
// string from *http.Request (typically "host:port"); a malformed
// value or an un-parseable host yields false so an ambiguous origin
// fails closed.
//
// CIDR strings that fail ParseCIDR are skipped individually rather
// than rejecting the whole request — a malformed row in the DB should
// not strand an otherwise-valid token, and the write-side validation
// in api/account already prevents that row from being created. The
// skip keeps the fail-closed semantic: a single bad row narrows the
// effective allowlist rather than widening it.
func tokenAllowsRequestIP(allowed []string, remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		// Some test code (and certain proxies) leave RemoteAddr as a
		// bare host without a port. Treat that as the host directly
		// rather than failing — if it's genuinely malformed, net.ParseIP
		// below will reject it.
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, cidr := range allowed {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
