package account

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// validScopes defines the allowed scope prefixes/values.
var validScopes = map[string]bool{
	"*":            true,
	"dns:read":     true,
	"dns:write":    true,
	"files:read":   true,
	"files:write":  true,
	"db:read":      true,
	"db:write":     true,
	"account:read": true,
	"sites:read":   true,
	"sites:deploy": true,
}

const (
	dnsDomainScope  = "dns:domain:"
	siteDomainScope = "sites:domain:"
)

func isValidScope(scope string) bool {
	if validScopes[scope] {
		return true
	}
	_, dnsDomain := domainScopeID(scope, dnsDomainScope)
	_, siteDomain := domainScopeID(scope, siteDomainScope)
	return dnsDomain || siteDomain
}

// domainScopeID returns the domain id of a scope made of prefix and a
// UUID in any form uuid.Parse accepts.
func domainScopeID(scope, prefix string) (uuid.UUID, bool) {
	rawID, ok := strings.CutPrefix(scope, prefix)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rawID)
	return id, err == nil
}

// ListAPITokens returns all API tokens for the authenticated user.
func (h *Handler) ListAPITokens(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())

	tokens, err := h.apiTokens.ListByUser(r.Context(), userID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "tokens_list_failed")
		return
	}
	if tokens == nil {
		tokens = []models.APIToken{}
	}

	httputil.RespondJSON(w, http.StatusOK, tokens)
}

// refuseTokenToOperator answers an operator signed in as the tenant. The
// token would keep working after the operator loses access to the account.
func refuseTokenToOperator(w http.ResponseWriter, r *http.Request) bool {
	if mw.ActorFromCtx(r.Context()) == nil {
		return false
	}
	httputil.RespondError(w, http.StatusForbidden, "api_token_while_impersonating")
	return true
}

