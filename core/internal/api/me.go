package api

import (
	"net/http"

	accountAPI "github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// MeHandler — GET/PUT for the authenticated user's own profile.
// Works for any role (admin, owner, reseller, account). The
// per-role /api/account/profile equivalent stays in place for the
// account SPA, but admins/owners need a path that doesn't go
// through the RoleAccount gate.
type MeHandler struct {
	users   *repo.UserRepo
	updater *accountAPI.OwnProfileUpdater
}

func NewMeHandler(users *repo.UserRepo, sessions *redis_store.Store, audit *service.AuditLogger) *MeHandler {
	return &MeHandler{users: users, updater: accountAPI.NewOwnProfileUpdater(users, sessions, audit)}
}

func (h *MeHandler) Get(w http.ResponseWriter, r *http.Request) {
	user, err := h.users.FindByID(r.Context(), mw.UserIDFromCtx(r.Context()))
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, user)
}

// Update changes the caller's own profile. Changing the login email or
// password needs the current password; see account.OwnProfileUpdater.
func (h *MeHandler) Update(w http.ResponseWriter, r *http.Request) {
	h.updater.ServeHTTP(w, r)
}
