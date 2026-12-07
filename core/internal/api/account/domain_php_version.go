package account

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type domainPHPVersionResponse struct {
	// PHPVersion is the stored override; empty means the domain
	// inherits the account default.
	PHPVersion string `json:"php_version"`
	// RuntimeName is the account's runtime family; the SPA only
	// offers per-domain versions when this is "php".
	RuntimeName string `json:"runtime_name"`
	// DefaultVersion is the account-level version the domain inherits
	// while the override is empty.
	DefaultVersion string `json:"default_version"`
	// Choices are the selectable php versions from the runtime catalog.
	Choices []string `json:"choices"`
}

// GetDomainPHPVersion returns the domain's PHP version override plus
// the context the SPA needs to render the selector (account default
// and catalog choices).
func (h *Handler) GetDomainPHPVersion(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	if account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	choices, err := h.runtimeChoicesForAccount(r.Context(), account)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "runtime_choices_failed")
		return
	}
	phpChoices := choices[service.PHPRuntimeName]
	if phpChoices == nil {
		phpChoices = []string{}
	}
	httputil.RespondJSON(w, http.StatusOK, domainPHPVersionResponse{
		PHPVersion:     domain.PHPVersion,
		RuntimeName:    account.RuntimeName,
		DefaultVersion: account.RuntimeVersion,
		Choices:        phpChoices,
	})
}

// SetDomainPHPVersion sets or clears the domain's PHP version
// override (MultiPHP). An empty version reverts the domain to the
// account default and is allowed even when a stored override is inert
// under a non-PHP account runtime. Non-empty values require a PHP
// account runtime and a catalog version available on the account's
// node. Emits EventDomainUpdated so the push hook carries the new
// Domain.php_version to the agent.
func (h *Handler) SetDomainPHPVersion(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	account, err := h.accounts.FindByID(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	if account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	var req struct {
		PHPVersion string `json:"php_version"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	version := strings.TrimSpace(req.PHPVersion)
	if version != "" {
		if account.RuntimeName != service.PHPRuntimeName {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "runtime_not_php")
			return
		}
		errCode, err := h.validateRuntimeForAccount(r.Context(), account, service.PHPRuntimeName, version)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "runtime_choices_failed")
			return
		}
		if errCode != "" {
			httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
			return
		}
	}
	if err := h.domains.SetPHPVersion(r.Context(), domain.ID, version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "php_version_save_failed")
		return
	}
	// The push hook reads e.Domain.PHPVersion directly, so reflect the
	// new value on the in-memory domain before emitting.
	domain.PHPVersion = version
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditUpdate, "domain_php_version", domain.ID.String(), map[string]string{
		"domain":      domain.Name,
		"php_version": version,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"php_version": version})
}
