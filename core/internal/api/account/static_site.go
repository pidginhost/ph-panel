package account

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// newStaticSiteService builds the static site service. Without an agent
// pusher every question to the node reads as unanswered.
func newStaticSiteService(db *sql.DB, cfg *config.Config, events *service.EventDispatcher, limits *service.LimitChecker, pusher *service.ApplyChangePusher) *staticsite.Service {
	var (
		sites staticsite.SiteDialer
		files staticsite.FileDialer
	)
	if pusher != nil {
		sites = pusher.SitesClient
		files = func(ctx context.Context, nodeID uuid.UUID) (agentv1.FileServiceClient, func() error, error) {
			client, err := pusher.FilesClient(ctx, nodeID)
			if err != nil {
				return nil, nil, err
			}
			return client.Files(), client.Close, nil
		}
	}
	return staticsite.NewService(db, events, limits, sites, files, cfg.HeartbeatStaleAfter)
}

// staticSiteDomain loads the domain of the URL when it is a live domain of
// the caller's account. The token gate checks only the id.
func (h *Handler) staticSiteDomain(w http.ResponseWriter, r *http.Request) (*models.Domain, bool) {
	return h.errorPageDomainFromParam(w, r, mw.AccountIDFromCtx(r.Context()))
}

// GetStaticSite reports static hosting on a domain: whether the node can
// serve it, whether it is on, and what the node serves.
// @Summary Get static hosting of a domain
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site [get]
func (h *Handler) GetStaticSite(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	st, err := h.staticSites.Status(r.Context(), domain)
	if err != nil {
		slog.ErrorContext(r.Context(), "static site status failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "static_site_lookup_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, st)
}

// PutStaticSite turns static hosting on for a domain, or sets the
// client-side routing of a site that has it on.
// @Summary Turn on static hosting of a domain
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site [put]
func (h *Handler) PutStaticSite(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	var req struct {
		SPA string `json:"spa"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	wasOn, err := h.staticSites.IsOn(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "static_site_update_failed")
		return
	}
	st, err := h.staticSites.Enable(r.Context(), domain, req.SPA)
	if err != nil {
		respondStaticSiteError(w, r, domain, err)
		return
	}
	action := models.AuditEnable
	if wasOn {
		action = models.AuditUpdate
	}
	h.audit.Log(r, action, "static_site", domain.ID.String(), map[string]string{
		"domain": domain.Name, "spa_mode": st.SPAMode,
	})
	httputil.RespondJSON(w, http.StatusOK, st)
}

// DeleteStaticSite turns static hosting off for a domain and gives it back
// the document root it had before its first deploy. With
// delete_releases=true the node also deletes every version; when it does
// not, the feature is still off and releases_deleted is false.
// @Summary Turn off static hosting of a domain
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param delete_releases query bool false "Delete every version from the node"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site [delete]
func (h *Handler) DeleteStaticSite(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	deleteReleases := r.URL.Query().Get("delete_releases") == "true"
	err := h.staticSites.Disable(r.Context(), domain, deleteReleases)
	deleted := deleteReleases
	if errors.Is(err, staticsite.ErrReleasesKept) {
		deleted, err = false, nil
	}
	if err != nil {
		respondStaticSiteError(w, r, domain, err)
		return
	}
	h.audit.Log(r, models.AuditDisable, "static_site", domain.ID.String(), map[string]string{
		"domain": domain.Name, "delete_releases": strconv.FormatBool(deleteReleases),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"releases_deleted": deleted})
}

func respondStaticSiteError(w http.ResponseWriter, r *http.Request, domain *models.Domain, err error) {
	switch {
	case errors.Is(err, staticsite.ErrInvalidSPAMode):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_spa_mode")
	case errors.Is(err, staticsite.ErrNotEligible):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "domain_not_eligible")
	case errors.Is(err, staticsite.ErrNodeUnsupported):
		httputil.RespondError(w, http.StatusConflict, "node_unsupported")
	case errors.Is(err, staticsite.ErrDomainHasApp):
		httputil.RespondError(w, http.StatusConflict, "domain_has_app")
	case errors.Is(err, staticsite.ErrNodeUnavailable):
		httputil.RespondError(w, http.StatusServiceUnavailable, "node_unavailable")
	case errors.Is(err, staticsite.ErrDomainGone):
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
	default:
		slog.ErrorContext(r.Context(), "static site update failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "static_site_update_failed")
	}
}
