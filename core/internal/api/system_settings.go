package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// fleetPusher is the narrow interface SystemSettingsHandler needs to
// kick off a fleet-config push after an `ssl.acme.*` save. The
// concrete implementation (service.FleetConfigService.PushNow)
// returns successes + per-node errors; the handler only cares that
// the call ran and logs/ignores errors so the HTTP response stays
// fast.
type fleetPusher interface {
	PushNow(ctx context.Context) (int, []error)
}

type SystemSettingsHandler struct {
	repo       *repo.SystemSettingsRepo
	whitelabel *service.WhitelabelSettingsService
	fleet      fleetPusher // optional; nil disables on-save fleet push
}

func NewSystemSettingsHandler(repo *repo.SystemSettingsRepo, whitelabel *service.WhitelabelSettingsService) *SystemSettingsHandler {
	return &SystemSettingsHandler{repo: repo, whitelabel: whitelabel}
}

// WithFleetPusher attaches the FleetConfigService so saves under the
// `ssl.acme.` prefix trigger an immediate push to every active node.
// Without it, the periodic 5-minute tick still picks up the change.
func (h *SystemSettingsHandler) WithFleetPusher(fp fleetPusher) *SystemSettingsHandler {
	h.fleet = fp
	return h
}

type brandingResponse struct {
	LogoPreview  string `json:"logo_preview,omitempty"`
	Name         string `json:"name"`
	LogoURL      string `json:"logo_url"`
	PrimaryColor string `json:"primary_color"`
	ContactEmail string `json:"contact_email"`
	ContactPhone string `json:"contact_phone"`
	ContactURL   string `json:"contact_url"`
}

// HandleGetBranding returns branding for the current hostname.
// If the request host matches a reseller's client_hostname, returns that reseller's
// whitelabel settings. Otherwise falls back to the installation-wide system settings.
// The panel's own hostnames always get the system settings.
func (h *SystemSettingsHandler) HandleGetBranding(w http.ResponseWriter, r *http.Request) {
	if h.whitelabel != nil {
		wl, err := h.whitelabel.ForHost(r.Context(), r.Host)
		if err != nil {
			// Unauthenticated login-page lookup: fall back to the system
			// branding rather than fail the page.
			slog.WarnContext(r.Context(), "branding: whitelabel lookup failed", "error", err)
		}
		if err == nil && wl != nil {
			httputil.RespondJSON(w, http.StatusOK, brandingResponse{
				Name:         wl.BrandName,
				LogoURL:      wl.LogoURL,
				LogoPreview:  logoFrameURL(wl),
				PrimaryColor: wl.PrimaryColor,
				ContactEmail: wl.ContactEmail,
				ContactPhone: wl.ContactPhone,
				ContactURL:   wl.ContactURL,
			})
			return
		}
	}

	// Fall back to system-wide branding
	pairs, err := h.repo.GetByPrefix(r.Context(), "branding.")
	if err != nil {
		httputil.RespondJSON(w, http.StatusOK, brandingResponse{})
		return
	}

	httputil.RespondJSON(w, http.StatusOK, brandingResponse{
		Name:         pairs["branding.name"],
		LogoURL:      pairs["branding.logo_url"],
		PrimaryColor: pairs["branding.primary_color"],
		ContactEmail: pairs["branding.contact_email"],
		ContactPhone: pairs["branding.contact_phone"],
		ContactURL:   pairs["branding.contact_url"],
	})
}

// HandleGetSettings returns all settings matching a prefix (admin only).
// Query param: ?prefix=branding. (defaults to all).
func (h *SystemSettingsHandler) HandleGetSettings(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	pairs, err := h.repo.GetByPrefix(r.Context(), prefix)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "settings_load_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, pairs)
}

const staticSitesSettingPrefix = "static_sites."

// HandleUpdateSettings upserts settings from a JSON object of key/value pairs (admin only).
// Keys must start with an allowed prefix.
func (h *SystemSettingsHandler) HandleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var pairs map[string]string
	if err := json.NewDecoder(r.Body).Decode(&pairs); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	// Validate keys — only allow known prefixes. `ssl.acme.` carries
	// fleet-level ACME settings; `agent.update.` carries the agent
	// version-pin + channel. Unknown prefixes are rejected so a
	// careless or malicious POST cannot smuggle arbitrary keys into
	// the table.
	for k := range pairs {
		switch {
		case strings.HasPrefix(k, "branding."),
			strings.HasPrefix(k, "ssl.acme."),
			strings.HasPrefix(k, "agent.update."):
			// allowed
		case strings.HasPrefix(k, staticSitesSettingPrefix):
			if errors.Is(staticsite.ValidateSetting(k, ""), staticsite.ErrUnknownSetting) {
				httputil.RespondError(w, http.StatusBadRequest, "invalid_setting_key")
				return
			}
		default:
			httputil.RespondError(w, http.StatusBadRequest, "invalid_setting_key")
			return
		}
	}
	// The static site limits only lower what the node enforces anyway,
	// so a value above the default would promise uploads the node refuses.
	for k, v := range pairs {
		if strings.HasPrefix(k, staticSitesSettingPrefix) && staticsite.ValidateSetting(k, v) != nil {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_setting_value")
			return
		}
	}

	if err := h.repo.SetMany(r.Context(), pairs); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "settings_save_failed")
		return
	}

	// If any saved key falls under a fleet-pushed namespace
	// (`ssl.acme.` or `agent.update.`), kick an immediate push so
	// operators see the change reach agents without waiting for
	// the tick. Errors are logged but never block the HTTP
	// response — the 5-minute periodic tick will retry the push.
	if h.fleet != nil {
		needsPush := false
		for k := range pairs {
			if strings.HasPrefix(k, "ssl.acme.") || strings.HasPrefix(k, "agent.update.") {
				needsPush = true
				break
			}
		}
		if needsPush {
			// #nosec G118 -- intentional: the goroutine outlives the
			// HTTP request because the response has already been
			// committed; passing the request context would cancel
			// the fleet push as soon as the client disconnected.
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if n, errs := h.fleet.PushNow(ctx); len(errs) > 0 {
					slog.Warn("on-save fleet config push completed with errors",
						"successes", n, "errors", len(errs))
				}
			}()
		}
	}

	httputil.RespondJSON(w, http.StatusOK, pairs)
}
