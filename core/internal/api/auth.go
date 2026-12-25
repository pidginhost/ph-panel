package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type AuthHandler struct {
	users    *repo.UserRepo
	totp     *repo.TOTPSecretRepo
	accounts *repo.AccountRepo
	redis    *redis_store.Store
	config   *config.Config
	audit    *service.AuditLogger
}

func NewAuthHandler(users *repo.UserRepo, totp *repo.TOTPSecretRepo, accounts *repo.AccountRepo, redis *redis_store.Store, cfg *config.Config, audit *service.AuditLogger) *AuthHandler {
	return &AuthHandler{users: users, totp: totp, accounts: accounts, redis: redis, config: cfg, audit: audit}
}

const (
	loginMaxFailures = 5
	loginLockout     = time.Minute
)

// unknownUserHash is a password hash no user has.
var unknownUserHash = sync.OnceValue(func() string {
	hash, err := auth.HashPassword(uuid.NewString())
	if err != nil {
		slog.Error("auth: hash for unknown usernames", "error", err)
	}
	return hash
})

// loginIP returns the client key for the login failure counter: the
// IPv4 address or the IPv6 /64. The TrustedRealIP middleware has already
// mutated r.RemoteAddr to the X-Forwarded-For value when the edge proxy
// is in the trusted-proxies list, so this lands on the correct client
// for both direct and proxied deployments.
func loginIP(r *http.Request) string {
	return mw.RateLimitKey(r.RemoteAddr)
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// tokenResponse is the JSON shape of a successful login. NOTE on
// CSRF: tokens are returned in the response body, persisted by
// the SPA in localStorage, and re-sent on every request via the
// Authorization: Bearer header. NEVER move the access/refresh
// tokens to cookies without first wiring CSRF protection (double-
// submit cookie or origin check); the current Bearer-only design
// is what makes the admin/account SPAs immune to CSRF without an
// explicit middleware. The webmail app uses cookies + CSRF
// because it doesn't have a local-storage SPA layer to lean on.
type tokenResponse struct {
	AccessToken  string       `json:"access_token"`
	RefreshToken string       `json:"refresh_token"`
	User         *models.User `json:"user"`
}

type twoFactorChallengeResponse struct {
	Requires2FA    bool   `json:"requires_2fa"`
	ChallengeToken string `json:"challenge_token"`
}

type verify2FARequest struct {
	ChallengeToken string `json:"challenge_token"`
	Code           string `json:"code"`
}

// HandleLogin authenticates a user with email and password.
// If 2FA is enabled, returns a challenge token instead of full auth tokens.
func (h *AuthHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Username == "" || req.Password == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "username_password_required")
		return
	}

	// The attempt counts before the password check, so parallel guesses
	// cannot pass the limit. Sessions need Redis too, so refusing while it
	// is down loses no login.
	ip := loginIP(r)
	allowed, err := h.redis.ReserveLoginAttempt(r.Context(), ip, req.Username, loginMaxFailures, loginLockout)
	if err != nil {
		slog.ErrorContext(r.Context(), "auth: login limit unavailable", "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !allowed {
		httputil.RespondError(w, http.StatusTooManyRequests,
			"too many failed attempts; try again in a minute")
		return
	}

	user, err := h.users.FindByUsername(r.Context(), req.Username)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	// An unknown username costs the same check as a known one, so the
	// answer time does not tell which usernames exist.
	passwordHash := unknownUserHash()
	if user != nil {
		passwordHash = user.PasswordHash
	}
	if !auth.CheckPassword(passwordHash, req.Password) || user == nil || strings.HasSuffix(user.Email, "@service.invalid") {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	// Only a caller who knows the password learns that the account is
	// suspended, so the answer cannot be used to probe usernames. A
	// correct password is not a failure and does not count.
	if user.Status != models.StatusActive {
		if err := h.redis.ReleaseLoginAttempt(r.Context(), ip, req.Username); err != nil {
			slog.WarnContext(r.Context(), "auth: release login attempt", "error", err)
		}
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
		return
	}
	if err := h.redis.ResetLoginFailures(r.Context(), ip, req.Username); err != nil {
		slog.WarnContext(r.Context(), "auth: reset login failures", "error", err)
	}

	// If 2FA is enabled, return a challenge token instead of full tokens
	if user.TOTPEnabled {
		challengeToken, err := auth.GenerateTwoFactorToken(h.config.JWTSecret, user.ID, user.SessionVersion)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
			return
		}
		httputil.RespondJSON(w, http.StatusOK, twoFactorChallengeResponse{
			Requires2FA:    true,
			ChallengeToken: challengeToken,
		})
		return
	}

	h.issueTokens(w, r, user)
}

