package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// ListApps returns the apps enabled for this account.
// @Summary List enabled apps
// @Tags Account
// @Security BearerAuth
// @Success 200 {object} httputil.JSONResponse
// @Router /account/apps [get]
func (h *Handler) ListApps(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())

	// Get app registry entries
	entries, err := h.appReg.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "apps_list_failed")
		return
	}

	// If no explicit registry, fall back to plan's apps_enabled
	if len(entries) == 0 {
		account, _ := h.accounts.FindByID(r.Context(), accountID)
		if account != nil && account.PlanID != nil {
			plan, _ := h.plans.FindByID(r.Context(), *account.PlanID)
			if plan != nil {
				var apps []map[string]interface{}
				for _, app := range plan.AppsEnabled {
					if strings.HasPrefix(app, "feature:") {
						continue
					}
					apps = append(apps, map[string]interface{}{
						"app":     app,
						"enabled": true,
					})
				}
				httputil.RespondJSON(w, http.StatusOK, apps)
				return
			}
		}
	}

	httputil.RespondJSON(w, http.StatusOK, entries)
}

// GetAppSession generates a bootstrap token for launching an app.
// @Summary Get app session
// @Tags Account
// @Security BearerAuth
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/apps/{app}/session [get]
func (h *Handler) GetAppSession(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	userID := mw.UserIDFromCtx(r.Context())
	appName := chi.URLParam(r, "app")
	if mw.AccountKindFromCtx(r.Context()) == models.KindStatic && appName != "file-manager" {
		httputil.RespondError(w, http.StatusConflict, "not_available_on_static")
		return
	}

	// Every panel URL in a launch token comes from configuration, never from
	// the request Host: the app servers send a fresh panel bearer token to
	// panel_url, and origin_panel_url becomes the app's "Back to Panel" link.
	// Apps launch from the account SPA, so both use its public origin.
	panelURL, err := h.config.AccountOrigin()
	if err != nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "account_url_invalid")
		return
	}
	if panelURL == "" {
		httputil.RespondError(w, http.StatusServiceUnavailable, "account_url_not_configured")
		return
	}

	var credentials map[string]interface{}

	if appName == "dns-manager" {
		// DNS is managed locally by core — use the panel adapter pointing at ourselves.
		// Generate a short-lived access token the DNS manager can use to call back.
		panelToken, ok := h.panelToken(w, r)
		if !ok {
			return
		}

		credentials = map[string]interface{}{
			"provider":  "panel",
			"panel_url": panelURL,
			"api_token": panelToken,
		}
	} else {
		// Other apps — look up the stored connection
		conn, err := h.appConns.FindByAccountAndApp(r.Context(), accountID, appName)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "connection_lookup_failed")
			return
		}
		// Rows stored before the protocol allowlist existed, such as the old
		// "sftp" file manager default, are ignored so the launch takes the
		// same path as an account with no stored connection. Nothing from
		// the refused row reaches the token.
		if conn != nil && !models.ValidAppConnectionProtocol(appName, conn.Protocol) {
			slog.WarnContext(r.Context(), "app launch ignored stored connection: protocol not allowed for app",
				"account_id", accountID, "connection_id", conn.ID, "app", conn.App, "protocol", conn.Protocol)
			conn = nil
		}

		// Fall back to protocol=agent for file-manager and
		// db-manager when no explicit connection is configured.
		// Both services run on the panel VM and proxy ops to the
		// tenant's agent over the existing mTLS channel — no
		// per-tenant SFTP/FTP/MySQL credentials needed. Webmail
		// is in the same bucket: the IMAP/SMTP login is initiated
		// inside the webmail SPA itself with the tenant's mailbox
		// credentials, so the panel just needs to hand back an
		// app_url and minimal "you are signed-in to the panel"
		// metadata. Other apps without a connection still 404 to
		// keep their explicit connection contract.
		if conn == nil && (appName == "file-manager" || appName == "db-manager" || appName == "webmail") {
			panelToken, ok := h.panelToken(w, r)
			if !ok {
				return
			}
			credentials = map[string]interface{}{
				"protocol":  "agent",
				"panel_url": panelURL,
				"api_token": panelToken,
			}
		} else if conn == nil {
			httputil.RespondError(w, http.StatusNotFound, "no_app_connection")
			return
		} else {
			var password string
			if conn.CredentialsEnc != nil && h.encKeyring.Configured() {
				decrypted, err := h.encKeyring.Decrypt(conn.CredentialsEnc)
				if err != nil {
					httputil.RespondError(w, http.StatusInternalServerError, "credentials_decrypt_failed")
					return
				}
				password = string(decrypted)
			}

			credentials = storedConnectionCredentials(appName, conn, password)
			if err := mergeConnectionExtraConfig(credentials, appName, conn.ExtraConfig); err != nil {
				httputil.RespondError(w, http.StatusInternalServerError, "connection_config_invalid")
				return
			}
		}
	}

	credentials["origin_panel_url"] = panelURL

	// Generate bootstrap token
	token, err := auth.GenerateBootstrapToken(
		h.config.JWTSecret, userID, accountID, appName, credentials,
	)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "bootstrap_token_failed")
		return
	}

	appURL := h.config.AppURLs[appName]

	// Include user's core panel preferences so the app inherits theme/language
	panelPrefs := make(map[string]interface{})
	if prefList, err := h.prefs.ListByUserAndApp(r.Context(), userID, "phpanel"); err == nil {
		for _, p := range prefList {
			panelPrefs[p.Key] = p.Value
		}
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"token":       token,
		"app":         appName,
		"app_url":     appURL,
		"preferences": panelPrefs,
	})
}

