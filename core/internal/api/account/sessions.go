package account

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// OwnSessions serves a signed-in user's own browser sessions: list and
// revoke. It reads the user from the request context and nothing from the
// account, so it is mounted for every role beside /api/auth/me as well as
// on the account API.
type OwnSessions struct {
	store *redis_store.Store
	audit *service.AuditLogger
}

// NewOwnSessions builds the handler. A nil store means sessions are not
// tracked: the list is empty and a revoke is refused.
func NewOwnSessions(store *redis_store.Store, audit *service.AuditLogger) *OwnSessions {
	return &OwnSessions{store: store, audit: audit}
}

func (h *Handler) ListSessions(w http.ResponseWriter, r *http.Request) {
	NewOwnSessions(h.redis, h.audit).List(w, r)
}

func (h *Handler) RevokeSession(w http.ResponseWriter, r *http.Request) {
	NewOwnSessions(h.redis, h.audit).Revoke(w, r)
}

// List returns every session of the caller that can still refresh, with a
// `current` flag for the caller's own session.
func (s *OwnSessions) List(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		httputil.RespondJSON(w, http.StatusOK, []any{})
		return
	}
	userID := mw.UserIDFromCtx(r.Context())

	sessions, err := s.store.ListSessions(r.Context(), userID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "sessions_list_failed")
		return
	}
	currentID, err := s.store.SessionOf(r.Context(), userID, mw.JTIFromCtx(r.Context()))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "sessions_list_failed")
		return
	}

	type row struct {
		ID         string `json:"id"`
		IP         string `json:"ip"`
		UserAgent  string `json:"user_agent"`
		IssuedAt   string `json:"issued_at"`
		LastSeenAt string `json:"last_seen_at"`
		ExpiresAt  string `json:"expires_at"`
		Current    bool   `json:"current"`
	}
	const layout = "2006-01-02T15:04:05Z"
	out := make([]row, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, row{
			ID:         sess.ID,
			IP:         sess.IP,
			UserAgent:  sess.UserAgent,
			IssuedAt:   sess.CreatedAt.UTC().Format(layout),
			LastSeenAt: sess.LastSeenAt.UTC().Format(layout),
			ExpiresAt:  sess.ExpiresAt.UTC().Format(layout),
			Current:    currentID != "" && sess.ID == currentID,
		})
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

// Revoke ends the session: its refresh token stops working and every access
// token it issued is refused. Cross-user revoke unreachable (userID comes
// from JWT, not URL).
func (s *OwnSessions) Revoke(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "redis_not_configured")
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.RespondError(w, http.StatusBadRequest, "missing_session_id")
		return
	}
	userID := mw.UserIDFromCtx(r.Context())
	if err := s.store.EndSession(r.Context(), userID, id); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "revoke_failed")
		return
	}
	s.audit.Log(r, models.AuditDelete, "session", id, nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}