// HandleVerify2FA completes login by validating a TOTP code against a challenge token.
func (h *AuthHandler) HandleVerify2FA(w http.ResponseWriter, r *http.Request) {
	var req verify2FARequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.ChallengeToken == "" || req.Code == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "challenge_token_code_required")
		return
	}

	claims, err := auth.ValidateTwoFactorTokenMulti(h.config.JWTSecrets(), req.ChallengeToken)
	if err != nil {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_challenge_token")
		return
	}

	user, err := h.users.FindByID(r.Context(), claims.UserID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusUnauthorized, "user_not_found")
		return
	}

	if user.Status != models.StatusActive {
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
		return
	}

	if !user.TOTPEnabled {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if claims.SessionVersion != user.SessionVersion {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_challenge_token")
		return
	}
	// A correct password clears the user's login failures, so the code
	// guesses it unlocks are counted per user instead.
	if !reserveTwoFactorAttempt(w, r, h.redis, user.ID) {
		return
	}

	// Recovery codes must work even when the TOTP key cannot be decrypted.
	consumed, err := h.users.ConsumeBackupCode(r.Context(), user.ID, auth.BackupCodeHash(req.Code))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if consumed {
		clearTwoFactorAttempts(r, h.redis, user.ID)
		h.issueTokens(w, r, user)
		return
	}

	valid, err := h.totp.VerifyCode(r.Context(), user.ID, req.Code, true)
	if errors.Is(err, repo.ErrNoTOTPSecret) {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if valid {
		clearTwoFactorAttempts(r, h.redis, user.ID)
		h.issueTokens(w, r, user)
		return
	}

	httputil.RespondError(w, http.StatusUnauthorized, "invalid_2fa_code")
}

// sessionTokens mints an access and refresh token pair for browser
// session sessionID. actor is who opened it by impersonation, or nil.
func (h *AuthHandler) sessionTokens(user *models.User, sessionID string, actor *auth.Actor) (access, refresh string, at redis_store.AccessToken, err error) {
	access, err = auth.GenerateActorAccessToken(
		h.config.JWTSecret, h.config.JWTAccessTTL,
		user.ID, user.Email, user.Username, user.Role, user.SessionVersion, actor,
	)
	if err != nil {
		return "", "", at, err
	}
	refresh, err = auth.GenerateActorRefreshToken(
		h.config.JWTSecret, h.config.JWTRefreshTTL, user.ID, user.SessionVersion, sessionID, actor,
	)
	if err != nil {
		return "", "", at, err
	}
	claims, err := auth.ValidateAccessToken(h.config.JWTSecret, access)
	if err != nil {
		return "", "", at, err
	}
	return access, refresh, redis_store.AccessToken{JTI: claims.ID, ExpiresAt: claims.ExpiresAt.Time}, nil
}

// sessionSeen describes session sessionID as this sign-in or refresh
// sees it.
func (h *AuthHandler) sessionSeen(r *http.Request, sessionID string) redis_store.Session {
	now := time.Now()
	return redis_store.Session{
		ID:         sessionID,
		IP:         clientIP(r),
		UserAgent:  truncateUA(r.Header.Get("User-Agent")),
		CreatedAt:  now,
		LastSeenAt: now,
		ExpiresAt:  now.Add(h.config.JWTRefreshTTL),
	}
}

// issueTokens signs user in on a new browser session. The session, its
// refresh token and the access token record are stored together; without
// them the session could not be listed, refreshed or revoked, so a store
// failure fails the sign-in.
func (h *AuthHandler) issueTokens(w http.ResponseWriter, r *http.Request, user *models.User) {
	sessionID := uuid.NewString()
	accessToken, refreshToken, access, err := h.sessionTokens(user, sessionID, nil)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return
	}
	if err := h.redis.StartSession(r.Context(), user.ID, h.sessionSeen(r, sessionID), access, redis_store.HashToken(refreshToken)); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "session_store_failed")
		return
	}

	h.users.UpdateLastLogin(r.Context(), user.ID) //nolint:errcheck

	h.audit.LogAs(r, user.ID, user.Role, models.AuditLogin, "session", user.ID.String(), map[string]string{"username": user.Username})

	httputil.RespondJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		User:         user,
	})
}

type impersonationHandoffRequest struct {
	Code string `json:"code"`
}

type impersonationHandoffResponse struct {
	AccessToken  string       `json:"access_token"`
	RefreshToken string       `json:"refresh_token"`
	User         *models.User `json:"user"`
	// ReturnURL is where the account SPA sends the operator's browser
	// when they stop impersonating: the origin of their own management
	// UI, where their session is still live. Owners manage from the
	// admin SPA, resellers from the account SPA, so the URL depends on
	// the actor's role.
	ReturnURL string `json:"return_url"`
}

