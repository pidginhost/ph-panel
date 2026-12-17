package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// siteDialer is the pusher's SiteService dialer, or nil without a pusher.
func siteDialer(pusher *service.ApplyChangePusher) staticsite.SiteDialer {
	if pusher == nil {
		return nil
	}
	return pusher.SitesClient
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

// shutdownTime is how long Shutdown waits. What it ends gives up at once and
// needs only its last writes.
const shutdownTime = 15 * time.Second

// Shutdown ends the work on static sites that goes on without its request,
// before the database closes. The next panel takes it up.
func (h *Handler) Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTime)
	defer cancel()
	if err := h.staticSites.Stop(ctx); err != nil {
		slog.WarnContext(ctx, "static site: work goes on at shutdown", "error", err)
	}
}

func respondStaticSiteError(w http.ResponseWriter, r *http.Request, domain *models.Domain, err error) {
	switch {
	case errors.Is(err, staticsite.ErrTooManyNames):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "too_many_names")
	case errors.Is(err, staticsite.ErrInvalidCanonical):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_canonical_name")
	case errors.Is(err, staticsite.ErrNameMissing):
		httputil.RespondError(w, http.StatusNotFound, "site_name_not_found")
	case errors.Is(err, staticsite.ErrAccountSuspended):
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
	case repo.IsDomainNameConflict(err):
		httputil.RespondError(w, http.StatusConflict, service.ErrDomainNameTaken.Error())
	case errors.Is(err, staticsite.ErrInvalidSPAMode):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_spa_mode")
	case errors.Is(err, staticsite.ErrStaticAccount):
		httputil.RespondError(w, http.StatusConflict, "static_account")
	case errors.Is(err, staticsite.ErrNotEligible):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "domain_not_eligible")
	case errors.Is(err, staticsite.ErrNodeUnsupported):
		httputil.RespondError(w, http.StatusConflict, "node_unsupported")
	case errors.Is(err, staticsite.ErrDomainHasApp):
		httputil.RespondError(w, http.StatusConflict, "domain_has_app")
	case errors.Is(err, staticsite.ErrNodeUnavailable):
		slog.WarnContext(r.Context(), "static site: the node is unavailable", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusServiceUnavailable, "node_unavailable")
	case errors.Is(err, staticsite.ErrDomainGone):
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
	default:
		slog.ErrorContext(r.Context(), "static site update failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "static_site_update_failed")
	}
}

// openedDeploy answers the opening of a deploy. The ticket is in this
// answer only: the panel keeps its hash.
type openedDeploy struct {
	ID        uuid.UUID         `json:"id"`
	Ticket    string            `json:"ticket"`
	UploadURL string            `json:"upload_url"`
	ExpiresAt time.Time         `json:"expires_at"`
	Limits    staticsite.Limits `json:"limits"`
}

// OpenStaticDeploy opens a deploy of a domain that has static hosting on
// and answers its one-time ticket. The ticket uploads the archive at
// upload_url for an hour, from any machine, without the caller's
// credentials. An empty body is an empty note.
// @Summary Open a static site deploy
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Success 201 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site/deploys [post]
func (h *Handler) OpenStaticDeploy(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSiteControlRequestBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
			return
		}
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	in := staticsite.OpenInput{
		Domain: domain, Note: req.Note, Source: models.StaticDeploySourceSession,
		CreatedBy: mw.UserIDFromCtx(r.Context()),
	}
	if tokenID := mw.APITokenIDFromCtx(r.Context()); tokenID != nil {
		in.Source, in.APITokenID = models.StaticDeploySourceAPIToken, tokenID
	}
	dep, ticket, err := h.staticDeploys.Open(r.Context(), in)
	if err != nil {
		respondStaticDeployError(w, r, domain, err)
		return
	}
	limits, err := h.staticDeploys.Limits(r.Context())
	if err != nil {
		respondStaticDeployError(w, r, domain, err)
		return
	}
	h.audit.Log(r, models.AuditCreate, "static_deploy", dep.ID.String(), map[string]string{
		"domain": domain.Name, "source": dep.Source,
	})
	httputil.RespondJSON(w, http.StatusCreated, openedDeploy{
		ID: dep.ID, Ticket: ticket, UploadURL: staticdeploy.Prefix + "/" + dep.ID.String(),
		ExpiresAt: dep.TicketExpiresAt.UTC(), Limits: limits,
	})
}

