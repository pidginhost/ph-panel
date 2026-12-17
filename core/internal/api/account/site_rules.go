package account

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// siteRulesResponse is a domain's own rules with its two settings.
type siteRulesResponse struct {
	Rules         []models.DomainSiteRule `json:"rules"`
	AssetCache    bool                    `json:"asset_cache"`
	CanonicalName string                  `json:"canonical_name"`
}

func splitSiteRules(all []models.DomainSiteRule) siteRulesResponse {
	out := siteRulesResponse{Rules: []models.DomainSiteRule{}}
	for _, rule := range all {
		switch rule.Kind {
		case models.SiteRuleAssetCache:
			out.AssetCache = true
		case models.SiteRuleCanonicalName:
			out.CanonicalName = rule.Value
		default:
			out.Rules = append(out.Rules, rule)
		}
	}
	return out
}

// ListDomainSiteRules returns the domain's headers, denied paths and front
// controllers, and its asset caching and preferred name settings.
func (h *Handler) ListDomainSiteRules(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	rules, err := h.siteRules.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, splitSiteRules(rules))
}

// CreateDomainSiteRule adds a header, a denied path or a front controller.
func (h *Handler) CreateDomainSiteRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		Kind  string `json:"kind"`
		Path  string `json:"path"`
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	rules := repo.NewDomainSiteRuleRepo(tx)
	existing, err := rules.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
		return
	}
	rule := &models.DomainSiteRule{AccountID: accountID, DomainID: domain.ID, Kind: req.Kind}
	status, code := http.StatusUnprocessableEntity, ""
	switch req.Kind {
	case models.SiteRuleHeader:
		rule.Path, rule.Name, rule.Value = strings.TrimSpace(req.Path), strings.TrimSpace(req.Name), req.Value
		code = models.CheckSiteRulePath(rule.Path)
		if code == "" {
			code = models.CheckSiteHeader(rule.Name, rule.Value)
		}
		if code == "" {
			code = models.SiteRuleLimit(existing, rule)
		}
	case models.SiteRuleDeny:
		rule.Path = strings.TrimSpace(req.Path)
		code = models.CheckSiteRulePath(rule.Path)
		if code == "" && rule.Path == "/*" {
			code = "site_rule_deny_whole_site"
		}
		if code == "" {
			code = models.SiteRuleLimit(existing, rule)
		}
	case models.SiteRuleFrontController:
		rule.Path, rule.Value = models.NormalizeFrontControllerPath(req.Path), strings.TrimSpace(req.Value)
		code = models.CheckFrontController(rule.Path, rule.Value)
		if code == "" {
			code = models.SiteRuleLimit(existing, rule)
		}
		if code == "" {
			status = http.StatusConflict
			code, err = rules.FrontControllerConflict(r.Context(), domain, rule.Path)
			if err != nil {
				status, code = http.StatusInternalServerError, "site_rule_save_failed"
			}
		}
	default:
		code = "site_rule_invalid_kind"
	}
	if code != "" {
		httputil.RespondError(w, status, code)
		return
	}
	if err := rules.Create(r.Context(), rule); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "site_rule_duplicate")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditCreate, "domain_site_rule", rule.ID.String(), map[string]string{
		"domain": domain.Name,
		"kind":   rule.Kind,
		"path":   rule.Path,
		"name":   rule.Name,
	})
	httputil.RespondJSON(w, http.StatusCreated, rule)
}

// Reload the domain under the same lock as the write. In particular,
// certificate coverage must be checked against the current SSL mode.
func (h *Handler) beginSiteWrite(w http.ResponseWriter, r *http.Request, domain *models.Domain, claimName bool) *sql.Tx {
	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return nil
	}
	current, err := repo.LockSiteDomain(r.Context(), tx, domain.AccountID, domain.ID, claimName)
	if err != nil {
		tx.Rollback() //nolint:errcheck
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		} else {
			httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		}
		return nil
	}
	*domain = *current
	return tx
}

