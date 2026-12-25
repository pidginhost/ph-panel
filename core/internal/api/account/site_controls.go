package account

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// maxSiteControlRequestBytes bounds the decoder allocation for the site
// control payloads (host/extension lists are small but capped per item).
const maxSiteControlRequestBytes = 64 * 1024

// GetDomainHotlinkProtection returns the domain's hotlink protection, or
// a disabled default when none is configured.
func (h *Handler) GetDomainHotlinkProtection(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	hp, err := h.hotlink.GetByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "hotlink_lookup_failed")
		return
	}
	if hp == nil {
		hp = &models.DomainHotlinkProtection{
			DomainID:            domain.ID,
			AccountID:           accountID,
			Enabled:             false,
			AllowedHosts:        []string{},
			ProtectedExtensions: []string{},
		}
	}
	httputil.RespondJSON(w, http.StatusOK, hp)
}

// SetDomainHotlinkProtection upserts the domain's hotlink protection.
func (h *Handler) SetDomainHotlinkProtection(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}

	var req struct {
		Enabled             bool     `json:"enabled"`
		AllowedHosts        []string `json:"allowed_hosts"`
		ProtectedExtensions []string `json:"protected_extensions"`
		AllowEmptyReferer   bool     `json:"allow_empty_referer"`
		RedirectURL         string   `json:"redirect_url"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	if len(req.AllowedHosts) > models.HotlinkMaxAllowedHosts {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "hotlink_too_many_hosts")
		return
	}
	if len(req.ProtectedExtensions) > models.HotlinkMaxProtectedExtensions {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "hotlink_too_many_extensions")
		return
	}

	hosts := make([]string, 0, len(req.AllowedHosts))
	for _, raw := range req.AllowedHosts {
		host := strings.ToLower(strings.TrimSpace(raw))
		if host == "" {
			continue
		}
		if !models.ValidHotlinkHost(host) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "hotlink_invalid_host")
			return
		}
		hosts = append(hosts, host)
	}

	exts := make([]string, 0, len(req.ProtectedExtensions))
	for _, raw := range req.ProtectedExtensions {
		ext := models.NormalizeHotlinkExtension(raw)
		if ext == "" {
			continue
		}
		if !models.ValidHotlinkExtension(ext) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "hotlink_invalid_extension")
			return
		}
		exts = append(exts, ext)
	}

	if !models.ValidHotlinkRedirectURL(req.RedirectURL) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "hotlink_invalid_redirect_url")
		return
	}

	hp := &models.DomainHotlinkProtection{
		AccountID:           accountID,
		DomainID:            domain.ID,
		Enabled:             req.Enabled,
		AllowedHosts:        hosts,
		ProtectedExtensions: exts,
		AllowEmptyReferer:   req.AllowEmptyReferer,
		RedirectURL:         strings.TrimSpace(req.RedirectURL),
	}
	if err := h.hotlink.Upsert(r.Context(), hp); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "hotlink_save_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditUpdate, "domain_hotlink_protection", domain.ID.String(), map[string]string{
		"domain": domain.Name,
	})
	httputil.RespondJSON(w, http.StatusOK, hp)
}

// DeleteDomainHotlinkProtection clears the domain's hotlink protection.
func (h *Handler) DeleteDomainHotlinkProtection(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	if err := h.hotlink.DeleteByDomain(r.Context(), domain.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "hotlink_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "hotlink_delete_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditDelete, "domain_hotlink_protection", domain.ID.String(), map[string]string{
		"domain": domain.Name,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ListDomainIPRules returns the domain's IP allow/deny rules in order.
func (h *Handler) ListDomainIPRules(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	rules, err := h.ipRules.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rules_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rules)
}

// CreateDomainIPRule adds an allow/deny rule to a domain.
func (h *Handler) CreateDomainIPRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}

	var req struct {
		CIDR   string `json:"cidr"`
		Action string `json:"action"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	cidr := models.NormalizeIPOrCIDR(req.CIDR)
	if !models.ValidIPOrCIDR(cidr) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "ip_rule_invalid_cidr")
		return
	}
	if !models.ValidDomainIPRuleAction(req.Action) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "ip_rule_invalid_action")
		return
	}

	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	ipRules := repo.NewDomainIPRuleRepo(tx)
	count, err := ipRules.CountByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rules_count_failed")
		return
	}
	if count >= models.DomainMaxIPRules {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "ip_rules_limit_reached")
		return
	}

	rule := &models.DomainIPRule{
		AccountID: accountID,
		DomainID:  domain.ID,
		CIDR:      cidr,
		Action:    strings.ToLower(strings.TrimSpace(req.Action)),
	}
	if err := ipRules.Create(r.Context(), rule); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "ip_rule_duplicate")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rule_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rule_save_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditCreate, "domain_ip_rule", rule.ID.String(), map[string]string{
		"domain": domain.Name,
		"cidr":   rule.CIDR,
		"action": rule.Action,
	})
	httputil.RespondJSON(w, http.StatusCreated, rule)
}