// panelToken mints the short-lived panel access token an app calls core
// with. The token is bound to the browser session that launched the app,
// so logout, a session revoke, or an email or password change that ends
// the session also stops the app's calls to core. A caller whose session
// has ended gets 401 and no token. On failure it writes the response and
// returns false.
func (h *Handler) panelToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	ctx := r.Context()
	userID := mw.UserIDFromCtx(ctx)
	token, err := auth.GenerateAccessToken(
		h.config.JWTSecret, h.config.JWTAccessTTL,
		userID, mw.EmailFromCtx(ctx), mw.UsernameFromCtx(ctx), mw.RoleFromCtx(ctx), mw.SessionVersionFromCtx(ctx),
	)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return "", false
	}
	// Without a session store no browser session exists to bind to.
	if h.redis == nil {
		return token, true
	}
	claims, err := auth.ValidateAccessToken(h.config.JWTSecret, token)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return "", false
	}
	sessionID, err := h.redis.SessionOf(ctx, userID, mw.JTIFromCtx(ctx))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "session_store_failed")
		return "", false
	}
	bound, err := h.redis.BindAccessToken(ctx, userID, sessionID,
		redis_store.AccessToken{JTI: claims.ID, ExpiresAt: claims.ExpiresAt.Time})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "session_store_failed")
		return "", false
	}
	if !bound {
		httputil.RespondError(w, http.StatusUnauthorized, "session_ended")
		return "", false
	}
	return token, true
}

// storedConnectionCredentials builds the launch credentials for a stored
// connection in the shape docs/app-contracts.md defines for the app.
// db-manager selects its direct adapter from "driver" and keeps "protocol"
// for the agent session core builds itself, so the stored driver name goes
// out as "driver". The other apps take the stored protocol as is.
func storedConnectionCredentials(appName string, conn *models.AppConnection, password string) map[string]interface{} {
	if appName == "db-manager" {
		return map[string]interface{}{
			"driver":   conn.Protocol,
			"host":     conn.Host,
			"port":     conn.Port,
			"username": conn.Username,
			"password": password,
		}
	}
	return map[string]interface{}{
		"protocol":  conn.Protocol,
		"host":      conn.Host,
		"port":      conn.Port,
		"username":  conn.Username,
		"password":  password,
		"root_path": conn.RootPath,
	}
}

