package servicev1

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func (h *Handler) siteRoutes(r chi.Router) {
	const sites = "/accounts/{ref}/sites"
	const site = sites + "/{domain}"
	r.Get(sites, h.listSites)
	r.Put(site, h.putSite)
	r.Get(site, h.withSite(h.getSite))
	r.Delete(site, h.deleteSite)
	r.Put(site+"/names/{name}", h.withSite(h.changeName))
	r.Delete(site+"/names/{name}", h.withSite(h.changeName))
	r.Post(site+"/deploys", h.withSite(h.openDeploy))
	r.Get(site+"/deploys", h.withSite(h.listDeploys))
	r.Get(site+"/deploys/{id}", h.withSite(h.getDeploy))
	r.Post(site+"/inventory", h.withSite(h.inventory))
	r.Get(site+"/releases", h.withSite(h.listReleases))
	r.Post(site+"/releases/{id}/activate", h.withSite(h.changeRelease))
	r.Delete(site+"/releases/{id}", h.withSite(h.changeRelease))
	r.Post(site+"/tokens", h.withSite(h.createToken))
	r.Get(site+"/tokens", h.withSite(h.listTokens))
	r.Delete(site+"/tokens/{id}", h.withSite(h.deleteToken))
}

type siteRequest struct {
	account *serviceaccess.View
	domain  *models.Domain
}

func (h *Handler) siteAccount(r *http.Request) (*serviceaccess.View, error) {
	v, err := h.accounts.Get(r.Context(), client(r), ref(r))
	if err == nil && (v.State == "removed" || v.State == "removing") {
		return nil, serviceaccess.RefUsed
	}
	return v, err
}

// chi matches RawPath when present. Only unescape those parameters once.
func siteParam(r *http.Request, key string) string {
	value := chi.URLParam(r, key)
	if r.URL.RawPath != "" {
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return ""
		}
		return decoded
	}
	return value
}

func (h *Handler) lookupSite(r *http.Request) (siteRequest, error) {
	v, err := h.siteAccount(r)
	if err != nil {
		return siteRequest{}, err
	}
	name, err := domainname.Normalize(siteParam(r, "domain"))
	if err != nil {
		return siteRequest{}, service.ErrDomainNameInvalid
	}
	d, err := repo.NewDomainRepo(h.db).FindStaticSite(r.Context(), v.ID, name)
	if err != nil {
		return siteRequest{}, err
	}
	if d == nil {
		d = &models.Domain{Name: name, AccountID: v.ID, Type: models.DomainTypeAddon, Status: models.DomainStatusActive, SSLEnabled: true}
	}
	return siteRequest{v, d}, nil
}

func (h *Handler) withSite(next func(http.ResponseWriter, *http.Request, siteRequest)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := h.lookupSite(r)
		if err != nil {
			siteError(w, err)
			return
		}
		if s.domain.ID == uuid.Nil {
			fail(w, 404, "domain_not_found")
			return
		}
		next(w, r, s)
	}
}

func (h *Handler) listSites(w http.ResponseWriter, r *http.Request) {
	v, err := h.siteAccount(r)
	if err != nil {
		problem(w, err)
		return
	}
	sites, err := h.sites.Summaries(r.Context(), v.ID, nil)
	if err != nil {
		siteError(w, err)
		return
	}
	respond(w, 200, sites)
}

func (h *Handler) getSite(w http.ResponseWriter, r *http.Request, s siteRequest) {
	sites, err := h.sites.Summaries(r.Context(), s.account.ID, &s.domain.ID)
	if err != nil {
		siteError(w, err)
		return
	}
	if len(sites) == 0 {
		fail(w, 404, "domain_not_found")
		return
	}
	respond(w, 200, sites[0])
}

func (h *Handler) putSite(w http.ResponseWriter, r *http.Request) {
	s, err := h.lookupSite(r)
	if err != nil {
		siteError(w, err)
		return
	}
	var input struct {
		SPA       *string `json:"spa"`
		Canonical *string `json:"canonical"`
	}
	if !decode(w, r, &input) {
		return
	}
	if s.domain.ID == uuid.Nil {
		err = h.sites.AddStaticSite(r.Context(), s.domain, input.SPA, input.Canonical)
		// A concurrent PUT may have taken the last slot with this very site.
		var limit *service.LimitError
		if repo.IsDomainNameConflict(err) || errors.As(err, &limit) {
			d, lookupErr := repo.NewDomainRepo(h.db).FindStaticSite(r.Context(), s.account.ID, s.domain.Name)
			if lookupErr != nil {
				siteError(w, lookupErr)
				return
			}
			if d != nil {
				s.domain = d
				err = h.sites.Configure(r.Context(), d, input.SPA, input.Canonical)
			}
		}
	} else {
		err = h.sites.Configure(r.Context(), s.domain, input.SPA, input.Canonical)
	}
	if err != nil {
		siteError(w, err)
		return
	}
	h.log(r, "service.site.put")
	h.getSite(w, r, s)
}

