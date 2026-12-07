package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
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

// A user gets twoFactorMaxAttempts code checks per window across login,
// 2FA disable and backup-code regeneration, so a guesser gets at most 480
// six-digit tries a day. A challenge token lives five minutes, inside one
// window, so it is spent with its user's budget. A correct code clears it.
const twoFactorAttemptWindow = 15 * time.Minute

// twoFactorMaxAttempts is a variable only so the database race tests can
// lift it and send every concurrent request to the code check.
var twoFactorMaxAttempts = 5

// reserveTwoFactorAttempt counts a code check before it runs, so parallel
// guesses share the budget. It writes the refusal and returns false when
// the budget is spent or cannot be checked.
func reserveTwoFactorAttempt(w http.ResponseWriter, r *http.Request, limiter *redis_store.Store, userID uuid.UUID) bool {
	attempts, err := limiter.RecordTwoFactorAttempt(r.Context(), userID, twoFactorAttemptWindow)
	if err != nil {
		slog.ErrorContext(r.Context(), "2fa: attempt limit unavailable", "user_id", userID, "error", err)
		httputil.RespondError(w, http.StatusServiceUnavailable, "2fa_check_unavailable")
		return false
	}
	if attempts > int64(twoFactorMaxAttempts) {
		w.Header().Set("Retry-After", strconv.Itoa(int(twoFactorAttemptWindow.Seconds())))
		httputil.RespondError(w, http.StatusTooManyRequests, "too_many_2fa_attempts")
		return false
	}
	return true
}

// clearTwoFactorAttempts resets the budget after a correct code. A failed
// reset only leaves the user closer to the limit, so it is logged, not
// returned.
func clearTwoFactorAttempts(r *http.Request, limiter *redis_store.Store, userID uuid.UUID) {
	if err := limiter.ResetTwoFactorAttempts(r.Context(), userID); err != nil {
		slog.WarnContext(r.Context(), "2fa: reset attempt limit", "user_id", userID, "error", err)
	}
}

type TwoFactorHandler struct {
	users    *repo.UserRepo
	totp     *repo.TOTPSecretRepo
	attempts *redis_store.Store
	audit    *service.AuditLogger
}

func NewTwoFactorHandler(users *repo.UserRepo, totp *repo.TOTPSecretRepo, attempts *redis_store.Store, audit *service.AuditLogger) *TwoFactorHandler {
	return &TwoFactorHandler{users: users, totp: totp, attempts: attempts, audit: audit}
}

type twoFactorStatusResponse struct {
	Enabled         bool `json:"enabled"`
	BackupCodesLeft int  `json:"backup_codes_left"`
}

type twoFactorSetupResponse struct {
	Secret string `json:"secret"`
	QRCode string `json:"qr_code"`
	URL    string `json:"url"`
}

type twoFactorEnableRequest struct {
	Code string `json:"code"`
}

type twoFactorEnableResponse struct {
	BackupCodes []string `json:"backup_codes"`
}

type twoFactorDisableRequest struct {
	Code string `json:"code"`
}

type twoFactorBackupCodesResponse struct {
	BackupCodes []string `json:"backup_codes"`
}

type twoFactorBackupCodesRequest struct {
	Code string `json:"code"`
}

// HandleGetStatus returns the current 2FA status for the authenticated user.
// @Summary Get 2FA status
// @Tags TwoFactor
// @Produce json
// @Security BearerAuth
// @Success 200 {object} jsonResponse{data=twoFactorStatusResponse}
// @Router /auth/2fa/status [get]
func (h *TwoFactorHandler) HandleGetStatus(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, twoFactorStatusResponse{
		Enabled:         user.TOTPEnabled,
		BackupCodesLeft: len(user.BackupCodes),
	})
}

// HandleSetup generates a new TOTP secret and QR code for the user.
// The secret is sealed with ENCRYPTION_KEY and stored, but not enabled until
// HandleEnable is called. This response is the only place the plaintext
// secret ever leaves the panel; without ENCRYPTION_KEY enrolment is refused
// rather than stored in clear.
// @Summary Setup 2FA
// @Tags TwoFactor
// @Produce json
// @Security BearerAuth
// @Success 200 {object} jsonResponse{data=twoFactorSetupResponse}
// @Failure 400 {object} jsonResponse
// @Router /auth/2fa/setup [post]
func (h *TwoFactorHandler) HandleSetup(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}

	if user.TOTPEnabled {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_already_enabled")
		return
	}

	key, err := auth.GenerateTOTPKey(user.Username)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_setup_failed")
		return
	}

	qrDataURI, err := auth.TOTPKeyToQRDataURI(key)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_setup_failed")
		return
	}

	if err := h.totp.Set(r.Context(), userID, key.Secret()); err != nil {
		if errors.Is(err, repo.ErrTOTPEncryptionNotConfigured) {
			httputil.RespondError(w, http.StatusServiceUnavailable, "encryption_not_configured")
			return
		}
		if errors.Is(err, repo.ErrTOTPAlreadyEnabled) {
			httputil.RespondError(w, http.StatusBadRequest, "2fa_already_enabled")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_setup_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, twoFactorSetupResponse{
		Secret: key.Secret(),
		QRCode: qrDataURI,
		URL:    key.URL(),
	})
}

