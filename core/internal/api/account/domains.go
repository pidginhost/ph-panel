package account

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// ListDomains returns domains for the authenticated account.
func (h *Handler) ListDomains(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	list := h.domains.ListByAccount
	if mw.AccountKindFromCtx(r.Context()) == models.KindStatic || r.URL.Query().Get("static_sites") == "true" {
		list = h.domains.ListStaticSites
	}
	domains, err := list(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domains_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, domains)
}

type addDomainRequest struct {
	Name                string `json:"name"`
	Type                string `json:"type"`
	DocumentRoot        string `json:"document_root"`
	AliasTargetDomainID string `json:"alias_target_domain_id"`
	// SSLEnabled is a *bool so we can distinguish "not set" (use the
	// HTTPS-by-default policy) from "explicitly false" (operator
	// brings their own cert / wants HTTP-only).
	SSLEnabled *bool `json:"ssl_enabled,omitempty"`
}

// AddDomain adds a domain to the account. Enforces plan limit.
func (h *Handler) AddDomain(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())

	var req addDomainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	fieldErrors := make(httputil.FieldErrors)
	httputil.ValidateRequired(fieldErrors, "name", req.Name)
	if fieldErrors.HasErrors() {
		fieldErrors.Respond(w)
		return
	}
	name, err := h.domainNames.CheckNewDomain(r.Context(), accountID, req.Name)
	if err != nil {
		respondDomainNameError(w, err)
		return
	}

	domainType := strings.ToLower(strings.TrimSpace(req.Type))
	if domainType == "" {
		domainType = models.DomainTypeAddon
	}
	if domainType != models.DomainTypeAddon && domainType != models.DomainTypeParked {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_domain_type")
		return
	}

	documentRoot, aliasTarget, errCode := h.resolveDomainDocumentRoot(r.Context(), accountID, domainType, req.DocumentRoot, req.AliasTargetDomainID)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}

	// HTTPS-by-default. Browsers warn on HTTP. The SPA's add-domain
	// form exposes a toggle so the tenant can opt out (e.g. they're
	// providing their own cert), but unset / null in the request
	// body falls through to true. Admins can disable issuance
	// globally by leaving agent.yaml's ssl.acme.email blank.
	sslEnabled := true
	if req.SSLEnabled != nil {
		sslEnabled = *req.SSLEnabled
	}
	domain := &models.Domain{
		AccountID:           accountID,
		Name:                name,
		Type:                domainType,
		DocumentRoot:        documentRoot,
		Status:              models.DomainStatusActive,
		SSLEnabled:          sslEnabled,
		AliasTargetDomainID: aliasTarget,
	}

	if err := h.limits.AddDomain(r.Context(), domain); err != nil {
		respondAddDomainError(w, err)
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainCreated, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditCreate, "domain", domain.ID.String(), map[string]string{"name": name})
	httputil.RespondJSON(w, http.StatusCreated, domain)
}

// respondAddDomainError answers a failed domain insert. Only a name
// conflict is domain_already_exists; anything else is a server error, not a
// duplicate.
func respondAddDomainError(w http.ResponseWriter, err error) {
	if respondLimitError(w, err) || respondZoneAdmission(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrNotOnStatic):
		httputil.RespondError(w, http.StatusConflict, "not_available_on_static")
	case errors.Is(err, service.ErrDomainNameForeignParent),
		errors.Is(err, service.ErrDomainNameTooLong):
		respondDomainNameError(w, err)
	case errors.Is(err, repo.ErrAliasTargetInvalid):
		// The target was removed after it was checked.
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_alias_target_domain")
	case repo.IsDomainNameConflict(err):
		httputil.RespondError(w, http.StatusConflict, service.ErrDomainNameTaken.Error())
	default:
		slog.Error("add domain failed", "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "create_domain_failed")
	}
}

// respondDomainNameError answers a refused or failed domain name check.
func respondDomainNameError(w http.ResponseWriter, err error) {
	// A name whose zone removal is unconfirmed is taken only until then.
	if respondZoneAdmission(w, err) {
		return
	}
	status, code := service.DomainNameErrorResponse(err)
	if status == http.StatusInternalServerError {
		slog.Error("domain name check failed", "error", err)
	}
	httputil.RespondError(w, status, code)
}

// resolveDomainDocumentRoot picks the folder of a domain being added or
// changed. A parked domain may name the site it shows instead of a folder;
// it then takes that site's folder and records the site as its target.
func (h *Handler) resolveDomainDocumentRoot(ctx context.Context, accountID uuid.UUID, domainType, requested, aliasTargetID string) (string, *uuid.UUID, string) {
	if strings.TrimSpace(aliasTargetID) != "" {
		if domainType != models.DomainTypeParked {
			return "", nil, "alias_target_requires_parked_domain"
		}
		targetID, err := uuid.Parse(strings.TrimSpace(aliasTargetID))
		if err != nil {
			return "", nil, "invalid_alias_target_domain"
		}
		target, err := h.domains.FindByID(ctx, targetID)
		if err != nil || target == nil || target.AccountID != accountID || target.Status == models.DomainStatusDeleted {
			return "", nil, "invalid_alias_target_domain"
		}
		if target.Type == models.DomainTypeParked {
			return "", nil, "invalid_alias_target_domain"
		}
		return domainDocumentRootOrDefault(target.DocumentRoot), &target.ID, ""
	}
	root, errCode := normalizeTenantDocumentRoot(requested)
	return root, nil, errCode
}

// A static alias is part of its target vhost. Its row is only a name
// reservation and must never be treated as an independent site.
func (h *Handler) guardStaticDomain(w http.ResponseWriter, r *http.Request) bool {
	raw := chi.URLParam(r, "domainID")
	if raw == "" {
		return true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		httputil.RespondError(w, 400, "invalid_domain_id")
		return false
	}
	domain, err := h.domains.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, 500, "domain_lookup_failed")
		return false
	}
	if domain == nil || domain.AccountID != mw.AccountIDFromCtx(r.Context()) || domain.Status == models.DomainStatusDeleted || domain.Type == models.DomainTypeParked {
		httputil.RespondError(w, 404, "domain_not_found")
		return false
	}
	return true
}

