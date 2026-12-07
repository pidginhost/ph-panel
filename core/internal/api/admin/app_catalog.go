package admin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// appPayload is the JSON shape the admin SPA sends when creating or
// updating an app catalog entry. All catalog columns (slug, name,
// version, category, icon, description) are derived from the
// validated Manifest; only Enabled comes from the top-level payload.
type appPayload struct {
	Enabled  *bool                `json:"enabled"`
	Manifest appmanifest.Manifest `json:"manifest"`
}

// ListApps returns all app catalog entries sorted by name.
// @Summary List app catalog entries
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Success 200 {object} api.jsonResponse
// @Router /admin/apps [get]
func (h *Handler) ListApps(w http.ResponseWriter, r *http.Request) {
	rows, err := h.appCatalog.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "list_failed: "+err.Error())
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rows)
}

// CreateApp inserts a new app catalog entry. All catalog columns are
// derived from the validated manifest; enabled defaults to true.
// @Summary Create app catalog entry
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param body body appPayload true "App payload"
// @Success 201 {object} api.jsonResponse
// @Router /admin/apps [post]
func (h *Handler) CreateApp(w http.ResponseWriter, r *http.Request) {
	req, err := decodeAppPayload(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	m := req.Manifest
	if err := m.Validate(); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := models.AppCatalog{
		Slug:        m.Slug,
		Name:        m.Name,
		Version:     m.Version,
		Category:    m.Category,
		Icon:        m.Icon,
		Description: m.Description,
		Enabled:     enabledOrTrue(req.Enabled),
		Manifest:    m,
	}
	if err := h.appCatalog.Create(r.Context(), &rec); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "app_already_exists")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "create_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditCreate, "app", rec.ID.String(), map[string]string{
		"slug": rec.Slug, "version": rec.Version,
	})
	go h.pushAppsAsync()
	httputil.RespondJSON(w, http.StatusCreated, rec)
}

// UpdateApp overwrites all mutable fields of an existing catalog entry.
// Slug and ID are immutable; the manifest is re-validated on every update.
// @Summary Update app catalog entry
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "App ID"
// @Param body body appPayload true "App payload"
// @Success 200 {object} api.jsonResponse
// @Router /admin/apps/{id} [put]
func (h *Handler) UpdateApp(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	existing, err := h.appCatalog.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "find_failed: "+err.Error())
		return
	}
	if existing == nil {
		httputil.RespondError(w, http.StatusNotFound, "not_found")
		return
	}
	req, err := decodeAppPayload(r)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	m := req.Manifest
	if err := m.Validate(); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := models.AppCatalog{
		ID:          existing.ID,
		Slug:        existing.Slug, // slug is immutable after create
		Name:        m.Name,
		Version:     m.Version,
		Category:    m.Category,
		Icon:        m.Icon,
		Description: m.Description,
		Enabled:     enabledOrTrue(req.Enabled),
		Manifest:    m,
	}
	if err := h.appCatalog.Update(r.Context(), &rec); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "update_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "app", rec.ID.String(), map[string]string{
		"slug": rec.Slug, "version": rec.Version,
	})
	go h.pushAppsAsync()
	httputil.RespondJSON(w, http.StatusOK, rec)
}

// DeleteApp removes an app catalog entry. Returns 204 on success,
// 404 when no row matches the given ID.
// @Summary Delete app catalog entry
// @Tags Admin
// @Security BearerAuth
// @Param id path string true "App ID"
// @Success 204
// @Router /admin/apps/{id} [delete]
func (h *Handler) DeleteApp(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	if err := h.appCatalog.Delete(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "delete_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditDelete, "app", id.String(), nil)
	go h.pushAppsAsync()
	w.WriteHeader(http.StatusNoContent)
}

// PushApps triggers a synchronous fan-out of the app catalog to all
// nodes. When no push service is wired (Task 5), it returns 200 with
// {"pushed":0} so the endpoint is safe to call in all deployment modes.
// @Summary Push app catalog to all nodes
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Success 200 {object} api.jsonResponse
// @Router /admin/apps/push [post]
func (h *Handler) PushApps(w http.ResponseWriter, r *http.Request) {
	if h.appPush == nil {
		httputil.RespondJSON(w, http.StatusOK, map[string]any{"pushed": 0})
		return
	}
	ok, errs := h.appPush.PushAll(r.Context())
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	h.audit.Log(r, models.AuditUpdate, "app_push", "fleet", map[string]string{
		"succeeded": strconv.Itoa(ok),
		"failed":    strconv.Itoa(len(errs)),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"success":   len(errs) == 0,
		"succeeded": ok,
		"errors":    out,
	})
}

// pushAppsAsync fires the panel→agent app-catalog fan-out without
// blocking the HTTP response. When appPush is nil (Task 5 not yet
// wired), it is a no-op.
func (h *Handler) pushAppsAsync() {
	if h.appPush == nil {
		return
	}
	ok, errs := h.appPush.PushAll(h.backgroundCtx())
	if len(errs) > 0 {
		slog.Warn("app catalog fan-out had failures", "ok", ok, "errors", errs)
	}
}

func decodeAppPayload(r *http.Request) (*appPayload, error) {
	var req appPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, errors.New("invalid_request_body")
	}
	return &req, nil
}

// enabledOrTrue returns the boolean value pointed to by p, or true
// when p is nil (so Create defaults to enabled=true).
func enabledOrTrue(p *bool) bool {
	if p == nil {
		return true
	}
	return *p
}