func mergeConnectionExtraConfig(credentials map[string]interface{}, appName string, raw json.RawMessage) error {
	if appName != "file-manager" || len(raw) == 0 {
		return nil
	}
	var config struct {
		TLS         *bool `json:"tls"`
		InsecureTLS *bool `json:"insecure_tls"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("decode file-manager connection config: %w", err)
	}
	if config.TLS != nil {
		credentials["tls"] = *config.TLS
	}
	if config.InsecureTLS != nil {
		credentials["insecure_tls"] = *config.InsecureTLS
	}
	return nil
}

// --- Preferences ---

// Preference edits are small UI choices (theme, language, mode). The
// lengths match the preferences table's app and key columns.
const (
	maxPreferenceRequestBytes = 16 * 1024
	maxPreferenceAppLength    = 50
	maxPreferenceKeyLength    = 100
)

// validPreferenceApp reports whether an app name is lower-case letters,
// digits, '-' and '_', at most maxPreferenceAppLength characters.
func validPreferenceApp(name string) bool {
	if name == "" || len(name) > maxPreferenceAppLength {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// encoding/json silently turns unpaired surrogate escapes in object keys
// into U+FFFD. Check the original escapes so a malformed key cannot update
// a real U+FFFD key. Unmarshal has already checked JSON syntax.
func validPreferenceEscapes(body []byte) bool {
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		i++
		if body[i] != 'u' {
			continue
		}
		code, err := strconv.ParseUint(string(body[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if !utf16.IsSurrogate(rune(code)) {
			continue
		}
		if len(body)-i < 7 || body[i+1] != '\\' || body[i+2] != 'u' {
			return false
		}
		next, err := strconv.ParseUint(string(body[i+3:i+7]), 16, 16)
		if err != nil || utf16.DecodeRune(rune(code), rune(next)) == utf8.RuneError {
			return false
		}
		i += 6
	}
	return true
}

// OwnPreferences serves a signed-in user's own per-app UI preferences. It
// reads the user from the request context and nothing from the account, so
// it is mounted for every role beside /api/auth/me as well as on the
// account API.
type OwnPreferences struct {
	prefs *repo.PreferenceRepo
	audit *service.AuditLogger
}

func NewOwnPreferences(prefs *repo.PreferenceRepo, audit *service.AuditLogger) *OwnPreferences {
	return &OwnPreferences{prefs: prefs, audit: audit}
}

// GetPreferences returns preferences for an app.
// @Summary Get app preferences
// @Tags Account
// @Security BearerAuth
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/preferences/{app} [get]
func (h *Handler) GetPreferences(w http.ResponseWriter, r *http.Request) {
	NewOwnPreferences(h.prefs, h.audit).Get(w, r)
}

// SetPreferences sets preferences for an app.
// @Summary Set app preferences
// @Tags Account
// @Security BearerAuth
// @Accept json
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/preferences/{app} [put]
func (h *Handler) SetPreferences(w http.ResponseWriter, r *http.Request) {
	NewOwnPreferences(h.prefs, h.audit).Set(w, r)
}

// Get returns the caller's preferences for an app as a key-value map.
// @Summary Get own app preferences
// @Tags Auth
// @Security BearerAuth
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /auth/me/preferences/{app} [get]
func (p *OwnPreferences) Get(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	app := chi.URLParam(r, "app")

	prefs, err := p.prefs.ListByUserAndApp(r.Context(), userID, app)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "preferences_get_failed")
		return
	}

	result := make(map[string]json.RawMessage)
	for _, pref := range prefs {
		result[pref.Key] = pref.Value
	}

	httputil.RespondJSON(w, http.StatusOK, result)
}

// Set saves the caller's preferences for an app.
// @Summary Set own app preferences
// @Tags Auth
// @Security BearerAuth
// @Accept json
// @Param app path string true "App name"
// @Success 200 {object} httputil.JSONResponse
// @Router /auth/me/preferences/{app} [put]
func (p *OwnPreferences) Set(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	app := chi.URLParam(r, "app")
	if !validPreferenceApp(app) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_preference_app")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPreferenceRequestBytes))
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
			return
		}
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	// Unmarshal silently replaces malformed UTF-8 in keys, which can
	// change which saved preference the request updates.
	if !utf8.Valid(body) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(body, &prefs); err != nil || prefs == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if !validPreferenceEscapes(body) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_preference_value")
		return
	}
	if len(prefs) > repo.MaxPreferencesPerUser {
		httputil.RespondError(w, http.StatusBadRequest, "too_many_preferences")
		return
	}
	for key := range prefs {
		if key == "" || strings.ContainsRune(key, '\x00') || utf8.RuneCountInString(key) > maxPreferenceKeyLength {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_preference_key")
			return
		}
	}

	if err := p.prefs.SetAll(r.Context(), userID, app, prefs); err != nil {
		if errors.Is(err, repo.ErrInvalidPreferenceValue) {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_preference_value")
			return
		}
		if errors.Is(err, repo.ErrTooManyPreferences) {
			httputil.RespondError(w, http.StatusBadRequest, "too_many_preferences")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "preferences_save_failed")
		return
	}

	p.audit.Log(r, models.AuditUpdate, "preference", app, nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}