// DeleteDomainIPRule removes one IP rule by id, scoped to the caller.
func (h *Handler) DeleteDomainIPRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	ruleID, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip_rule_id")
		return
	}
	rule, err := h.ipRules.FindByID(r.Context(), ruleID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rule_lookup_failed")
		return
	}
	if rule == nil || rule.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "ip_rule_not_found")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), rule.DomainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	if err := h.ipRules.Delete(r.Context(), ruleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "ip_rule_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "ip_rule_delete_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditDelete, "domain_ip_rule", ruleID.String(), map[string]string{
		"domain": domain.Name,
		"cidr":   rule.CIDR,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// GetDomainDirectoryIndex returns the domain's whole-site autoindex mode.
func (h *Handler) GetDomainDirectoryIndex(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]string{
		"mode": models.NormalizeDirectoryIndexMode(domain.DirectoryIndexMode),
	})
}

// SetDomainDirectoryIndex sets the whole-site autoindex mode.
func (h *Handler) SetDomainDirectoryIndex(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if !models.ValidDirectoryIndexMode(req.Mode) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_directory_index_mode")
		return
	}
	mode := models.NormalizeDirectoryIndexMode(req.Mode)
	if err := h.domains.SetDirectoryIndexMode(r.Context(), domain.ID, mode); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_save_failed")
		return
	}
	// The push hook reads e.Domain.DirectoryIndexMode directly, so reflect
	// the new value on the in-memory domain before emitting.
	domain.DirectoryIndexMode = mode
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditUpdate, "domain_directory_index", domain.ID.String(), map[string]string{
		"domain": domain.Name,
		"mode":   mode,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"mode": mode})
}

// ListDomainDirectoryIndexRules returns the domain's per-directory listing
// overrides ordered by path.
func (h *Handler) ListDomainDirectoryIndexRules(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	rules, err := h.dirIndexRules.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rules_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rules)
}