// HandleImpersonationHandoff exchanges a one-time impersonation code for
// a tenant session. The owner/reseller impersonate endpoints mint the
// code; the account SPA (a different origin from the admin SPA) calls
// this to assume the tenant identity. The endpoint is unauthenticated by
// design — the single-use, short-lived code IS the capability — and is
// covered by the same per-IP rate limiter as every other route.
func (h *AuthHandler) HandleImpersonationHandoff(w http.ResponseWriter, r *http.Request) {
	var req impersonationHandoffRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	actorID, targetID, ok, err := impersonation.Consume(r.Context(), h.redis, req.Code)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "handoff_failed")
		return
	}
	if !ok {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_handoff_code")
		return
	}

	actor, err := h.users.FindByID(r.Context(), actorID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "handoff_failed")
		return
	}
	if actor == nil || actor.Status != models.StatusActive || (actor.Role != models.RoleOwner && actor.Role != models.RoleReseller) {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_handoff_code")
		return
	}

	user, err := h.users.FindByID(r.Context(), targetID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "handoff_failed")
		return
	}
	if user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}
	if user.Status == models.StatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}
	if user.Status != models.StatusActive {
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
		return
	}

	if actor.Role == models.RoleReseller {
		account, err := h.accounts.FindByUserID(r.Context(), user.ID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "handoff_failed")
			return
		}
		if account == nil || account.Status == models.StatusDeleted || account.ResellerID != actor.ID {
			httputil.RespondError(w, http.StatusUnauthorized, "invalid_handoff_code")
			return
		}
		if account.EffectiveStatus() != models.StatusActive {
			httputil.RespondError(w, http.StatusForbidden, "account_suspended")
			return
		}
	}

	// Pick the origin to return the operator to when they stop. Owners
	// manage from the admin SPA; resellers manage from the account SPA.
	adminURL := strings.TrimRight(h.config.AdminPublicURL, "/")
	if adminURL == "" {
		adminURL = strings.TrimRight(h.config.PublicURL, "/")
	}
	accountURL := strings.TrimRight(h.config.AccountPublicURL, "/")
	returnURL := adminURL
	if actor.Role == models.RoleReseller {
		if accountURL == "" {
			httputil.RespondError(w, http.StatusServiceUnavailable, "account_url_not_configured")
			return
		}
		returnURL = accountURL
	} else if adminURL == "" {
		httputil.RespondError(w, http.StatusServiceUnavailable, "admin_url_not_configured")
		return
	}

	// Start a real session for the impersonated user so it behaves like a
	// login: it can refresh, shows up in the session list, and can be
	// revoked there.
	sessionID := uuid.NewString()
	accessToken, refreshToken, access, err := h.sessionTokens(user, sessionID,
		&auth.Actor{UserID: actor.ID, SessionVersion: actor.SessionVersion})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return
	}
	if err := h.redis.StartSession(r.Context(), user.ID, h.sessionSeen(r, sessionID), access, redis_store.HashToken(refreshToken)); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "session_store_failed")
		return
	}

	// Audit the completed impersonation against the actor (owner /
	// reseller) who minted the code. The impersonation start was logged
	// with full request context at mint time; this records the consume.
	h.audit.LogAs(r, actorID, actor.Role, "impersonate.handoff", "user", user.ID.String(), map[string]string{"username": user.Username})

	httputil.RespondJSON(w, http.StatusOK, impersonationHandoffResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		User:         user,
		ReturnURL:    returnURL,
	})
}