// GetDomain returns a single domain with its subdomains, mailboxes, forwarders
// and redirects, whether its node serves DNS (dns_supported) and whether it has
// a DNS zone (has_dns_zone).
func (h *Handler) GetDomain(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	subs, _ := h.subdomains.ListByDomain(r.Context(), domainID)
	emails, _ := h.emails.ListByDomain(r.Context(), domainID)
	fwds, _ := h.forwarders.ListByDomain(r.Context(), domainID)
	redirects, _ := h.redirects.ListByDomain(r.Context(), domainID)

	// dns_supported tells the frontend whether DNS edits will actually
	// reach a Knot server. Records are always stored in the panel DB
	// and pushed to the agent, but the agent's DNS provisioner only
	// materialises them when the owning node has dns_enabled=true.
	// Surface that here so the DNS tab can show a "stored but not
	// served" banner instead of silently accepting edits that don't
	// take effect.
	dnsSupported := false
	if account, err := h.accounts.FindByID(r.Context(), accountID); err == nil && account != nil && account.NodeID != nil {
		if node, err := h.nodes.FindByID(r.Context(), *account.NodeID); err == nil && node != nil {
			dnsSupported = node.DNSEnabled
		}
	}

	// The page asks for the records of a static site only when it has a zone.
	// The rest of the page does not depend on it, so a failed lookup counts
	// as no zone.
	zone, err := h.dnsZones.FindByDomainID(r.Context(), domainID)
	if err != nil {
		slog.Error("dns zone lookup failed", "domain_id", domainID, "error", err)
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"domain":        domain,
		"subdomains":    subs,
		"emails":        emails,
		"forwarders":    fwds,
		"redirects":     redirects,
		"dns_supported": dnsSupported,
		"has_dns_zone":  err == nil && zone != nil,
	})
}

func (h *Handler) SetDomainDocumentRoot(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		DocumentRoot        string `json:"document_root"`
		AliasTargetDomainID string `json:"alias_target_domain_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	// A parked domain that shows a site takes that site's folder; a folder
	// sent along would be dropped without a word.
	if strings.TrimSpace(req.DocumentRoot) != "" && strings.TrimSpace(req.AliasTargetDomainID) != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "alias_target_or_document_root")
		return
	}
	docroot, target, errCode := h.resolveDomainDocumentRoot(r.Context(), accountID, domain.Type, req.DocumentRoot, req.AliasTargetDomainID)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	if domain.DocumentRoot == docroot && sameDomainID(domain.AliasTargetDomainID, target) {
		httputil.RespondJSON(w, http.StatusOK, domain)
		return
	}

	previousTarget := domain.AliasTargetDomainID
	domain.DocumentRoot = docroot
	domain.AliasTargetDomainID = target
	// Under the account lock turning static hosting on takes: a static
	// site's root belongs to its deploys.
	err = h.limits.WithAccountLock(r.Context(), accountID, func(tx *sql.Tx, _ *models.Account) error {
		if err := service.RefuseStaticSite(r.Context(), tx, domain.ID); err != nil {
			return err
		}
		domains := repo.NewDomainRepo(tx)
		// A parked domain given a plain folder stops following its target.
		if domain.Type == models.DomainTypeParked {
			return domains.SetAliasTarget(r.Context(), domain.ID, target, docroot)
		}
		return domains.SetDocumentRoot(r.Context(), domain.ID, docroot)
	})
	switch {
	case errors.Is(err, service.ErrStaticSiteEnabled):
		httputil.RespondError(w, http.StatusConflict, "static_site_enabled")
		return
	case errors.Is(err, repo.ErrAliasTargetInvalid):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_alias_target_domain")
		return
	case errors.Is(err, sql.ErrNoRows):
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "document_root_update_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
	details := map[string]string{
		"field":         "document_root",
		"document_root": docroot,
	}
	if target != nil {
		details["alias_target_domain_id"] = target.String()
	}
	if previousTarget != nil && !sameDomainID(previousTarget, target) {
		details["previous_alias_target_domain_id"] = previousTarget.String()
	}
	h.audit.Log(r, models.AuditUpdate, "domain", domainID.String(), details)
	httputil.RespondJSON(w, http.StatusOK, domain)
}

func sameDomainID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (h *Handler) SetDomainMailRouting(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		MailRouting string `json:"mail_routing"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	routing := strings.ToLower(strings.TrimSpace(req.MailRouting))
	if routing != models.DomainMailRoutingLocal && routing != models.DomainMailRoutingRemote {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_mail_routing")
		return
	}
	currentRouting := strings.ToLower(strings.TrimSpace(domain.MailRouting))
	if currentRouting == "" {
		currentRouting = models.DomainMailRoutingLocal
	}
	routingChanged := currentRouting != routing
	mailPolicyChanged := models.NormalizeMTASTSMode(domain.MTASTSMode) != models.MTASTSModeNone
	clearMailPolicy := routing == models.DomainMailRoutingRemote && mailPolicyChanged
	if !routingChanged && !clearMailPolicy {
		httputil.RespondJSON(w, http.StatusOK, domain)
		return
	}
	if clearMailPolicy {
		if err := h.domains.SetMailRoutingAndMTASTSMode(r.Context(), domain.ID, routing, models.MTASTSModeNone); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "mail_routing_update_failed")
			return
		}
		domain.MTASTSMode = models.MTASTSModeNone
	} else if err := h.domains.SetMailRouting(r.Context(), domain.ID, routing); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "mail_routing_update_failed")
		return
	}
	domain.MailRouting = routing
	if routingChanged {
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
		})
	}
	if mailPolicyChanged {
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventDomainMailPolicyChanged, AccountID: accountID, Domain: domain,
		})
	}
	auditFields := map[string]string{
		"field":        "mail_routing",
		"mail_routing": routing,
	}
	if mailPolicyChanged {
		auditFields["mta_sts_mode"] = models.MTASTSModeNone
	}
	if !routingChanged {
		auditFields["field"] = "mta_sts_mode"
	}
	h.audit.Log(r, models.AuditUpdate, "domain", domain.ID.String(), auditFields)
	httputil.RespondJSON(w, http.StatusOK, domain)
}