// CreateDomainDirectoryIndexRule adds a per-directory listing override.
func (h *Handler) CreateDomainDirectoryIndexRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}

	var req struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	cleanPath, ok := models.NormalizeDirectoryIndexRulePath(req.Path)
	if !ok {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "directory_index_rule_invalid_path")
		return
	}
	if !models.ValidDirectoryIndexRuleMode(req.Mode) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "directory_index_rule_invalid_mode")
		return
	}

	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	dirIndexRules := repo.NewDomainDirectoryIndexRuleRepo(tx)
	// A rule at or below a protected directory would, on the agent, render a
	// plain-prefix location that out-ranks the protected directory's auth and
	// lets the subtree be browsed unauthenticated. The agent rejects the whole
	// vhost in that case, so reject here too: a clear error beats a
	// domain-wide provisioning failure.
	protectedDirs, err := repo.NewProtectedDirectoryRepo(tx).ListPathsByDomain(r.Context(), accountID, domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_save_failed")
		return
	}
	if overlapsProtectedDirectory(cleanPath, protectedDirs) {
		httputil.RespondError(w, http.StatusConflict, "directory_index_rule_overlaps_protected_directory")
		return
	}
	// The node renders both as a location on the same folder.
	siteRules, err := repo.NewDomainSiteRuleRepo(tx).ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_save_failed")
		return
	}
	for _, rule := range siteRules {
		if rule.Kind == models.SiteRuleFrontController && rule.Path == cleanPath {
			httputil.RespondError(w, http.StatusConflict, "directory_index_rule_overlaps_front_controller")
			return
		}
	}

	count, err := dirIndexRules.CountByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rules_count_failed")
		return
	}
	if count >= models.DomainMaxDirectoryIndexRules {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "directory_index_rules_limit_reached")
		return
	}

	rule := &models.DomainDirectoryIndexRule{
		AccountID: accountID,
		DomainID:  domain.ID,
		Path:      cleanPath,
		Mode:      strings.ToLower(strings.TrimSpace(req.Mode)),
	}
	if err := dirIndexRules.Create(r.Context(), rule); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "directory_index_rule_duplicate")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_save_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditCreate, "domain_directory_index_rule", rule.ID.String(), map[string]string{
		"domain": domain.Name,
		"path":   rule.Path,
		"mode":   rule.Mode,
	})
	httputil.RespondJSON(w, http.StatusCreated, rule)
}

// DeleteDomainDirectoryIndexRule removes one rule by id, scoped to the caller.
func (h *Handler) DeleteDomainDirectoryIndexRule(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	ruleID, err := uuid.Parse(chi.URLParam(r, "ruleID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_directory_index_rule_id")
		return
	}
	rule, err := h.dirIndexRules.FindByID(r.Context(), ruleID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_lookup_failed")
		return
	}
	if rule == nil || rule.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "directory_index_rule_not_found")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), rule.DomainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	if err := h.dirIndexRules.Delete(r.Context(), ruleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "directory_index_rule_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "directory_index_rule_delete_failed")
		return
	}
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditDelete, "domain_directory_index_rule", ruleID.String(), map[string]string{
		"domain": domain.Name,
		"path":   rule.Path,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// overlapsProtectedDirectory reports whether rulePath (canonical, no
// trailing slash) is the same as or nested under any protected directory.
func overlapsProtectedDirectory(rulePath string, protectedDirs []models.ProtectedDirectory) bool {
	rulePrefix := rulePath + "/"
	for _, pd := range protectedDirs {
		p := "/" + strings.Trim(strings.TrimSpace(pd.Path), "/")
		if p == "/" {
			// Whole-site protection covers every path.
			return true
		}
		if strings.HasPrefix(rulePrefix, p+"/") {
			return true
		}
	}
	return false
}

func directoryIndexRulesOverlapProtectedPath(protectedPath string, rules []models.DomainDirectoryIndexRule) bool {
	protected := []models.ProtectedDirectory{{Path: protectedPath}}
	for _, rule := range rules {
		if overlapsProtectedDirectory(rule.Path, protected) {
			return true
		}
	}
	return false
}

// emitDomainUpdated fires the standard Domain UPDATE event that re-pushes
// the domain's desired state (including site controls) to its node agent.
func (h *Handler) emitDomainUpdated(r *http.Request, accountID uuid.UUID, domain *models.Domain) {
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
}

// decodeJSONBody decodes a capped JSON body, writing the error response
// itself on failure. Returns false when the caller should stop.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxSiteControlRequestBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
			return false
		}
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return false
	}
	return true
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}

// respondCreateError answers a failed insert: duplicate when the row exists
// already, failed for anything else, which is not the caller's doing.
func respondCreateError(w http.ResponseWriter, err error, duplicate, failed string) {
	if isUniqueViolation(err) {
		httputil.RespondError(w, http.StatusConflict, duplicate)
		return
	}
	slog.Error("create failed", "code", failed, "error", err)
	httputil.RespondError(w, http.StatusInternalServerError, failed)
}
