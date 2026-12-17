package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// ListResellers returns a paginated list of resellers.
// @Summary List resellers
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Success 200 {object} api.jsonResponse
// @Router /admin/resellers [get]
func (h *Handler) ListResellers(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellers, total, err := h.users.ListByRole(r.Context(), models.RoleReseller, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "resellers_list_failed")
		return
	}
	httputil.RespondList(w, resellers, pg.Page, pg.PerPage, total)
}

type createResellerRequest struct {
	Username       string     `json:"username"`
	Email          string     `json:"email"`
	Password       string     `json:"password"`
	DisplayName    string     `json:"display_name"`
	PlanID         *uuid.UUID `json:"plan_id"`
	AllowedNodeIDs []string   `json:"allowed_node_ids"`
}

// CreateReseller creates a new reseller user.
// @Summary Create reseller
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param body body createResellerRequest true "Reseller details"
// @Success 201 {object} api.jsonResponse
// @Router /admin/resellers [post]
func (h *Handler) CreateReseller(w http.ResponseWriter, r *http.Request) {
	var req createResellerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errors := make(httputil.FieldErrors)
	httputil.ValidateRequired(errors, "username", req.Username)
	httputil.ValidateRequired(errors, "email", req.Email)
	httputil.ValidateRequired(errors, "password", req.Password)
	httputil.ValidateEmail(errors, "email", req.Email)
	validateResellerPassword(errors, req.Password)
	if req.PlanID == nil {
		errors["plan_id"] = "plan_required"
	}
	if errors.HasErrors() {
		errors.Respond(w)
		return
	}
	if !h.allowListHostsAccounts(w, r, req.AllowedNodeIDs) {
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "password_hash_failed")
		return
	}

	ownerID := mw.UserIDFromCtx(r.Context())
	user := &models.User{
		Email:          req.Email,
		Username:       req.Username,
		PasswordHash:   hash,
		Role:           models.RoleReseller,
		ParentID:       &ownerID,
		PlanID:         req.PlanID,
		DisplayName:    req.DisplayName,
		Status:         models.StatusActive,
		AllowedNodeIDs: req.AllowedNodeIDs,
	}

	if err := h.users.Create(r.Context(), user); err != nil {
		httputil.RespondError(w, http.StatusConflict, "username_already_exists")
		return
	}

	h.audit.Log(r, models.AuditCreate, "reseller", user.ID.String(), map[string]string{"username": user.Username})
	httputil.RespondJSON(w, http.StatusCreated, user)
}

// validateResellerPassword is the login password rule create and update
// share. bcrypt refuses more than 72 bytes, so a longer password is turned
// away here as input instead of failing in the hasher.
func validateResellerPassword(errs httputil.FieldErrors, password string) {
	if utf8.RuneCountInString(password) < 6 {
		errs["password"] = "must be at least 6 characters"
	}
	if len(password) > 72 {
		errs["password"] = "must be at most 72 bytes"
	}
}

// allowListHostsAccounts refuses an allow-list naming a DNS-only node with a
// 409. Entries that are not node ids are left to the database to reject.
func (h *Handler) allowListHostsAccounts(w http.ResponseWriter, r *http.Request, ids []string) bool {
	for _, raw := range ids {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		node, err := h.nodes.FindByID(r.Context(), id)
		if err != nil {
			slog.ErrorContext(r.Context(), "load allow-list node", "node_id", id, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "node_lookup_failed")
			return false
		}
		if node != nil && node.NodeType == models.NodeTypeDNSOnly {
			httputil.RespondError(w, http.StatusConflict, models.ErrNodeDNSOnly.Error())
			return false
		}
	}
	return true
}

// GetReseller returns a single reseller by ID.
// @Summary Get reseller
// @Tags Admin
// @Security BearerAuth
// @Param id path string true "Reseller ID"
// @Success 200 {object} api.jsonResponse
// @Router /admin/resellers/{id} [get]
func (h *Handler) GetReseller(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	user, err := h.users.FindByID(r.Context(), id)
	if err != nil || user == nil || user.Role != models.RoleReseller {
		httputil.RespondError(w, http.StatusNotFound, "reseller_not_found")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, user)
}