// SetDomainMTASTSMode sets a domain's MTA-STS policy mode
// (none|testing|enforce). Changing it republishes or retracts the
// _mta-sts DNS records and re-renders the agent-served policy host via
// EventDomainMailPolicyChanged.
func (h *Handler) SetDomainMTASTSMode(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		MTASTSMode string `json:"mta_sts_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if !models.ValidMTASTSMode(req.MTASTSMode) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_mta_sts_mode")
		return
	}
	mode := models.NormalizeMTASTSMode(req.MTASTSMode)
	if strings.EqualFold(strings.TrimSpace(domain.MailRouting), models.DomainMailRoutingRemote) && mode != models.MTASTSModeNone {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "mta_sts_requires_local_mail_routing")
		return
	}
	if models.NormalizeMTASTSMode(domain.MTASTSMode) == mode {
		httputil.RespondJSON(w, http.StatusOK, domain)
		return
	}
	if err := h.domains.SetMTASTSMode(r.Context(), domain.ID, mode); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "mta_sts_update_failed")
		return
	}
	domain.MTASTSMode = mode
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainMailPolicyChanged, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditUpdate, "domain", domain.ID.String(), map[string]string{
		"field":        "mta_sts_mode",
		"mta_sts_mode": mode,
	})
	httputil.RespondJSON(w, http.StatusOK, domain)
}

func (h *Handler) ListDomainRedirects(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	redirects, err := h.redirects.ListByDomain(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "redirects_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, redirects)
}

func (h *Handler) CreateDomainRedirect(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		SourcePath   string `json:"source_path"`
		TargetURL    string `json:"target_url"`
		StatusCode   int    `json:"status_code"`
		PreservePath bool   `json:"preserve_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	source, errCode := normalizeRedirectSourcePath(req.SourcePath)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	var target string
	if models.IsRuleRedirect(source, strings.TrimSpace(req.TargetURL)) {
		// A folder with everything under it, or a target on this domain.
		target = strings.TrimSpace(req.TargetURL)
		errCode = models.CheckRuleRedirect(source, target, req.PreservePath)
	} else {
		target, errCode = normalizeRedirectTargetURL(req.TargetURL, req.PreservePath)
	}
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	statusCode := req.StatusCode
	if statusCode == 0 {
		statusCode = 301
	}
	if !validRedirectStatusCode(statusCode) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_redirect_status_code")
		return
	}

	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	redirects := repo.NewDomainRedirectRepo(tx)
	if models.IsRuleRedirect(source, target) {
		if code := ruleRedirectLimit(r, redirects, domainID); code != "" {
			status := http.StatusUnprocessableEntity
			if code == "redirects_list_failed" {
				status = http.StatusInternalServerError
			}
			httputil.RespondError(w, status, code)
			return
		}
	} else if req.PreservePath && source != "/" {
		rules, err := repo.NewDomainSiteRuleRepo(tx).ListByDomain(r.Context(), domainID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
			return
		}
		for _, rule := range rules {
			if rule.Kind == models.SiteRuleFrontController && rule.Path+"/" == source {
				httputil.RespondError(w, http.StatusConflict, "site_rule_overlaps_redirect")
				return
			}
		}
	}
	redirect := &models.DomainRedirect{
		AccountID:    accountID,
		DomainID:     domainID,
		SourcePath:   source,
		TargetURL:    target,
		StatusCode:   statusCode,
		PreservePath: req.PreservePath,
	}
	dirs, err := repo.NewProtectedDirectoryRepo(tx).ListPathsByDomain(r.Context(), accountID, domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "protected_directories_list_failed")
		return
	}
	for _, dir := range dirs {
		if models.RedirectOnProtectedPath(*redirect, dir.Path) {
			httputil.RespondError(w, http.StatusConflict, "redirect_overlaps_protected_directory")
			return
		}
	}
	if err := redirects.Create(r.Context(), redirect); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "redirect_already_exists")
		} else {
			httputil.RespondError(w, http.StatusInternalServerError, "redirect_save_failed")
		}
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "redirect_save_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditCreate, "domain_redirect", redirect.ID.String(), map[string]string{
		"domain":      domain.Name,
		"source_path": redirect.SourcePath,
		"target_url":  redirect.TargetURL,
	})
	httputil.RespondJSON(w, http.StatusCreated, redirect)
}

func (h *Handler) DeleteDomainRedirect(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	redirectID, err := uuid.Parse(chi.URLParam(r, "redirectID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_redirect_id")
		return
	}
	redirect, err := h.redirects.FindByID(r.Context(), redirectID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "redirect_lookup_failed")
		return
	}
	if redirect == nil || redirect.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "redirect_not_found")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), redirect.DomainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	if err := h.redirects.Delete(r.Context(), redirectID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "redirect_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditDelete, "domain_redirect", redirectID.String(), map[string]string{
		"domain":      domain.Name,
		"source_path": redirect.SourcePath,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ruleRedirectLimit refuses a redirect in the rule form past the node's
// limit for the domain.
func ruleRedirectLimit(r *http.Request, redirects *repo.DomainRedirectRepo, domainID uuid.UUID) string {
	existing, err := redirects.ListByDomain(r.Context(), domainID)
	if err != nil {
		return "redirects_list_failed"
	}
	n := 0
	for _, e := range existing {
		if models.IsRuleRedirect(e.SourcePath, e.TargetURL) {
			n++
		}
	}
	if n >= models.DomainMaxRuleRedirects {
		return "redirects_limit_reached"
	}
	return ""
}

func normalizeRedirectSourcePath(input string) (string, string) {
	source := strings.TrimSpace(input)
	if source == "" {
		source = "/"
	}
	if !strings.HasPrefix(source, "/") || len(source) > 512 || (strings.Contains(source, "*") && !strings.HasSuffix(source, "/*")) {
		return "", "invalid_redirect_source_path"
	}
	if strings.ContainsAny(source, "?#;${}\\") {
		return "", "invalid_redirect_source_path"
	}
	if models.ReservedSitePath(source) {
		return "", "invalid_redirect_source_path"
	}
	for _, r := range source {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", "invalid_redirect_source_path"
		}
	}
	return source, ""
}

func normalizeRedirectTargetURL(input string, preservePath bool) (string, string) {
	target := strings.TrimSpace(input)
	if target == "" {
		return "", "invalid_redirect_target_url"
	}
	// The node refuses the same characters for an exact or prefix redirect.
	if strings.ContainsAny(target, " \t\r\n$;{}\\#'\"") {
		return "", "invalid_redirect_target_url"
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", "invalid_redirect_target_url"
	}
	if preservePath {
		target = strings.TrimRight(target, "/")
	}
	return target, ""
}

func validRedirectStatusCode(code int) bool {
	switch code {
	case 301, 302, 307, 308:
		return true
	default:
		return false
	}
}

// docRootSafeRe matches document roots that contain only safe path characters.
// Allowed: letters, digits, dot, underscore, forward-slash, hyphen.
// Rejected: anything that the shell could interpret as a metacharacter
// (semicolon, dollar, backtick, pipe, ampersand, parentheses, angle brackets,
// space, newline, etc.).
var docRootSafeRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

