package reseller

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ListConnections returns all app connections for an account.
// @Summary List app connections
// @Tags Reseller
// @Security BearerAuth
// @Param id path string true "Account ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /reseller/accounts/{id}/connections [get]
func (h *Handler) ListConnections(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}

	conns, err := h.appConns.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "connections_list_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, conns)
}

type setConnectionRequest struct {
	Protocol    string          `json:"protocol"`
	Host        string          `json:"host"`
	Port        int             `json:"port"`
	Username    string          `json:"username"`
	Password    string          `json:"password"`
	RootPath    string          `json:"root_path"`
	ExtraConfig json.RawMessage `json:"extra_config"`
}

// SetConnection creates or updates an app connection for an account.
// The password is encrypted at rest using AES-256-GCM.
// @Summary Set app connection
// @Tags Reseller
// @Security BearerAuth
// @Accept json
// @Param id path string true "Account ID"
// @Param app path string true "App name (file-manager, db-manager, etc.)"
// @Param body body setConnectionRequest true "Connection details"
// @Success 200 {object} httputil.JSONResponse
// @Router /reseller/accounts/{id}/connections/{app} [put]
func (h *Handler) SetConnection(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}
	app := chi.URLParam(r, "app")

	var req setConnectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errors := make(httputil.FieldErrors)
	httputil.ValidateRequired(errors, "protocol", req.Protocol)
	httputil.ValidateRequired(errors, "host", req.Host)
	if _, missing := errors["protocol"]; !missing && !models.ValidAppConnectionProtocol(app, req.Protocol) {
		errors["protocol"] = "not supported for this app"
	}
	if errors.HasErrors() {
		errors.Respond(w)
		return
	}

	// Encrypt password
	var credentialsEnc []byte
	if req.Password != "" && h.config.EncryptionKey != "" {
		credentialsEnc, err = crypto.Encrypt([]byte(req.Password), h.config.EncryptionKey)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "credentials_encrypt_failed")
			return
		}
	}

	extraConfig := req.ExtraConfig
	if extraConfig == nil {
		extraConfig = json.RawMessage(`{}`)
	}

	conn := &models.AppConnection{
		AccountID:      accountID,
		App:            app,
		Protocol:       req.Protocol,
		Host:           req.Host,
		Port:           req.Port,
		Username:       req.Username,
		CredentialsEnc: credentialsEnc,
		RootPath:       req.RootPath,
		ExtraConfig:    extraConfig,
	}

	if err := h.appConns.Upsert(r.Context(), conn); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "connection_save_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "app_connection", app, map[string]string{"account_id": accountID.String()})
	httputil.RespondJSON(w, http.StatusOK, conn)
}

// DeleteConnection removes an app connection for an account.
// @Summary Delete app connection
// @Tags Reseller
// @Security BearerAuth
// @Param id path string true "Account ID"
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /reseller/accounts/{id}/connections/{app} [delete]
func (h *Handler) DeleteConnection(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}
	app := chi.URLParam(r, "app")

	if err := h.appConns.Delete(r.Context(), accountID, app); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "connection_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "app_connection", app, map[string]string{"account_id": accountID.String()})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ListApps returns the app registry for an account.
// @Summary List enabled apps
// @Tags Reseller
// @Security BearerAuth
// @Param id path string true "Account ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /reseller/accounts/{id}/apps [get]
func (h *Handler) ListApps(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}

	entries, err := h.appRegistry.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "apps_list_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, entries)
}

// SetAppEnabled enables or disables an app for an account.
// @Summary Enable/disable app
// @Tags Reseller
// @Security BearerAuth
// @Accept json
// @Param id path string true "Account ID"
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /reseller/accounts/{id}/apps/{app} [put]
func (h *Handler) SetAppEnabled(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}
	app := chi.URLParam(r, "app")

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if err := h.appRegistry.SetEnabled(r.Context(), accountID, app, req.Enabled); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "app_status_update_failed")
		return
	}

	action := models.AuditEnable
	if !req.Enabled {
		action = models.AuditDisable
	}
	h.audit.Log(r, action, "app_registry", app, map[string]string{"account_id": accountID.String()})
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"app":     app,
		"enabled": req.Enabled,
	})
}