// clientIP returns the address shown for a session. The TrustedRealIP
// middleware has already put the client's address in RemoteAddr when the
// request came through a trusted proxy; reading X-Forwarded-For here would
// let anyone choose the address the account owner sees.
func clientIP(r *http.Request) string {
	if r.RemoteAddr == "" {
		return ""
	}
	// Strip the port; SplitHostPort errors on missing port (rare
	// in tests). Fall back to the raw value.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// truncateUA caps the User-Agent string at 200 chars so a giant
// custom UA doesn't bloat Redis values. The session display
// truncates further on the SPA; this is a coarse server-side
// guard against pathological inputs.
func truncateUA(ua string) string {
	const maxLen = 200
	if len(ua) <= maxLen {
		return ua
	}
	return ua[:maxLen]
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// HandleRefresh rotates a refresh token, returning new access + refresh tokens.
// A refresh token is single-use and belongs to one browser session; it is
// refused once its session was revoked or logged out. Presenting one that
// was already used ends its session.
func (h *AuthHandler) HandleRefresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.RefreshToken == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "refresh_token_required")
		return
	}

	// Validate the refresh token JWT
	claims, err := auth.ValidateRefreshTokenMulti(h.config.JWTSecrets(), req.RefreshToken)
	if err != nil {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_refresh_token")
		return
	}
	// A token minted before refresh tokens named their session cannot be
	// revoked with one, so it is refused and the user signs in again.
	if claims.SessionID == "" {
		httputil.RespondError(w, http.StatusUnauthorized, "refresh_token_revoked")
		return
	}

	// Load user
	user, err := h.users.FindByID(r.Context(), claims.UserID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusUnauthorized, "user_not_found")
		return
	}
	if user.Status != models.StatusActive {
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
		return
	}
	if claims.SessionVersion != user.SessionVersion {
		httputil.RespondError(w, http.StatusUnauthorized, "refresh_token_revoked")
		return
	}

	if claims.Actor != nil {
		may, err := h.mayImpersonate(r.Context(), *claims.Actor, user.ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "auth: check impersonating user", "actor_id", claims.Actor.UserID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if !may {
			httputil.RespondError(w, http.StatusUnauthorized, "refresh_token_revoked")
			return
		}
	}

	// Rotate within the same session, so the session list and a later
	// revoke still cover the tokens issued here, and the list shows this
	// refresh as the session's latest activity.
	accessToken, newRefreshToken, access, err := h.sessionTokens(user, claims.SessionID, claims.Actor)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return
	}
	rotation, err := h.redis.RotateSession(r.Context(), user.ID, h.sessionSeen(r, claims.SessionID), access,
		redis_store.HashToken(req.RefreshToken), redis_store.HashToken(newRefreshToken))
	if rotation == redis_store.RotationReused {
		slog.WarnContext(r.Context(), "auth: refresh token reused, session ended",
			"user_id", user.ID, "session_id", claims.SessionID)
		h.audit.LogAs(r, user.ID, user.Role, models.AuditDelete, "session", claims.SessionID,
			map[string]string{"reason": "refresh_token_reused"})
	}
	switch {
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "session_store_failed")
		return
	case rotation == redis_store.RotationReused:
		httputil.RespondError(w, http.StatusUnauthorized, "refresh_token_reused")
		return
	case rotation != redis_store.Rotated:
		httputil.RespondError(w, http.StatusUnauthorized, "refresh_token_revoked")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  accessToken,
		RefreshToken: newRefreshToken,
		User:         user,
	})
}

// mayImpersonate reports whether actor may still hold a session of userID:
// a reseller must also still own the account.
func (h *AuthHandler) mayImpersonate(ctx context.Context, actor auth.Actor, userID uuid.UUID) (bool, error) {
	actorUser, err := h.users.FindByID(ctx, actor.UserID)
	if err != nil || !actor.Valid(actorUser) {
		return false, err
	}
	if actorUser.Role == models.RoleOwner {
		return true, nil
	}
	account, err := h.accounts.FindByUserID(ctx, userID)
	if err != nil {
		return false, err
	}
	return account != nil && account.ResellerID == actorUser.ID, nil
}

// HandleLogout ends the browser session of the refresh token in the body
// and of the access token in the Authorization header: the refresh token
// stops working and every access token the session issued is refused.
func (h *AuthHandler) HandleLogout(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	var failed error
	if req.RefreshToken != "" {
		claims, err := auth.ValidateRefreshTokenMulti(h.config.JWTSecrets(), req.RefreshToken)
		if err == nil {
			failed = h.redis.EndSession(r.Context(), claims.UserID, claims.SessionID)
			h.audit.LogAs(r, claims.UserID, "", models.AuditLogout, "session", claims.UserID.String(), nil)
		}
	}

	// The access token is in the Authorization header; without it the
	// session still ends through its refresh token. Blocking its jti
	// directly also covers a token with no tracking record.
	if hdr := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(hdr), "bearer ") {
		access := strings.TrimSpace(hdr[7:])
		if claims, err := auth.ValidateAccessTokenMulti(h.config.JWTSecrets(), access); err == nil {
			ttl := time.Until(claims.ExpiresAt.Time)
			if ttl > 0 && claims.ID != "" {
				sessionID, err := h.redis.SessionOf(r.Context(), claims.UserID, claims.ID)
				failed = errors.Join(failed, err,
					h.redis.BlockAccessToken(r.Context(), claims.ID, ttl),
					h.redis.EndSession(r.Context(), claims.UserID, sessionID))
			}
		}
	}
	if failed != nil {
		slog.ErrorContext(r.Context(), "auth: logout could not end the session", "error", failed)
		httputil.RespondError(w, http.StatusInternalServerError, "logout_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "logged out"})
}