func normalizeTenantDocumentRoot(input string) (string, string) {
	raw := strings.TrimSpace(strings.ReplaceAll(input, "\\", "/"))
	if raw == "" || raw == "." {
		return "public_html", ""
	}
	if strings.HasPrefix(raw, "/") {
		return "", "invalid_document_root"
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", "invalid_document_root"
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "." {
		return "public_html", ""
	}
	// Reject shell-unsafe characters — defence in depth against cron injection.
	if !docRootSafeRe.MatchString(cleaned) {
		return "", "invalid_document_root"
	}
	return cleaned, ""
}

// normalizeSubdomainDocumentRoot applies the domain document-root rules to a
// subdomain. A subdomain may also name a directory inside the account's own
// home by its absolute path; it is stored home-relative like every other
// document root. Any other absolute path, the home itself, and an empty
// value are rejected.
func normalizeSubdomainDocumentRoot(input, homeDir string) (string, string) {
	raw := strings.TrimSpace(strings.ReplaceAll(input, "\\", "/"))
	if raw == "" || path.Clean(raw) == "." {
		return "", "invalid_document_root"
	}
	if strings.HasPrefix(raw, "/") {
		home := path.Clean(strings.TrimSpace(homeDir))
		if !strings.HasPrefix(home, "/") || home == "/" {
			return "", "invalid_document_root"
		}
		rel, ok := strings.CutPrefix(raw, home+"/")
		if !ok || path.Clean("/"+rel) == "/" {
			return "", "invalid_document_root"
		}
		raw = rel
	}
	return normalizeTenantDocumentRoot(raw)
}

func domainDocumentRootOrDefault(input string) string {
	if strings.TrimSpace(input) == "" {
		return "public_html"
	}
	return input
}

// SetDomainSSL flips a domain's HTTPS state after creation. The
// SSL provisioning is asynchronous: setting ssl_enabled=true asks
// the agent's ACME renewer to issue a Let's Encrypt cert on its
// next sync; the cert appears in the tenant's nginx vhost once
// issued. Setting ssl_enabled=false is immediate — nginx is
// re-rendered without the listen-443 block.
//
// The endpoint exists separately from generic domain metadata edits so
// SSL and document-root changes keep narrow validation and audit paths.
func (h *Handler) SetDomainSSL(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if domain.SSLEnabled == *req.Enabled {
		httputil.RespondJSON(w, http.StatusOK, domain)
		return
	}

	if err := h.domains.SetSSLEnabled(r.Context(), domainID, *req.Enabled); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ssl_toggle_failed")
		return
	}
	domain.SSLEnabled = *req.Enabled

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditUpdate, "domain", domainID.String(), map[string]string{
		"field":   "ssl_enabled",
		"enabled": strconv.FormatBool(*req.Enabled),
	})
	httputil.RespondJSON(w, http.StatusOK, domain)
}