func (h *Handler) changeName(w http.ResponseWriter, r *http.Request, s siteRequest) {
	if !emptyBody(w, r) {
		return
	}
	name := siteParam(r, "name")
	var err error
	if r.Method == http.MethodDelete {
		err = h.sites.RemoveName(r.Context(), s.domain, name)
	} else {
		err = h.sites.AddName(r.Context(), s.domain, name)
		if repo.IsDomainNameConflict(err) || errors.Is(err, staticsite.ErrTooManyNames) {
			// A previous attempt may have committed before the response was lost.
			alias, lookupErr := repo.NewDomainRepo(h.db).FindActiveByName(r.Context(), name)
			if lookupErr != nil {
				siteError(w, lookupErr)
				return
			}
			if alias != nil && alias.AccountID == s.account.ID && alias.AliasTargetDomainID != nil && *alias.AliasTargetDomainID == s.domain.ID {
				err = nil
			}
		}
	}
	if err != nil {
		siteError(w, err)
		return
	}
	h.log(r, "service.site.name")
	respond(w, 200, map[string]bool{"ok": true})
}

func (h *Handler) deleteSite(w http.ResponseWriter, r *http.Request) {
	if !emptyBody(w, r) {
		return
	}
	s, err := h.lookupSite(r)
	if err != nil {
		siteError(w, err)
		return
	}
	if s.domain.ID != uuid.Nil {
		if err = h.removeSite(r.Context(), client(r).ID, s.domain); err != nil {
			siteError(w, err)
			return
		}
		h.log(r, "service.site.delete")
	}
	respond(w, 204, nil)
}

func (h *Handler) removeSite(ctx context.Context, clientID uuid.UUID, d *models.Domain) error {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer serviceaccess.Rollback(tx)
	if err = repo.LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	if err = staticsite.LockSite(ctx, tx, d.ID); err != nil {
		return err
	}
	a, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, d.AccountID)
	if err != nil || a == nil {
		return err
	}
	if a.EffectiveStatus() != models.StatusActive {
		return staticsite.ErrAccountSuspended
	}
	domains := repo.NewDomainRepo(tx)
	current, err := domains.FindByIDForUpdate(ctx, d.ID)
	if err != nil || current == nil || current.Status == models.DomainStatusDeleted || current.AccountID != a.ID {
		return err
	}
	if err = serviceaccess.CountRemoval(ctx, tx, clientID, "site"); err != nil {
		return err
	}
	removed, err := h.sites.RemoveDomain(ctx, tx, current, false)
	if err != nil {
		return err
	}
	if err = domains.Delete(ctx, current.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM api_tokens WHERE user_id=$1 AND scopes=ARRAY[$2]::text[]", a.UserID, siteScope(current)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	h.sites.DomainRemoved(ctx, removed)
	h.events.Emit(ctx, service.Event{Type: service.EventDomainDeleted, AccountID: a.ID, Domain: current})
	return nil
}

func siteError(w http.ResponseWriter, err error) {
	var limit *service.LimitError
	var refused *staticsite.RefusedError
	switch {
	case errors.As(err, &limit):
		fail(w, 409, "site_limit")
	case errors.Is(err, domainname.ErrForeignOwner):
		fail(w, 409, "domain_overlap")
	case repo.IsDomainNameConflict(err):
		fail(w, 409, "domain_taken")
	case errors.Is(err, repo.ErrZoneHoldsNameservers):
		fail(w, 409, string(serviceaccess.HoldsNameservers))
	case errors.As(err, &refused):
		why := refused.Why
		switch why.Code {
		case staticsite.RevisionIncompleteCode:
			respond(w, 422, incompleteFailure(why))
			return
		case "config_invalid", "rules_rejected", "quota_exceeded", "path_conflict":
		default:
			why.Code = "deploy_refused"
		}
		respond(w, 422, deployFailure(why))
	default:
		if status, code := service.DomainNameErrorResponse(err); status != 500 {
			fail(w, status, code)
			return
		}
		for _, entry := range []struct {
			cause  error
			status int
			code   string
		}{
			{staticsite.ErrInvalidSPAMode, 422, "invalid_spa_mode"},
			{staticsite.ErrInvalidCanonical, 422, "invalid_canonical_name"},
			{staticsite.ErrNameMissing, 404, "site_name_not_found"},
			{staticsite.ErrTooManyNames, 422, "too_many_names"},
			{staticsite.ErrDomainGone, 404, "domain_not_found"},
			{staticsite.ErrAccountSuspended, 403, "account_suspended"},
			{staticsite.ErrNotEligible, 422, "domain_not_eligible"},
			{staticsite.ErrNodeUnsupported, 409, "node_unsupported"},
			{staticsite.ErrNodeUnavailable, 503, "node_unavailable"},
			{staticsite.ErrDeployNotFound, 404, "deploy_not_found"},
			{staticsite.ErrStaticSiteOff, 409, "static_site_disabled"},
			{staticsite.ErrInvalidNote, 422, "invalid_note"},
			{staticsite.ErrTooManyOpenDeploys, 409, "too_many_open_deploys"},
			{staticsite.ErrReleaseMissing, 404, "release_missing"},
			{staticsite.ErrReleaseLive, 409, "release_live"},
			{staticsite.ErrReleaseLinked, 409, "release_linked"},
			{staticsite.ErrDeployRunning, 409, "deploy_running"},
			{staticsite.ErrActivationRunning, 409, "activation_running"},
			{staticsite.ErrSuperseded, 409, "activation_running"},
			{staticsite.ErrVhostNotConfirmed, 502, "vhost_not_confirmed"},
			{staticsite.ErrConfirmationRequired, 422, "confirmation_required"},
			{staticsite.ErrInvalidIssuer, 401, "invalid_credential"},
		} {
			if errors.Is(err, entry.cause) {
				fail(w, entry.status, entry.code)
				return
			}
		}
		problem(w, err)
	}
}