type updateResellerRequest struct {
	Email          string     `json:"email"`
	DisplayName    string     `json:"display_name"`
	Status         string     `json:"status"`
	PlanID         *uuid.UUID `json:"plan_id"`
	AllowedNodeIDs *[]string  `json:"allowed_node_ids"`
	// Password, when set, replaces the reseller's login password and ends
	// their sessions.
	Password string `json:"password"`
}

// UpdateReseller updates a reseller's details.
// @Summary Update reseller
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Param id path string true "Reseller ID"
// @Success 200 {object} api.jsonResponse
// @Router /admin/resellers/{id} [put]
func (h *Handler) UpdateReseller(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	var req updateResellerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	var passwordHash string
	if req.Password != "" {
		fieldErrs := make(httputil.FieldErrors)
		validateResellerPassword(fieldErrs, req.Password)
		if fieldErrs.HasErrors() {
			fieldErrs.Respond(w)
			return
		}
		passwordHash, err = auth.HashPassword(req.Password)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "password_hash_failed")
			return
		}
	}

	change := repo.ResellerChange{
		Email: req.Email, DisplayName: req.DisplayName, Status: req.Status,
		PlanID: req.PlanID, PasswordHash: passwordHash,
	}
	if req.AllowedNodeIDs != nil {
		if !h.allowListHostsAccounts(w, r, *req.AllowedNodeIDs) {
			return
		}
		change.AllowedNodeIDs = *req.AllowedNodeIDs
	}

	user, err := h.users.UpdateReseller(r.Context(), id, change)
	if err != nil {
		slog.ErrorContext(r.Context(), "update reseller", "reseller_id", id, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "reseller_update_failed")
		return
	}
	if user == nil {
		httputil.RespondError(w, http.StatusNotFound, "reseller_not_found")
		return
	}
	if passwordHash != "" && h.redis != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if err := h.redis.RevokeAllSessions(ctx, id); err != nil {
			slog.ErrorContext(ctx, "reseller: sessions invalidated but Redis cleanup failed", "reseller_id", id, "error", err)
		}
	}

	h.audit.Log(r, models.AuditUpdate, "reseller", id.String(), map[string]bool{"password_changed": passwordHash != ""})
	httputil.RespondJSON(w, http.StatusOK, user)
}

// GetResellerWhitelabel returns whitelabel settings for a reseller.
func (h *Handler) GetResellerWhitelabel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	user, err := h.users.FindByID(r.Context(), id)
	if err != nil || user == nil || user.Role != models.RoleReseller {
		httputil.RespondError(w, http.StatusNotFound, "reseller_not_found")
		return
	}

	s, err := h.whitelabel.GetByUserID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "failed to load whitelabel settings")
		return
	}
	if s == nil {
		s = &models.WhitelabelSettings{UserID: id}
	}
	httputil.RespondJSON(w, http.StatusOK, s)
}

// UpdateResellerWhitelabel updates whitelabel settings for a reseller.
func (h *Handler) UpdateResellerWhitelabel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	user, err := h.users.FindByID(r.Context(), id)
	if err != nil || user == nil || user.Role != models.RoleReseller {
		httputil.RespondError(w, http.StatusNotFound, "reseller_not_found")
		return
	}

	var input models.WhitelabelSettings
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	input.UserID = id

	s, err := h.wlSettings.Save(r.Context(), &input)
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
		slog.ErrorContext(r.Context(), "save reseller whitelabel settings", "reseller_id", id, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "failed to save whitelabel settings")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "reseller_whitelabel", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, s)
}

// DeleteReseller soft-deletes a reseller (sets status to deleted).
// @Summary Delete reseller
// @Tags Admin
// @Security BearerAuth
// @Param id path string true "Reseller ID"
// @Success 200 {object} api.jsonResponse
// @Router /admin/resellers/{id} [delete]
func (h *Handler) DeleteReseller(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	user, err := h.users.FindByID(r.Context(), id)
	if err != nil || user == nil || user.Role != models.RoleReseller {
		httputil.RespondError(w, http.StatusNotFound, "reseller_not_found")
		return
	}

	user.Status = models.StatusDeleted
	if err := h.users.Update(r.Context(), user); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "reseller_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "reseller", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