// RemoveDomain deletes a domain and cascades to all attached
// resources: its forwarders, mailboxes and subdomains, and, when no
// other live site of the account serves its document root, the
// document_root files on the agent and the databases linked via
// domain_id. A parked domain never removes files. The versions of a static
// site are deleted later, once the node dropped the domain, and the folder
// the domain served before its first deploy stays. The response and the
// audit entry say which happened ("wiped", "scheduled", "shared", "kept" or
// "failed").
// Recovery from accidental delete is the backup system's job, not
// built-in soft-delete + undo. The `keep_files=true` query param skips
// the file and database cascade. Mail and subdomains go with the
// domain either way; their node deletions are attempted before the
// domain deletion.
func (h *Handler) RemoveDomain(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	accountID := mw.AccountIDFromCtx(r.Context())
	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	defer tx.Rollback() //nolint:errcheck
	// The zone's removal is recorded under the DNS fleet lock, which is
	// taken before the domain row lock.
	if err := repo.LockDNSFleetActivation(r.Context(), tx); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	// Whoever changes a static site locks it before its domain.
	if err := staticsite.LockSite(r.Context(), tx, domainID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	domains := repo.NewDomainRepo(tx)
	domain, err := domains.FindByIDForUpdate(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	if mw.AccountKindFromCtx(r.Context()) == models.KindStatic && domain.Type == models.DomainTypeParked {
		httputil.RespondError(w, http.StatusConflict, "static_account")
		return
	}
	keepFiles := r.URL.Query().Get("keep_files") == "true"

	forwarders := repo.NewEmailForwarderRepo(tx)
	fwds, err := forwarders.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarder_cleanup_failed")
		return
	}
	for i := range fwds {
		if err := forwarders.Delete(r.Context(), fwds[i].ID); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "forwarder_cleanup_failed")
			return
		}
	}
	emails := repo.NewEmailAccountRepo(tx)
	mailboxes, err := emails.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "mailbox_cleanup_failed")
		return
	}
	for i := range mailboxes {
		if err := emails.Delete(r.Context(), mailboxes[i].ID); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "mailbox_cleanup_failed")
			return
		}
	}
	subdomains := repo.NewSubdomainRepo(tx)
	subs, err := subdomains.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "subdomain_cleanup_failed")
		return
	}
	for i := range subs {
		if err := subdomains.Delete(r.Context(), subs[i].ID); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "subdomain_cleanup_failed")
			return
		}
	}
	static, err := h.staticSites.RemoveDomain(r.Context(), tx, domain, keepFiles)
	if respondZoneAdmission(w, err) {
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "domain delete: static site", "domain_id", domain.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	if err := domains.Delete(r.Context(), domain.ID); err != nil {
		if respondZoneAdmission(w, err) {
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_delete_failed")
		return
	}
	files := domainFilesKept
	var linkedDBs []models.Database
	switch {
	case keepFiles:
	case static.Folder != staticsite.SiteFolderNone:
		// Turning off static hosting puts the original root back. Keep it
		// and its databases even when only the versions remain.
		files = string(static.Folder)
	default:
		files, linkedDBs, err = h.cleanupDomainFiles(context.WithoutCancel(r.Context()), accountID, domain)
		if err != nil {
			slog.WarnContext(r.Context(), "domain data cleanup failed", "domain_id", domain.ID, "error", err)
		}
	}
	// Attempt child cleanup before the domain in one background batch.
	// A failed child push must not strand the remaining committed deletions.
	// Routing queries run during Emit, before the detached batch starts.
	eventCtx, cancelEvents := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancelEvents()
	pushCtx, runPushes := service.OrderedAgentPushes(eventCtx)
	for i := range fwds {
		fwd := &fwds[i]
		h.events.Emit(pushCtx, service.Event{
			Type: service.EventEmailForwarderDeleted, AccountID: accountID, Forwarder: fwd,
		})
		h.audit.Log(r, models.AuditDelete, "email_forwarder", fwd.ID.String(), map[string]string{"reason": "domain_removed"})
	}
	for i := range mailboxes {
		email := &mailboxes[i]
		h.events.Emit(pushCtx, service.Event{
			Type: service.EventEmailDeleted, AccountID: accountID, Email: email,
		})
		h.audit.Log(r, models.AuditDelete, "email_account", email.ID.String(), map[string]string{"reason": "domain_removed"})
	}
	for i := range subs {
		sub := &subs[i]
		h.events.Emit(pushCtx, service.Event{
			Type: service.EventSubdomainDeleted, AccountID: accountID, Subdomain: sub,
		})
		h.audit.Log(r, models.AuditDelete, "subdomain", sub.ID.String(), map[string]string{"reason": "domain_removed"})
	}
	for i := range linkedDBs {
		db := &linkedDBs[i]
		h.events.Emit(pushCtx, service.Event{
			Type: service.EventDatabaseDeleted, AccountID: accountID, Database: db,
		})
		h.audit.Log(r, models.AuditDelete, "database", db.ID.String(), map[string]string{"name": db.Name, "reason": "domain_removed"})
	}
	h.staticSites.DomainRemoved(pushCtx, static)
	h.events.Emit(pushCtx, service.Event{
		Type: service.EventDomainDeleted, AccountID: accountID, Domain: domain,
	})
	runPushes()
	h.audit.Log(r, models.AuditDelete, "domain", domainID.String(), map[string]string{
		"keep_files": strconv.FormatBool(keepFiles),
		"files":      files,
	})

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted", "files": files})
}

// What RemoveDomain did with a deleted domain's document root. That of a
// static site is the site's folder, and its fate is the staticsite package's
// word: kept, shared, or scheduled when the node deletes it later.
const (
	domainFilesKept   = "kept"   // the caller asked to keep them
	domainFilesShared = "shared" // another live site serves them
	domainFilesWiped  = "wiped"
	domainFilesFailed = "failed" // removal could not be confirmed
)

// cleanupDomainFiles runs after the domain deletion commits. Its account
// lock is the same one used by creates and document-root changes, and spans
// the overlap check and the file RPC. Recheck after acquiring it: a site may
// have claimed the directory between the delete commit and this transaction.
// Keeping one transaction at a time avoids holding a pooled connection while
// waiting for a second transaction to start.
func (h *Handler) cleanupDomainFiles(ctx context.Context, accountID uuid.UUID, domain *models.Domain) (string, []models.Database, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return domainFilesFailed, nil, fmt.Errorf("begin domain cleanup: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	account, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, accountID)
	if err != nil {
		return domainFilesFailed, nil, fmt.Errorf("lock domain account: %w", err)
	}
	if account == nil || account.Status == models.StatusDeleted {
		return domainFilesFailed, nil, errors.New("domain account is no longer active")
	}
	files, root, err := domainFilesDisposition(ctx, tx, account, domain)
	if err != nil {
		return domainFilesFailed, nil, err
	}
	if files != domainFilesWiped {
		return files, nil, nil
	}
	// Prepare the database removals before touching files, but commit only
	// after a confirmed wipe. A failed wipe must leave app databases usable.
	databases := repo.NewDatabaseRepo(tx)
	linkedDBs, err := databases.ListByDomain(ctx, domain.ID)
	if err != nil {
		return domainFilesFailed, nil, fmt.Errorf("list linked databases: %w", err)
	}
	for i := range linkedDBs {
		if err := databases.Delete(ctx, linkedDBs[i].ID); err != nil {
			return domainFilesFailed, nil, fmt.Errorf("delete linked database: %w", err)
		}
	}
	if err := h.wipeDocumentRoot(ctx, account, root); err != nil {
		return domainFilesFailed, nil, err
	}
	if err := tx.Commit(); err != nil {
		return domainFilesFailed, nil, fmt.Errorf("commit domain cleanup: %w", err)
	}
	return domainFilesWiped, linkedDBs, nil
}

// domainFilesDisposition decides whether deleting domain may wipe its
// document root. A parked domain serves its target's directory, and an
// addon can share a directory with another site, so the wipe is allowed
// only when no other live site of the account serves that directory or
// one inside it. The domain and its subdomains are already deleted, so
// the rows it sees are the sites that remain.
func domainFilesDisposition(ctx context.Context, tx *sql.Tx, account *models.Account, domain *models.Domain) (string, string, error) {
	if domain.Type == models.DomainTypeParked {
		return domainFilesShared, "", nil
	}
	root, ok := homeRelativeDocumentRoot(account.HomeDir, domainDocumentRootOrDefault(domain.DocumentRoot))
	if !ok {
		return domainFilesShared, "", nil
	}
	domains, err := repo.NewDomainRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return "", "", fmt.Errorf("list domains: %w", err)
	}
	subs, err := repo.NewSubdomainRepo(tx).ListByAccount(ctx, account.ID)
	if err != nil {
		return "", "", fmt.Errorf("list subdomains: %w", err)
	}
	// A static site also needs its versions while it is off, and the folder
	// it goes back to.
	others, err := repo.NewStaticSiteRepo(tx).AccountFolders(ctx, account.ID, domain.ID)
	if err != nil {
		return "", "", err
	}
	for i := range domains {
		others = append(others, domains[i].DocumentRoot)
	}
	for i := range subs {
		others = append(others, subs[i].DocumentRoot)
	}
	if documentRootInUse(account.HomeDir, root, others) {
		return domainFilesShared, "", nil
	}
	return domainFilesWiped, root, nil
}

// documentRootInUse reports whether any of others is root itself or a
// directory inside it. A root that cannot be placed inside the home
// counts as in use, so an unexpected layout keeps the files.
func documentRootInUse(home, root string, others []string) bool {
	root, ok := homeRelativeDocumentRoot(home, root)
	if !ok {
		return true
	}
	for _, other := range others {
		rel, ok := homeRelativeDocumentRoot(home, domainDocumentRootOrDefault(other))
		if !ok || rel == root || strings.HasPrefix(rel, root+"/") {
			return true
		}
	}
	return false
}

// homeRelativeDocumentRoot cleans a stored document root to its
// home-relative form. Stored roots are home-relative, but an absolute
// path inside the home is accepted by the node too.
func homeRelativeDocumentRoot(home, docroot string) (string, bool) {
	p := path.Clean(strings.TrimSpace(docroot))
	if strings.HasPrefix(p, "/") {
		home = path.Clean(strings.TrimSpace(home))
		if !strings.HasPrefix(home, "/") || home == "/" {
			return "", false
		}
		rel, ok := strings.CutPrefix(p, home+"/")
		if !ok {
			return "", false
		}
		p = rel
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	return p, true
}

// wipeDocumentRoot removes a deleted domain's document root on its node.
// The caller holds the account resource lock until this returns.
func (h *Handler) wipeDocumentRoot(ctx context.Context, account *models.Account, root string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if h.applyPusher == nil {
		return errors.New("agent dialer not configured")
	}
	if account.NodeID == nil {
		return errors.New("account has no node")
	}
	client, err := h.applyPusher.FilesClient(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("connect to file service: %w", err)
	}
	defer func() { _ = client.Close() }()

	resp, err := client.Files().Delete(ctx, &agentv1.DeleteRequest{
		TenantId: account.ID.String(),
		Path:     root,
	})
	if err != nil {
		return fmt.Errorf("delete document root: %w", err)
	}
	if !resp.GetSuccess() {
		return errors.New("file service did not confirm deletion")
	}
	return nil
}

// --- Subdomains ---

// ListSubdomains returns subdomains for a domain owned by the caller.
func (h *Handler) ListSubdomains(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	subs, err := h.subdomains.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "subdomains_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, subs)
}

// subdomainPrefixRe matches a valid DNS label sequence: one or more
// dot-separated labels, each 1-63 chars of [a-z0-9] with optional interior
// hyphens and no leading/trailing hyphen. This is what can prefix the parent
// domain to form an FQDN, so an empty or malformed prefix is rejected before
// it can persist and emit an invalid empty-name ("name must be non-empty")
// record on the agent's knot zone.
var subdomainPrefixRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// maxSubdomainPrefixLen is what the prefix column holds.
const maxSubdomainPrefixLen = 100

// normalizeSubdomainPrefix lowercases and trims the prefix and reports
// whether it is a valid subdomain label sequence.
func normalizeSubdomainPrefix(raw string) (string, bool) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" || len(p) > maxSubdomainPrefixLen || !subdomainPrefixRe.MatchString(p) {
		return "", false
	}
	return p, true
}