// CreateAPIToken generates a new API token.
func (h *Handler) CreateAPIToken(w http.ResponseWriter, r *http.Request) {
	if refuseTokenToOperator(w, r) {
		return
	}
	userID := mw.UserIDFromCtx(r.Context())

	var req struct {
		Name       string   `json:"name"`
		Scopes     []string `json:"scopes"`
		ExpiresIn  *int     `json:"expires_in_days,omitempty"`
		AllowedIPs []string `json:"allowed_ips,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Name == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name_required")
		return
	}
	if len(req.Scopes) == 0 {
		httputil.RespondError(w, http.StatusBadRequest, "scopes_required")
		return
	}
	for _, s := range req.Scopes {
		if !isValidScope(s) {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_scope: "+s)
			return
		}
	}
	normalisedIPs, err := normaliseAllowedIPs(req.AllowedIPs)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A token for one site can deploy to it, so it must name a live
	// domain of this account. Another account's domain gets the same
	// answer as an unknown id, which tells nothing about either.
	accountID := mw.AccountIDFromCtx(r.Context())
	for i, s := range req.Scopes {
		domainID, ok := domainScopeID(s, siteDomainScope)
		if !ok {
			continue
		}
		domain, err := h.domains.FindByID(r.Context(), domainID)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
			return
		}
		if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_scope: "+s)
			return
		}
		// The canonical spelling lets a client match the scope to the
		// domain by its id.
		req.Scopes[i] = siteDomainScope + domainID.String()
	}

	rawToken, tokenHash, err := auth.GenerateAPIToken()
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return
	}

	token := &models.APIToken{
		UserID:     userID,
		Name:       req.Name,
		TokenHash:  tokenHash,
		Scopes:     pq.StringArray(req.Scopes),
		AllowedIPs: pq.StringArray(normalisedIPs),
	}

	if req.ExpiresIn != nil && *req.ExpiresIn > 0 {
		exp := time.Now().Add(time.Duration(*req.ExpiresIn) * 24 * time.Hour)
		token.ExpiresAt = &exp
	}

	if err := h.apiTokens.Create(r.Context(), token); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "api_token", token.ID.String(), nil)

	// Return the raw token once — it cannot be retrieved again
	httputil.RespondJSON(w, http.StatusCreated, map[string]interface{}{
		"id":          token.ID,
		"name":        token.Name,
		"token":       rawToken,
		"scopes":      token.Scopes,
		"allowed_ips": token.AllowedIPs,
		"expires_at":  token.ExpiresAt,
		"created_at":  token.CreatedAt,
	})
}

// RotateAPIToken replaces the token_hash for an existing token while
// preserving id, name, scopes, allowed_ips, and expires_at. The old
// plaintext stops authenticating immediately; the new plaintext is
// returned exactly once. UI flow: the operator clicks Rotate, sees
// the new value in the same one-shot reveal modal as on create, and
// updates their integration.
func (h *Handler) RotateAPIToken(w http.ResponseWriter, r *http.Request) {
	if refuseTokenToOperator(w, r) {
		return
	}
	userID := mw.UserIDFromCtx(r.Context())
	tokenID, err := uuid.Parse(chi.URLParam(r, "tokenID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_token_id")
		return
	}

	token, err := h.apiTokens.FindByID(r.Context(), tokenID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_lookup_failed")
		return
	}
	if token == nil {
		httputil.RespondError(w, http.StatusNotFound, "token_not_found")
		return
	}
	if token.UserID != userID {
		// Same 404 as a missing token to avoid leaking the id to a
		// non-owner.
		httputil.RespondError(w, http.StatusNotFound, "token_not_found")
		return
	}

	rawToken, newHash, err := auth.GenerateAPIToken()
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_generation_failed")
		return
	}

	if err := h.apiTokens.Rotate(r.Context(), tokenID, newHash); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_rotate_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "api_token", tokenID.String(), map[string]string{
		"action": "rotate",
	})

	now := time.Now()
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"id":          token.ID,
		"name":        token.Name,
		"token":       rawToken,
		"scopes":      token.Scopes,
		"allowed_ips": token.AllowedIPs,
		"expires_at":  token.ExpiresAt,
		"created_at":  token.CreatedAt,
		"rotated_at":  &now,
	})
}

// normaliseAllowedIPs accepts CIDR ranges or bare IPs, returning the
// CIDR-normalised form suitable for persistence to the CIDR[] column.
// Bare IPs get an implicit /32 (v4) or /128 (v6). Empty input is
// valid and normalises to an empty slice (the middleware treats that
// as "any origin" for backwards compatibility with pre-allowlist
// tokens).
//
// Each entry is stripped of surrounding whitespace so an operator
// can paste a comma-separated list from anywhere without cleaning
// it up first.
func normaliseAllowedIPs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		// CIDR form first; falls through to plain-IP if no mask.
		// Normalise to the network-address form (host bits cleared)
		// so the persisted value matches what an operator inspecting
		// the DB would expect — `net.ParseCIDR("192.168.1.5/24")`
		// happily accepts the input but the network is 192.168.1.0/24.
		if _, network, err := net.ParseCIDR(item); err == nil {
			out = append(out, network.String())
			continue
		}
		ip := net.ParseIP(item)
		if ip == nil {
			return nil, fmt.Errorf("invalid_ip: %s", item)
		}
		// Pick the right host mask based on the parsed address family.
		// net.ParseIP returns a 16-byte representation even for IPv4,
		// so To4() disambiguates.
		if ip.To4() != nil {
			out = append(out, item+"/32")
			continue
		}
		out = append(out, item+"/128")
	}
	return out, nil
}

// DeleteAPIToken removes an API token by ID.
func (h *Handler) DeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	userID := mw.UserIDFromCtx(r.Context())
	tokenID, err := uuid.Parse(chi.URLParam(r, "tokenID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_token_id")
		return
	}

	token, err := h.apiTokens.FindByID(r.Context(), tokenID)
	if err != nil || token == nil {
		httputil.RespondError(w, http.StatusNotFound, "token_not_found")
		return
	}

	// Same 404 as a missing token so a non-owner learns nothing.
	if token.UserID != userID {
		httputil.RespondError(w, http.StatusNotFound, "token_not_found")
		return
	}

	if err := h.apiTokens.Delete(r.Context(), tokenID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "token_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "api_token", tokenID.String(), nil)
	w.WriteHeader(http.StatusNoContent)
}
