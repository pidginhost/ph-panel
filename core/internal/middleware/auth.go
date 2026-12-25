package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type contextKey string

const (
	CtxUserID         contextKey = "user_id"
	CtxRole           contextKey = "user_role"
	CtxEmail          contextKey = "user_email"
	CtxUsername       contextKey = "user_username"
	CtxJTI            contextKey = "user_jti"
	CtxExpiresAt      contextKey = "user_exp"
	CtxSessionVersion contextKey = "session_version"
	CtxActor          contextKey = "session_actor"
)

// ActorFromCtx returns who opened the current session by impersonation, or
// nil. App tokens carry it on, so they end with the actor's access too.
func ActorFromCtx(ctx context.Context) *auth.Actor {
	actor, _ := ctx.Value(CtxActor).(*auth.Actor)
	return actor
}

// HandoffActor captures the authenticated session before the browser
// crosses origins. A later exchange must not adopt a newer session version.
func HandoffActor(ctx context.Context) auth.Actor {
	return auth.Actor{UserID: UserIDFromCtx(ctx), SessionVersion: SessionVersionFromCtx(ctx), Parent: ActorFromCtx(ctx)}
}

// SessionVersionFromCtx carries the authenticated snapshot into app tokens.
func SessionVersionFromCtx(ctx context.Context) int64 {
	v, _ := ctx.Value(CtxSessionVersion).(int64)
	return v
}

// JTIFromCtx returns the access-token jti for the current request,
// or "" when the token was not validated through Authenticator.
// Logout uses this to write the right Redis blocklist key.
func JTIFromCtx(ctx context.Context) string {
	v, _ := ctx.Value(CtxJTI).(string)
	return v
}

// UserIDFromCtx extracts the authenticated user's ID from the request context.
func UserIDFromCtx(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(CtxUserID).(uuid.UUID)
	return id
}

// RoleFromCtx extracts the authenticated user's role from the request context.
func RoleFromCtx(ctx context.Context) string {
	role, _ := ctx.Value(CtxRole).(string)
	return role
}

// EmailFromCtx extracts the authenticated user's email from the request context.
func EmailFromCtx(ctx context.Context) string {
	email, _ := ctx.Value(CtxEmail).(string)
	return email
}

// UsernameFromCtx extracts the authenticated user's username from the request context.
func UsernameFromCtx(ctx context.Context) string {
	username, _ := ctx.Value(CtxUsername).(string)
	return username
}

// Authenticator accepts browser sessions (JWT access tokens) only.
// Every check lives in jwtAuth.authenticate, which APITokenAuthenticator
// also uses for its JWT path, so a session is held to the same rules on
// every route group.
func Authenticator(jwtSecrets []string, users *repo.UserRepo, redis *redis_store.Store) func(http.Handler) http.Handler {
	return jwtAuthenticator(newJWTAuth(jwtSecrets, users, redis))
}

// userFinder loads the user a credential belongs to.
type userFinder interface {
	FindByID(context.Context, uuid.UUID) (*models.User, error)
	ResolveActor(context.Context, *auth.Actor, uuid.UUID) (*models.User, error)
}

// accessTokenBlocklist reports whether an access token's jti was revoked
// by logout or by the sessions page. redis_store.Store implements it.
type accessTokenBlocklist interface {
	IsAccessTokenBlocked(ctx context.Context, userID uuid.UUID, jti string) (bool, error)
}

// jwtAuth validates a browser session. It is the only place an access
// token is accepted, so the signature, expiry, audience, revocation, and
// user checks cannot drift apart between route groups.
type jwtAuth struct {
	secrets   []string
	users     userFinder
	blocklist accessTokenBlocklist
}

// Keep absent backends as nil interfaces; storing a typed nil would bypass
// the nil checks and panic when the backend is called.
func newJWTAuth(secrets []string, users *repo.UserRepo, store *redis_store.Store) jwtAuth {
	a := jwtAuth{secrets: secrets}
	if users != nil {
		a.users = users
	}
	if store != nil {
		a.blocklist = store
	}
	return a
}