// AddSubdomain adds a subdomain under a domain owned by the caller.
// Enforces plan limit.
func (h *Handler) AddSubdomain(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	accountID := domain.AccountID

	var req struct {
		Prefix       string `json:"prefix"`
		DocumentRoot string `json:"document_root"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	prefix, ok := normalizeSubdomainPrefix(req.Prefix)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_subdomain_prefix")
		return
	}
	if err := h.domainNames.CheckNewSubdomain(r.Context(), accountID, prefix, domain); err != nil {
		switch {
		case errors.Is(err, service.ErrDomainNameInvalid):
			httputil.RespondError(w, http.StatusBadRequest, "invalid_subdomain_prefix")
		case errors.Is(err, service.ErrDomainNameTaken):
			httputil.RespondError(w, http.StatusConflict, "subdomain_already_exists")
		default:
			respondDomainNameError(w, err)
		}
		return
	}

	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	dr, errCode := normalizeSubdomainDocumentRoot(req.DocumentRoot, account.HomeDir)
	if errCode != "" {
		httputil.RespondError(w, http.StatusBadRequest, errCode)
		return
	}

	sub := &models.Subdomain{
		DomainID:     domain.ID,
		AccountID:    accountID,
		Prefix:       prefix,
		DocumentRoot: dr,
		Status:       models.DomainStatusActive,
	}

	if err := h.limits.AddSubdomain(r.Context(), sub); err != nil {
		if respondLimitError(w, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		respondCreateError(w, err, "subdomain_already_exists", "subdomain_create_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventSubdomainCreated, AccountID: accountID, Subdomain: sub,
	})
	h.audit.Log(r, models.AuditCreate, "subdomain", sub.ID.String(), map[string]string{"prefix": prefix})
	httputil.RespondJSON(w, http.StatusCreated, sub)
}

// RemoveSubdomain deletes a subdomain owned by the caller. The row is
// loaded first so the ownership check and the delete event both see its
// prefix and parent domain.
func (h *Handler) RemoveSubdomain(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	subdomainID, err := uuid.Parse(chi.URLParam(r, "subdomainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_subdomain_id")
		return
	}
	sub, err := h.subdomains.FindByID(r.Context(), subdomainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "subdomain_lookup_failed")
		return
	}
	if sub == nil || sub.AccountID != accountID || sub.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "subdomain_not_found")
		return
	}
	// Legacy rows can pair the caller's account with a foreign parent.
	// The delete event changes that parent's DNS zone as well as the vhost.
	if _, ok := h.accountDomainByID(w, r, sub.DomainID); !ok {
		return
	}
	if err := h.subdomains.Delete(r.Context(), sub.ID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "subdomain_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventSubdomainDeleted, AccountID: accountID, Subdomain: sub,
	})
	h.audit.Log(r, models.AuditDelete, "subdomain", sub.ID.String(), map[string]string{"prefix": sub.Prefix})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Email Accounts ---

// ListEmailAccounts returns the mailboxes of a domain owned by the caller.
func (h *Handler) ListEmailAccounts(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	emails, err := h.emails.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_accounts_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, emails)
}

// ListAccountEmailAccounts returns the caller's mailboxes on all of its
// live domains.
func (h *Handler) ListAccountEmailAccounts(w http.ResponseWriter, r *http.Request) {
	emails, err := h.emails.ListByAccount(r.Context(), mw.AccountIDFromCtx(r.Context()))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_accounts_list_failed")
		return
	}
	if emails == nil {
		emails = []models.EmailAccount{}
	}
	httputil.RespondJSON(w, http.StatusOK, emails)
}

// GetEmailAccount returns one live mailbox of the caller on a live domain.
func (h *Handler) GetEmailAccount(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	httputil.RespondJSON(w, http.StatusOK, email)
}

// UpdateEmailAccountQuota changes a mailbox's quota. It refuses a quota
// below the mailbox's recorded usage: the node would refuse new mail until
// the mailbox is cleaned up, so the tenant cleans up first. The usage is
// the one the node last reported or a storage check refreshed, as stored
// when the quota is written.
func (h *Handler) UpdateEmailAccountQuota(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	var req struct {
		QuotaMB int `json:"quota_mb"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.QuotaMB < 1 {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_quota")
		return
	}
	if req.QuotaMB == email.QuotaMB {
		httputil.RespondJSON(w, http.StatusOK, email)
		return
	}
	if _, err := h.limits.EmailQuotaLimit(r.Context(), accountID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "quota_limit_lookup_failed")
		return
	}
	if err := h.limits.CanSetEmailQuota(r.Context(), accountID, req.QuotaMB); err != nil {
		httputil.RespondError(w, http.StatusForbidden, err.Error())
		return
	}
	if err := h.emails.UpdateQuota(r.Context(), email.ID, req.QuotaMB); err != nil {
		if errors.Is(err, repo.ErrEmailQuotaBelowUsage) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "quota_below_usage")
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "email_account_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "email_quota_update_failed")
		return
	}
	email.QuotaMB = req.QuotaMB
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: accountID, Email: email,
	})
	h.audit.Log(r, models.AuditUpdate, "email_account", email.ID.String(), map[string]string{
		"field": "quota", "quota_mb": strconv.Itoa(req.QuotaMB),
	})
	httputil.RespondJSON(w, http.StatusOK, email)
}

