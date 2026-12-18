package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type WhitelabelHandler struct {
	repo     *repo.WhitelabelRepo
	settings *service.WhitelabelSettingsService
	userRepo *repo.UserRepo
	resolver *service.WhitelabelResolver
}

func NewWhitelabelHandler(db *sql.DB, settings *service.WhitelabelSettingsService) *WhitelabelHandler {
	return &WhitelabelHandler{
		repo:     repo.NewWhitelabelRepo(db),
		settings: settings,
		userRepo: repo.NewUserRepo(db),
		resolver: service.NewWhitelabelResolver(db),
	}
}

// HandleGetEffective returns the effective whitelabel settings for the current user.
// Cascade: own settings → parent (reseller) → owner, gated at each reseller
// level by the feature:whitelabel plan capability (see service.WhitelabelResolver).
func (h *WhitelabelHandler) HandleGetEffective(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	role := mw.RoleFromCtx(r.Context())

	// Look up parent_id from the user record
	var parentID *uuid.UUID
	if role != models.RoleOwner {
		user, err := h.userRepo.FindByID(r.Context(), userID)
		if err == nil && user != nil {
			parentID = user.ParentID
		}
	}

	s, err := h.resolver.EffectiveForUser(r.Context(), userID, role, parentID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "failed to load whitelabel settings")
		return
	}
	if s == nil {
		s = &models.WhitelabelSettings{
			PrimaryColor: "",
		}
	}
	httputil.RespondJSON(w, http.StatusOK, whitelabelResponse{s, logoFrameURL(s)})
}

// HandleGetOwn returns the current user's own whitelabel settings (for editing).
func (h *WhitelabelHandler) HandleGetOwn(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())

	s, err := h.repo.GetByUserID(r.Context(), userID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "failed to load settings")
		return
	}
	if s == nil {
		s = &models.WhitelabelSettings{
			UserID:       userID,
			PrimaryColor: "",
		}
	}
	httputil.RespondJSON(w, http.StatusOK, whitelabelResponse{s, logoFrameURL(s)})
}

// HandleUpsertOwn creates or updates the current user's whitelabel
// settings. The router admits owners and resellers only; the client
// hostname must be a hostname that is not the panel's own and that no
// other user claims.
func (h *WhitelabelHandler) HandleUpsertOwn(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())

	var input models.WhitelabelSettings
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	input.UserID = userID

	s, err := h.settings.Save(r.Context(), &input)
	switch {
	case errors.Is(err, service.ErrInvalidClientHostname):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_client_hostname")
		return
	case errors.Is(err, service.ErrReservedClientHostname):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "client_hostname_reserved")
		return
	case errors.Is(err, repo.ErrWhitelabelHostnameTaken):
		httputil.RespondError(w, http.StatusConflict, "client_hostname_taken")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "save whitelabel settings", "user_id", userID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, whitelabelResponse{s, logoFrameURL(s)})
}