// GetStaticDeploy reports a deploy of the domain: the same state its
// ticket reads.
// @Summary Read a static site deploy
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param id path string true "Deploy ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site/deploys/{id} [get]
func (h *Handler) GetStaticDeploy(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusNotFound, "deploy_not_found")
		return
	}
	dep, err := h.staticDeploys.Get(r.Context(), id)
	if errors.Is(err, staticsite.ErrDeployNotFound) || (err == nil && dep.DomainID != domain.ID) {
		httputil.RespondError(w, http.StatusNotFound, "deploy_not_found")
		return
	}
	if err != nil {
		respondStaticDeployError(w, r, domain, err)
		return
	}
	st, err := h.staticDeploys.State(r.Context(), dep)
	if err != nil {
		respondStaticDeployError(w, r, domain, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, st)
}

func respondStaticDeployError(w http.ResponseWriter, r *http.Request, domain *models.Domain, err error) {
	switch {
	case errors.Is(err, staticsite.ErrStaticSiteOff):
		httputil.RespondError(w, http.StatusConflict, "static_site_disabled")
	case errors.Is(err, staticsite.ErrInvalidNote):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_note")
	case errors.Is(err, staticsite.ErrAccountSuspended):
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
	case errors.Is(err, staticsite.ErrTooManyOpenDeploys):
		httputil.RespondError(w, http.StatusConflict, "too_many_open_deploys")
	case errors.Is(err, staticsite.ErrNodeUnsupported):
		httputil.RespondError(w, http.StatusConflict, "node_unsupported")
	case errors.Is(err, staticsite.ErrDomainGone):
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
	default:
		slog.ErrorContext(r.Context(), "static deploy failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
	}
}

// ListStaticReleases lists the versions of a static site that are on the
// node, newest first. A version that is being made live, or could not
// become the site's first one, has an activation with its state and error.
// @Summary List the versions of a static site
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Success 200 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site/releases [get]
func (h *Handler) ListStaticReleases(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	releases, err := h.staticSites.Releases(r.Context(), domain)
	if err != nil {
		respondStaticReleaseError(w, r, domain, err, "static_site_lookup_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, releases)
}

// ActivateStaticRelease makes a version that is on the node the live one.
// It answers the version the node serves in the end, or, when a site's
// first version takes longer than a request may, 202 and the version with a
// running activation; the list of versions tells the outcome.
// @Summary Make a version of a static site live
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param id path string true "Version ID"
// @Success 200 {object} httputil.JSONResponse
// @Success 202 {object} httputil.JSONResponse
// @Router /account/domains/{domainID}/static-site/releases/{id}/activate [post]
func (h *Handler) ActivateStaticRelease(w http.ResponseWriter, r *http.Request) {
	domain, release, ok := h.staticRelease(w, r)
	if !ok {
		return
	}
	out, err := h.staticSites.Activate(r.Context(), domain, release, func() {
		h.audit.Log(r, models.AuditActivate, "static_release", release.String(), map[string]string{"domain": domain.Name})
	})
	if err != nil {
		respondStaticReleaseError(w, r, domain, err, "static_site_update_failed")
		return
	}
	respondActivated(w, out)
}

func respondActivated(w http.ResponseWriter, out *staticsite.Activated) {
	status := http.StatusOK
	if out.Running {
		status = http.StatusAccepted
	}
	httputil.RespondJSON(w, status, out)
}

// DeleteStaticRelease deletes a version that is not live from the node.
// On a site without a live version, the one that was live last is deleted
// only after the others.
// @Summary Delete a version of a static site
// @Tags Account
// @Security BearerAuth
// @Param domainID path string true "Domain ID"
// @Param id path string true "Version ID"
// @Success 204
// @Router /account/domains/{domainID}/static-site/releases/{id} [delete]
func (h *Handler) DeleteStaticRelease(w http.ResponseWriter, r *http.Request) {
	domain, release, ok := h.staticRelease(w, r)
	if !ok {
		return
	}
	err := h.staticSites.DeleteRelease(r.Context(), domain, release, func() {
		h.audit.Log(r, models.AuditDelete, "static_release", release.String(), map[string]string{"domain": domain.Name})
	})
	if err != nil {
		respondStaticReleaseError(w, r, domain, err, "static_site_update_failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// staticRelease loads the domain and the version id of the URL.
func (h *Handler) staticRelease(w http.ResponseWriter, r *http.Request) (*models.Domain, uuid.UUID, bool) {
	domain, ok := h.staticSiteDomain(w, r)
	if !ok {
		return nil, uuid.Nil, false
	}
	release, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusNotFound, "release_missing")
		return nil, uuid.Nil, false
	}
	return domain, release, true
}

// respondStaticReleaseError answers a failure of a call about versions;
// internal is the code of one that is the panel's own.
func respondStaticReleaseError(w http.ResponseWriter, r *http.Request, domain *models.Domain, err error, internal string) {
	var refused *staticsite.RefusedError
	switch {
	case errors.As(err, &refused):
		respondRefusedRelease(w, refused.Why)
	case errors.Is(err, staticsite.ErrReleaseMissing):
		httputil.RespondError(w, http.StatusNotFound, "release_missing")
	case errors.Is(err, staticsite.ErrReleaseLive):
		httputil.RespondError(w, http.StatusConflict, "release_live")
	case errors.Is(err, staticsite.ErrReleaseLinked):
		httputil.RespondError(w, http.StatusConflict, "release_linked")
	case errors.Is(err, staticsite.ErrDeployRunning):
		httputil.RespondError(w, http.StatusConflict, "deploy_running")
	case errors.Is(err, staticsite.ErrActivationRunning), errors.Is(err, staticsite.ErrSuperseded):
		httputil.RespondError(w, http.StatusConflict, "activation_running")
	case errors.Is(err, staticsite.ErrStaticSiteOff):
		httputil.RespondError(w, http.StatusConflict, "static_site_disabled")
	case errors.Is(err, staticsite.ErrAccountSuspended):
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
	case errors.Is(err, staticsite.ErrVhostNotConfirmed):
		httputil.RespondError(w, http.StatusBadGateway, "vhost_not_confirmed")
	case errors.Is(err, staticsite.ErrNotEligible), errors.Is(err, staticsite.ErrNodeUnsupported),
		errors.Is(err, staticsite.ErrNodeUnavailable), errors.Is(err, staticsite.ErrDomainGone):
		respondStaticSiteError(w, r, domain, err)
	default:
		slog.ErrorContext(r.Context(), "static site versions failed", "domain", domain.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, internal)
	}
}

// respondRefusedRelease tells the customer what the node found wrong with
// their version, and where.
func respondRefusedRelease(w http.ResponseWriter, why staticsite.DeployError) {
	data := map[string]any{"message": why.Message, "line": why.Line}
	const status = http.StatusUnprocessableEntity
	// Literal codes, so that the check of the translations finds them.
	switch why.Code {
	case "config_invalid":
		httputil.RespondErrorData(w, status, "config_invalid", data)
	case "rules_rejected":
		httputil.RespondErrorData(w, status, "rules_rejected", data)
	case "quota_exceeded":
		httputil.RespondErrorData(w, status, "quota_exceeded", data)
	case "path_conflict":
		httputil.RespondErrorData(w, status, "path_conflict", data)
	default:
		httputil.RespondErrorData(w, status, "deploy_refused", data)
	}
}

// StaticNames includes the node addresses for external DNS.
func (h *Handler) StaticNames(w http.ResponseWriter, r *http.Request) {
	d, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	names, err := h.staticSites.Names(r.Context(), d)
	if err != nil {
		respondStaticSiteError(w, r, d, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, names)
}

func (h *Handler) ChangeStaticName(w http.ResponseWriter, r *http.Request) {
	d, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	var err error
	if r.Method == http.MethodDelete {
		err = h.staticSites.RemoveName(r.Context(), d, name)
	} else {
		err = h.staticSites.AddName(r.Context(), d, name)
	}
	if err != nil {
		if status, _ := service.DomainNameErrorResponse(err); status != http.StatusInternalServerError {
			respondDomainNameError(w, err)
			return
		}
		if respondZoneAdmission(w, err) {
			return
		}
		respondStaticSiteError(w, r, d, err)
		return
	}
	h.audit.Log(r, models.AuditUpdate, "static_site", d.ID.String(), map[string]string{"name": name, "method": r.Method})
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) SetStaticCanonical(w http.ResponseWriter, r *http.Request) {
	d, ok := h.staticSiteDomain(w, r)
	if !ok {
		return
	}
	var body struct {
		Name *string `json:"name"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if body.Name == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_canonical_name")
		return
	}
	if err := h.staticSites.SetCanonical(r.Context(), d, *body.Name); err != nil {
		respondStaticSiteError(w, r, d, err)
		return
	}
	h.audit.Log(r, models.AuditUpdate, "static_site", d.ID.String(), map[string]string{"canonical": *body.Name})
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