// UpdateEmailAccountSuspension replaces a mailbox's suspension flags: its
// login, its incoming mail and its outgoing mail, each withdrawn on its own.
// The body names all three, so a client never changes a part it did not
// show. Suspending the login also ends the mailbox's webmail sessions.
func (h *Handler) UpdateEmailAccountSuspension(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}
	var req struct {
		Login    *bool `json:"login"`
		Incoming *bool `json:"incoming"`
		Outgoing *bool `json:"outgoing"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Login == nil || req.Incoming == nil || req.Outgoing == nil {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_suspension")
		return
	}
	want := models.MailboxSuspension{Login: *req.Login, Incoming: *req.Incoming, Outgoing: *req.Outgoing}
	if want == email.Suspension() {
		httputil.RespondJSON(w, http.StatusOK, email)
		return
	}
	if err := h.emails.UpdateSuspension(r.Context(), email.ID, want); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "email_account_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "email_suspension_update_failed")
		return
	}
	email.LoginSuspended, email.IncomingSuspended, email.OutgoingSuspended = want.Login, want.Incoming, want.Outgoing
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: accountID, Email: email,
	})
	h.audit.Log(r, models.AuditUpdate, "email_account", email.ID.String(), map[string]string{
		"field": "suspension", "suspended": suspendedParts(want),
	})
	httputil.RespondJSON(w, http.StatusOK, email)
}

// suspendedParts names the withdrawn parts for the audit log, or "none".
func suspendedParts(s models.MailboxSuspension) string {
	var parts []string
	for _, p := range []struct {
		name string
		on   bool
	}{{"login", s.Login}, {"incoming", s.Incoming}, {"outgoing", s.Outgoing}} {
		if p.on {
			parts = append(parts, p.name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

// CreateEmailAccount adds a mailbox under a domain owned by the caller.
func (h *Handler) CreateEmailAccount(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, domainName, ok := h.accountMailDomain(w, r, accountID)
	if !ok {
		return
	}

	var req struct {
		LocalPart string `json:"local_part"`
		Password  string `json:"password"`
		QuotaMB   int    `json:"quota_mb"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "local_part", req.LocalPart)
	httputil.ValidateRequired(errs, "password", req.Password)
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}
	// The node keys every mailbox by its lower-case address, so storing the
	// canonical form keeps two spellings from becoming two rows.
	localPart := strings.ToLower(strings.TrimSpace(req.LocalPart))
	if _, _, ok := models.ParseEmailAddress(localPart + "@" + domainName); !ok {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_local_part")
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "password_hash_failed")
		return
	}

	maxQuota, err := h.limits.EmailQuotaLimit(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "quota_limit_lookup_failed")
		return
	}
	quota := req.QuotaMB
	if quota <= 0 {
		// Unspecified: default to the plan's per-mailbox cap (or 250 if the
		// plan is unlimited) rather than a fixed value that could exceed it.
		if maxQuota > 0 {
			quota = maxQuota
		} else {
			quota = 250
		}
	}
	if err := h.limits.CanSetEmailQuota(r.Context(), accountID, quota); err != nil {
		httputil.RespondError(w, http.StatusForbidden, err.Error())
		return
	}

	email := &models.EmailAccount{
		AccountID:    accountID,
		DomainID:     domain.ID,
		LocalPart:    localPart,
		PasswordHash: hash,
		QuotaMB:      quota,
		Status:       models.EmailStatusActive,
	}

	if err := h.limits.AddEmailAccount(r.Context(), email); err != nil {
		if respondLimitError(w, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		respondCreateError(w, err, fmt.Sprintf("email %s already exists", localPart), "email_create_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailCreated, AccountID: accountID, Email: email,
	})
	h.audit.Log(r, models.AuditCreate, "email_account", email.ID.String(), map[string]string{"local_part": localPart})
	httputil.RespondJSON(w, http.StatusCreated, email)
}

func (h *Handler) ResetEmailAccountPassword(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	emailID, err := uuid.Parse(chi.URLParam(r, "emailID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_email_id")
		return
	}

	email, err := h.emails.FindByID(r.Context(), emailID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_lookup_failed")
		return
	}
	if email == nil || email.AccountID != accountID || email.Status == models.EmailStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "email_not_found")
		return
	}
	if _, ok := h.accountDomainByID(w, r, email.DomainID); !ok {
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "password", req.Password)
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "password_hash_failed")
		return
	}
	if err := h.emails.UpdatePassword(r.Context(), email.ID, hash); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_password_update_failed")
		return
	}
	email.PasswordHash = hash

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: accountID, Email: email,
	})
	h.audit.Log(r, models.AuditUpdate, "email_account", email.ID.String(), map[string]string{"field": "password"})
	httputil.RespondJSON(w, http.StatusOK, email)
}

