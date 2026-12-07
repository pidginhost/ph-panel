package account

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// ownProfileStore is the user persistence a profile change needs.
type ownProfileStore interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.User, error)
	UpdateOwnProfile(ctx context.Context, id uuid.UUID, c repo.OwnProfileChange) (bool, error)
}

// sessionRevoker ends a user's sessions.
type sessionRevoker interface {
	RevokeAllSessions(ctx context.Context, userID uuid.UUID) error
	RevokeOtherSessions(ctx context.Context, userID uuid.UUID, keepJTI string) error
	RecordCredentialAttempt(ctx context.Context, userID uuid.UUID, window time.Duration) (int64, error)
}

type auditRecorder interface {
	Log(r *http.Request, action, resourceType, resourceID string, details any)
}

// OwnProfileUpdater serves a signed-in user's change to their own
// profile. PUT /api/account/profile (tenants) and PUT /api/auth/me (every
// role) both use it, so the login email and password are guarded the same
// way whichever route a session reaches.
type OwnProfileUpdater struct {
	users    ownProfileStore
	sessions sessionRevoker
	audit    auditRecorder
}

// NewOwnProfileUpdater builds the updater. Credential edits require a
// session store to enforce the shared password-check limit.
func NewOwnProfileUpdater(users *repo.UserRepo, sessions *redis_store.Store, audit *service.AuditLogger) *OwnProfileUpdater {
	u := &OwnProfileUpdater{users: users, audit: audit}
	if sessions != nil {
		u.sessions = sessions
	}
	return u
}

type ownProfileRequest struct {
	DisplayName     string `json:"display_name"`
	Email           string `json:"email"`
	Password        string `json:"password"`
	CurrentPassword string `json:"current_password"`
}

// ServeHTTP applies the change and answers with the updated user.
//
// Changing the login email or password needs the caller's current
// password, so a stolen session alone cannot take the account over. A
// display-name change does not. A refused request leaves the profile as it
// was: every check runs before the single write.
//
// A password change ends every session the user holds, this one
// included. Refresh tokens are not tied to a browser, so the panel cannot
// keep this browser's refresh token while dropping a copy an attacker
// holds; the SPA signs the user out after the change. The database write
// increments the session version atomically with the password, invalidating
// even tokens issued by an in-flight login or refresh with an old snapshot.
// Redis cleanup is best-effort; a failure cannot revive old credentials.
//
// An email change ends every other session and keeps this one. Redis is
// the only record of those sessions, so they end before the write, and an
// email change that cannot end them is refused.
//
// There is no email verification: the panel has no mail sender, so an
// email change takes effect at once and the old address is not notified.
func (u *OwnProfileUpdater) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())

	var req ownProfileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	user, err := u.users.FindByID(r.Context(), userID)
	if err != nil {
		slog.ErrorContext(r.Context(), "profile: load user", "user_id", userID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "user_lookup_failed")
		return
	}
	if user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}

	emailChanged := req.Email != "" && req.Email != user.Email
	passwordChanged := req.Password != ""
	change := repo.OwnProfileChange{}
	if req.DisplayName != "" {
		change.DisplayName = req.DisplayName
	}

	if emailChanged || passwordChanged {
		if req.CurrentPassword == "" {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "current_password_required")
			return
		}
		if u.sessions == nil {
			httputil.RespondError(w, http.StatusServiceUnavailable, "credential_check_unavailable")
			return
		}
		// Count before bcrypt so concurrent guesses and alternate routes
		// share the same budget, including successful password checks.
		attempts, err := u.sessions.RecordCredentialAttempt(r.Context(), userID, time.Minute)
		if err != nil {
			slog.ErrorContext(r.Context(), "profile: password check limit unavailable", "user_id", userID, "error", err)
			httputil.RespondError(w, http.StatusServiceUnavailable, "credential_check_unavailable")
			return
		}
		if attempts > 5 {
			w.Header().Set("Retry-After", "60")
			httputil.RespondError(w, http.StatusTooManyRequests, "credential_check_limited")
			return
		}
		if !auth.CheckPassword(user.PasswordHash, req.CurrentPassword) {
			httputil.RespondError(w, http.StatusForbidden, "invalid_current_password")
			return
		}
		change.ExpectPasswordHash = user.PasswordHash
	}
	if emailChanged {
		change.Email = req.Email
	}
	if passwordChanged {
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			slog.ErrorContext(r.Context(), "profile: hash password", "user_id", userID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "password_hash_failed")
			return
		}
		change.PasswordHash = hash
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if emailChanged && !passwordChanged {
		if err := u.sessions.RevokeOtherSessions(ctx, userID, mw.JTIFromCtx(r.Context())); err != nil {
			slog.ErrorContext(ctx, "profile: end other sessions before email change", "user_id", userID, "error", err)
			httputil.RespondError(w, http.StatusServiceUnavailable, "session_revoke_failed")
			return
		}
	}
	updated, err := u.users.UpdateOwnProfile(ctx, userID, change)
	if err != nil {
		slog.ErrorContext(ctx, "profile: update", "user_id", userID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "profile_update_failed")
		return
	}
	if !updated {
		if change.ExpectPasswordHash != "" {
			// The password changed between the check and the write.
			httputil.RespondError(w, http.StatusForbidden, "invalid_current_password")
			return
		}
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}
	u.audit.Log(r, models.AuditUpdate, "profile", userID.String(), map[string]bool{
		"email_changed":    emailChanged,
		"password_changed": passwordChanged,
	})

	if passwordChanged {
		if err := u.sessions.RevokeAllSessions(ctx, userID); err != nil {
			slog.ErrorContext(ctx, "profile: sessions invalidated but Redis cleanup failed", "user_id", userID, "error", err)
		}
	}

	if change.DisplayName != "" {
		user.DisplayName = change.DisplayName
	}
	if change.Email != "" {
		user.Email = change.Email
	}
	httputil.RespondJSON(w, http.StatusOK, user)
}