// HandleEnable verifies a TOTP code and enables 2FA for the user.
// @Summary Enable 2FA
// @Tags TwoFactor
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body twoFactorEnableRequest true "TOTP verification code"
// @Success 200 {object} jsonResponse{data=twoFactorEnableResponse}
// @Failure 400 {object} jsonResponse
// @Failure 401 {object} jsonResponse
// @Router /auth/2fa/enable [post]
func (h *TwoFactorHandler) HandleEnable(w http.ResponseWriter, r *http.Request) {
	var req twoFactorEnableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Code == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "code_required")
		return
	}

	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}

	if user.TOTPEnabled {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_already_enabled")
		return
	}

	plainCodes, hashedCodes, err := auth.GenerateBackupCodes()
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_enable_failed")
		return
	}
	valid, err := h.totp.Enable(r.Context(), userID, req.Code, hashedCodes)
	if errors.Is(err, repo.ErrNoTOTPSecret) {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_setup_required")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_enable_failed")
		return
	}
	if !valid {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_2fa_code")
		return
	}

	h.audit.Log(r, models.AuditEnable, "2fa", userID.String(), nil)

	httputil.RespondJSON(w, http.StatusOK, twoFactorEnableResponse{
		BackupCodes: plainCodes,
	})
}

// HandleDisable verifies a TOTP code and disables 2FA.
// @Summary Disable 2FA
// @Tags TwoFactor
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body twoFactorDisableRequest true "TOTP verification code"
// @Success 200 {object} jsonResponse
// @Failure 401 {object} jsonResponse
// @Router /auth/2fa/disable [post]
func (h *TwoFactorHandler) HandleDisable(w http.ResponseWriter, r *http.Request) {
	var req twoFactorDisableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Code == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "code_required")
		return
	}

	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}

	if !user.TOTPEnabled {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if !reserveTwoFactorAttempt(w, r, h.attempts, userID) {
		return
	}
	// Consume the proof and disable its enrolment in the same write.
	valid, err := h.users.DisableTOTPWithBackupCode(r.Context(), userID, auth.BackupCodeHash(req.Code))
	if err == nil && !valid {
		valid, err = h.totp.Disable(r.Context(), userID, req.Code)
	}
	if errors.Is(err, repo.ErrNoTOTPSecret) {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "2fa_disable_failed")
		return
	}
	if !valid {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_2fa_code")
		return
	}
	clearTwoFactorAttempts(r, h.attempts, userID)

	h.audit.Log(r, models.AuditDisable, "2fa", userID.String(), nil)

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "disabled"})
}

// HandleRegenerateBackupCodes generates new backup codes (requires current TOTP code).
// @Summary Regenerate backup codes
// @Tags TwoFactor
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body twoFactorBackupCodesRequest true "TOTP verification code"
// @Success 200 {object} jsonResponse{data=twoFactorBackupCodesResponse}
// @Failure 401 {object} jsonResponse
// @Router /auth/2fa/backup-codes [post]
func (h *TwoFactorHandler) HandleRegenerateBackupCodes(w http.ResponseWriter, r *http.Request) {
	var req twoFactorBackupCodesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Code == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "code_required")
		return
	}

	userID := mw.UserIDFromCtx(r.Context())
	user, err := h.users.FindByID(r.Context(), userID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}

	if !user.TOTPEnabled {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if !reserveTwoFactorAttempt(w, r, h.attempts, userID) {
		return
	}
	plainCodes, hashedCodes, err := auth.GenerateBackupCodes()
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_codes_failed")
		return
	}
	valid, err := h.totp.RegenerateBackupCodes(r.Context(), userID, req.Code, hashedCodes)
	if errors.Is(err, repo.ErrNoTOTPSecret) {
		httputil.RespondError(w, http.StatusBadRequest, "2fa_not_enabled")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "backup_codes_failed")
		return
	}
	if !valid {
		httputil.RespondError(w, http.StatusUnauthorized, "invalid_2fa_code")
		return
	}
	clearTwoFactorAttempts(r, h.attempts, userID)

	httputil.RespondJSON(w, http.StatusOK, twoFactorBackupCodesResponse{
		BackupCodes: plainCodes,
	})
}