func (h *Handler) UpdateEmailAccountAutoresponder(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	emailID, err := uuid.Parse(chi.URLParam(r, "emailID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_email_id")
		return
	}

	email, err := h.emails.FindByID(r.Context(), emailID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_lookup_failed")
		return
	}
	if email == nil || email.AccountID != accountID || email.Status == models.EmailStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "email_not_found")
		return
	}
	if _, ok := h.accountDomainByID(w, r, email.DomainID); !ok {
		return
	}

	var req struct {
		Enabled bool   `json:"enabled"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	subject, body, errCode := normalizeAutoresponder(req.Enabled, req.Subject, req.Body)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	if err := h.emails.UpdateAutoresponder(r.Context(), email.ID, req.Enabled, subject, body); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_autoresponder_update_failed")
		return
	}

	email.AutoresponderEnabled = req.Enabled
	email.AutoresponderSubject = subject
	email.AutoresponderBody = body
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: accountID, Email: email,
	})
	h.audit.Log(r, models.AuditUpdate, "email_account", email.ID.String(), map[string]string{
		"field":   "autoresponder",
		"enabled": strconv.FormatBool(req.Enabled),
	})
	httputil.RespondJSON(w, http.StatusOK, email)
}

// normalizeAutoresponder cleans the auto-reply text. A disabled auto-reply
// keeps its text so turning it back on does not start from blank, so the
// text is only required when enabled.
func normalizeAutoresponder(enabled bool, subject, body string) (string, string, string) {
	subject = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(subject))
	body = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
	switch {
	case enabled && subject == "":
		return "", "", "autoresponder_subject_required"
	case len(subject) > 255:
		return "", "", "autoresponder_subject_too_long"
	case enabled && body == "":
		return "", "", "autoresponder_body_required"
	case len(body) > 10000:
		return "", "", "autoresponder_body_too_long"
	default:
		return subject, body, ""
	}
}

func (h *Handler) DeleteEmailAccount(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	emailID, err := uuid.Parse(chi.URLParam(r, "emailID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_email_id")
		return
	}
	// Load before delete so the event carries the local_part/domain the
	// agent needs to identify the resource.
	email, err := h.emails.FindByID(r.Context(), emailID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_lookup_failed")
		return
	}
	if email == nil || email.AccountID != accountID || email.Status == models.EmailStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "email_not_found")
		return
	}
	if _, ok := h.accountDomainByID(w, r, email.DomainID); !ok {
		return
	}
	if err := h.emails.Delete(r.Context(), emailID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailDeleted, AccountID: email.AccountID, Email: email,
	})
	h.audit.Log(r, models.AuditDelete, "email_account", emailID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Email Forwarders ---

// ListAccountEmailForwarders returns the caller's forwarders on all of
// its live domains.
func (h *Handler) ListAccountEmailForwarders(w http.ResponseWriter, r *http.Request) {
	fwds, err := h.forwarders.ListByAccount(r.Context(), mw.AccountIDFromCtx(r.Context()))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarders_list_failed")
		return
	}
	if fwds == nil {
		fwds = []models.EmailForwarder{}
	}
	httputil.RespondJSON(w, http.StatusOK, fwds)
}

func (h *Handler) ListEmailForwarders(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.StatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	fwds, err := h.forwarders.ListByDomain(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarders_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, fwds)
}

func (h *Handler) CreateEmailForwarder(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, domainName, ok := h.accountMailDomain(w, r, accountID)
	if !ok {
		return
	}

	var req struct {
		Source      string `json:"source"`
		Destination string `json:"destination"`
		CatchAll    bool   `json:"catch_all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	source, errCode := normalizeForwarderSource(req.Source, domainName, req.CatchAll)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	destination, errCode := normalizeForwarderDestination(req.Destination)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}

	fwd := &models.EmailForwarder{
		AccountID:   accountID,
		DomainID:    domain.ID,
		Source:      source,
		Destination: destination,
	}

	if err := h.limits.AddEmailForwarder(r.Context(), fwd); err != nil {
		if respondLimitError(w, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		respondCreateError(w, err, "forwarder_already_exists", "forwarder_create_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailForwarderCreated, AccountID: accountID, Forwarder: fwd,
	})
	h.audit.Log(r, models.AuditCreate, "email_forwarder", fwd.ID.String(), map[string]string{"source": source, "destination": destination})
	httputil.RespondJSON(w, http.StatusCreated, fwd)
}

// UpdateEmailForwarder changes a forwarder's source or destination on its
// own domain. The node gets the new pair before it loses the old one.
func (h *Handler) UpdateEmailForwarder(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	forwarderID, err := uuid.Parse(chi.URLParam(r, "forwarderID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_forwarder_id")
		return
	}
	previous, err := h.forwarders.FindByID(r.Context(), forwarderID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarder_lookup_failed")
		return
	}
	if previous == nil || previous.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "forwarder_not_found")
		return
	}
	var req struct {
		Source      string `json:"source"`
		Destination string `json:"destination"`
		CatchAll    bool   `json:"catch_all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	_, domainName, ok := h.accountMailDomainByID(w, r, accountID, previous.DomainID)
	if !ok {
		return
	}
	source, errCode := normalizeForwarderSource(req.Source, domainName, req.CatchAll)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	destination, errCode := normalizeForwarderDestination(req.Destination)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	if source == previous.Source && destination == previous.Destination {
		httputil.RespondJSON(w, http.StatusOK, previous)
		return
	}

	updated := *previous
	updated.Source, updated.Destination = source, destination
	// The pair the update replaced, read under its row lock. A racing edit
	// may have changed it since the lookup above.
	replaced, err := h.forwarders.Update(r.Context(), &updated)
	if err != nil {
		switch {
		case errors.Is(err, repo.ErrEmailForwarderExists):
			httputil.RespondError(w, http.StatusConflict, "forwarder_already_exists")
		case errors.Is(err, sql.ErrNoRows):
			httputil.RespondError(w, http.StatusNotFound, "forwarder_not_found")
		default:
			httputil.RespondError(w, http.StatusInternalServerError, "forwarder_update_failed")
		}
		return
	}
	if replaced.Source == updated.Source && replaced.Destination == updated.Destination {
		httputil.RespondJSON(w, http.StatusOK, updated)
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailForwarderUpdated, AccountID: accountID, Forwarder: &updated, PreviousForwarder: replaced,
	})
	h.audit.Log(r, models.AuditUpdate, "email_forwarder", updated.ID.String(), map[string]string{
		"source": source, "destination": destination,
		"previous_source": replaced.Source, "previous_destination": replaced.Destination,
	})
	httputil.RespondJSON(w, http.StatusOK, updated)
}

func (h *Handler) DeleteEmailForwarder(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	forwarderID, err := uuid.Parse(chi.URLParam(r, "forwarderID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_forwarder_id")
		return
	}
	// Load before delete so the event carries the source/destination
	// the agent needs to identify the resource.
	fwd, err := h.forwarders.FindByID(r.Context(), forwarderID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarder_lookup_failed")
		return
	}
	if fwd == nil || fwd.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "forwarder_not_found")
		return
	}
	if err := h.forwarders.Delete(r.Context(), forwarderID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "forwarder_delete_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailForwarderDeleted, AccountID: fwd.AccountID, Forwarder: fwd,
	})
	h.audit.Log(r, models.AuditDelete, "email_forwarder", forwarderID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// accountMailDomain resolves the {domainID} route parameter to a domain the
// caller may hold mail on and returns it with its canonical mail name. It
// writes the error response itself when the domain does not qualify.
//
// Ownership covers every active spelling of the name: domain names are
// unique only as stored, but the node folds case when it routes mail, so a
// case variant of another account's domain would claim that account's mail.
func (h *Handler) accountMailDomain(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (*models.Domain, string, bool) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return nil, "", false
	}
	return h.accountMailDomainByID(w, r, accountID, domainID)
}

// accountMailDomainByID is accountMailDomain for a domain id the caller
// already has, such as a forwarder's parent.
func (h *Handler) accountMailDomainByID(w http.ResponseWriter, r *http.Request, accountID, domainID uuid.UUID) (*models.Domain, string, bool) {
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return nil, "", false
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, "", false
	}
	name := strings.ToLower(strings.TrimSpace(domain.Name))
	if !models.ValidEmailDomain(name) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_mail_domain")
		return nil, "", false
	}
	domains, err := h.domains.ListActiveByMailName(r.Context(), name)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return nil, "", false
	}
	for _, candidate := range domains {
		if candidate.AccountID != accountID {
			httputil.RespondError(w, http.StatusForbidden, "mail_domain_not_owned")
			return nil, "", false
		}
	}
	return domain, name, true
}

// normalizeForwarderSource returns the canonical source for a forwarder on
// domainName, which the caller has already canonicalised: a lower-case
// address on that domain, or "@domain" for its catch-all. A bare local part
// is completed with the domain.
func normalizeForwarderSource(source, domainName string, catchAll bool) (string, string) {
	raw := strings.ToLower(strings.TrimSpace(source))
	if catchAll || raw == "*" || raw == "@"+domainName || raw == "*@"+domainName {
		return "@" + domainName, ""
	}
	if raw == "" {
		return "", "invalid_forwarder_source"
	}
	if strings.HasPrefix(raw, "*@") {
		raw = strings.TrimPrefix(raw, "*")
	}
	if strings.HasPrefix(raw, "@") {
		if models.ValidEmailDomain(raw[1:]) {
			return "", "forwarder_source_domain_mismatch"
		}
		return "", "invalid_forwarder_source"
	}
	if !strings.Contains(raw, "@") {
		raw += "@" + domainName
	}
	local, domain, ok := models.ParseEmailAddress(raw)
	if !ok {
		return "", "invalid_forwarder_source"
	}
	if domain != domainName {
		return "", "forwarder_source_domain_mismatch"
	}
	return local + "@" + domain, ""
}

// normalizeForwarderDestination trims a destination and requires a full
// address. Its case is kept: only the receiving system decides whether its
// local parts are case-sensitive.
func normalizeForwarderDestination(destination string) (string, string) {
	destination = strings.TrimSpace(destination)
	if _, _, ok := models.ParseEmailAddress(destination); !ok {
		return "", "invalid_forwarder_destination"
	}
	return destination, ""
}

// Unused import guard
var _ = auth.HashPassword