// DeleteDomainSiteRule removes one rule by id, scoped to the caller.
func (h *Handler) DeleteDomainSiteRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	ruleID, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_site_rule_id")
		return
	}
	rule, err := h.siteRules.FindByID(r.Context(), ruleID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_lookup_failed")
		return
	}
	if rule == nil || rule.AccountID != accountID || rule.Kind == models.SiteRuleCanonicalName || rule.Kind == models.SiteRuleAssetCache {
		httputil.RespondError(w, http.StatusNotFound, "site_rule_not_found")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), rule.DomainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	if err := repo.NewDomainSiteRuleRepo(tx).Delete(r.Context(), ruleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "site_rule_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_delete_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_delete_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditDelete, "domain_site_rule", ruleID.String(), map[string]string{
		"domain": domain.Name,
		"kind":   rule.Kind,
		"path":   rule.Path,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// SetDomainSiteSettings turns asset caching on or off and sets the
// preferred name: "www", "apex" or "" to serve the domain's name only.
func (h *Handler) SetDomainSiteSettings(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		AssetCache    bool   `json:"asset_cache"`
		CanonicalName string `json:"canonical_name"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	canonical := strings.TrimSpace(req.CanonicalName)
	if canonical != "" {
		if _, err := h.domainNames.Validate(r.Context(), "www."+domain.Name); err != nil {
			status, code := service.DomainNameErrorResponse(err)
			httputil.RespondError(w, status, code)
			return
		}
	}
	tx := h.beginSiteWrite(w, r, domain, canonical != "")
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	rules := repo.NewDomainSiteRuleRepo(tx)
	current, err := rules.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
		return
	}
	if canonical != "" {
		if status, code := h.checkCanonicalName(r, repo.NewDomainRepo(tx), domain, canonical, splitSiteRules(current).CanonicalName == ""); code != "" {
			httputil.RespondError(w, status, code)
			return
		}
	}
	assetCache := ""
	if req.AssetCache {
		assetCache = "on"
	}
	if err := rules.SetSetting(r.Context(), accountID, domain.ID, models.SiteRuleAssetCache, assetCache); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return
	}
	if err := rules.SetSetting(r.Context(), accountID, domain.ID, models.SiteRuleCanonicalName, canonical); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rule_save_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditUpdate, "domain_site_settings", domain.ID.String(), map[string]string{
		"domain":         domain.Name,
		"asset_cache":    assetCache,
		"canonical_name": canonical,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]any{"asset_cache": req.AssetCache, "canonical_name": canonical})
}

// checkCanonicalName allows a preferred name on a domain or addon domain
// whose www name no account hosts: the node serves www.<domain> with it.
func (h *Handler) checkCanonicalName(r *http.Request, domains *repo.DomainRepo, domain *models.Domain, canonical string, acquiring bool) (int, string) {
	if canonical != models.CanonicalWWW && canonical != models.CanonicalApex {
		return http.StatusUnprocessableEntity, "site_rule_invalid_canonical_name"
	}
	if domain.Type != models.DomainTypeMain && domain.Type != models.DomainTypeAddon || strings.HasPrefix(strings.ToLower(domain.Name), "www.") {
		return http.StatusUnprocessableEntity, "site_rule_canonical_name_unsupported"
	}
	www := "www." + domain.Name
	if acquiring {
		if err := domains.CheckNameAvailable(r.Context(), domain.AccountID, www); err != nil {
			if errors.Is(err, service.ErrDomainNameTaken) || errors.Is(err, service.ErrDomainNameForeignParent) {
				return http.StatusConflict, "site_rule_www_name_taken"
			}
			return http.StatusInternalServerError, "domain_lookup_failed"
		}
	}
	// The node serves both names with the domain's certificate.
	if domain.SSLMode == "custom" {
		covers, err := service.CustomSSLCoversWWW(r.Context(), domains, domain, h.encKeyring)
		if err != nil {
			return http.StatusInternalServerError, "custom_ssl_load_failed"
		}
		if !covers {
			return http.StatusUnprocessableEntity, "cert_does_not_cover_www"
		}
	}
	return 0, ""
}