func jwtAuthenticator(a jwtAuth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenString := extractBearerToken(r)
			if tokenString == "" {
				http.Error(w, `{"error":"missing or invalid authorization header"}`, http.StatusUnauthorized)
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

// authenticate validates tokenString and returns the request context
// carrying the session identity. On failure it writes the response and
// returns false.
//
// The user is re-read from the database on every request, with no
// caching, and must still exist and be active. A cached lookup with even a
// 10s TTL is a 10s window where a suspended or demoted account keeps its
// access; FindByID on the primary key costs well under 1ms. Role, email,
// and username come from that row, not from the token claims, so a
// privilege downgrade or an email change takes effect on the next request
// instead of when the token expires. The session version must also match:
// a password change invalidates tokens independently of Redis availability.
//
// Logout and revocation end the tracked session before cleaning up its
// access tokens. Both the session and the blocklist are checked, so an
// interrupted cleanup cannot leave a token usable. When Redis fails, the
// database checks still run, so a token a password change invalidated is
// refused as revoked; any other token gets 503, since an unavailable
// revocation check must not revive an ended session.
func (a jwtAuth) authenticate(w http.ResponseWriter, r *http.Request, tokenString string) (context.Context, bool) {
	claims, err := auth.ValidateAccessTokenMulti(a.secrets, tokenString)
	if err != nil {
		http.Error(w, `{"error":"invalid or expired token"}`, http.StatusUnauthorized)
		return nil, false
	}

	var revocationErr error
	if a.blocklist != nil && claims.ID != "" {
		blocked, err := a.blocklist.IsAccessTokenBlocked(r.Context(), claims.UserID, claims.ID)
		if err != nil {
			revocationErr = err
		} else if blocked {
			http.Error(w, `{"error":"token revoked"}`, http.StatusUnauthorized)
			return nil, false
		}
	}

	if a.users == nil {
		http.Error(w, `{"error":"auth backend unavailable"}`, http.StatusServiceUnavailable)
		return nil, false
	}
	user, err := a.users.FindByID(r.Context(), claims.UserID)
	if err != nil {
		http.Error(w, `{"error":"auth backend unavailable"}`, http.StatusServiceUnavailable)
		return nil, false
	}
	if user == nil || user.Status != models.StatusActive {
		http.Error(w, `{"error":"user no longer authorized"}`, http.StatusUnauthorized)
		return nil, false
	}
	if claims.SessionVersion != user.SessionVersion {
		http.Error(w, `{"error":"token revoked"}`, http.StatusUnauthorized)
		return nil, false
	}
	// An impersonated session lasts no longer than the access of the owner
	// or reseller who opened it.
	if claims.Actor != nil {
		actor, err := a.users.ResolveActor(r.Context(), claims.Actor, user.ID)
		if err != nil {
			http.Error(w, `{"error":"auth backend unavailable"}`, http.StatusServiceUnavailable)
			return nil, false
		}
		if actor == nil {
			http.Error(w, `{"error":"token revoked"}`, http.StatusUnauthorized)
			return nil, false
		}
	}
	if revocationErr != nil {
		slog.WarnContext(r.Context(), "auth: session revocation check unavailable",
			"user_id", claims.UserID, "error", revocationErr)
		http.Error(w, `{"error":"auth backend unavailable"}`, http.StatusServiceUnavailable)
		return nil, false
	}

	ctx := r.Context()
	ctx = context.WithValue(ctx, CtxUserID, user.ID)
	ctx = context.WithValue(ctx, CtxRole, user.Role)
	ctx = context.WithValue(ctx, CtxEmail, user.Email)
	ctx = context.WithValue(ctx, CtxUsername, user.Username)
	ctx = context.WithValue(ctx, CtxJTI, claims.ID)
	ctx = context.WithValue(ctx, CtxExpiresAt, claims.ExpiresAt)
	ctx = context.WithValue(ctx, CtxSessionVersion, user.SessionVersion)
	ctx = context.WithValue(ctx, CtxActor, claims.Actor)
	ctx = context.WithValue(ctx, CtxAuthMethod, AuthMethodJWT)
	return ctx, true
}

func extractBearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}
