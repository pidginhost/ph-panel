package account

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// GetDomainWAF returns the domain's WAF mode.
func (h *Handler) GetDomainWAF(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"waf_mode":  models.NormalizeWAFMode(domain.WAFMode),
		"available": h.wafAvailableForAccount(r, accountID),
	})
}

// capabilityWAF is the heartbeat token the agent reports when a node can
// serve per-domain ModSecurity. Wire contract with the agent; see
// cmd/agent hostCapabilities on that side.
const capabilityWAF = "waf"

type wafAccountLookup interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.Account, error)
}

type wafHealthLookup interface {
	Get(ctx context.Context, nodeID uuid.UUID) (*models.NodeHealth, error)
}

// capabilityAvailableForAccount reports whether the node hosting this
// account reported a capability on a fresh heartbeat.
//
// It fails closed on every uncertainty -- account not found, not placed on a
// node, no fresh health row, or lookup error. The panel offers controls based
// on this answer, and asking a node for a feature it cannot serve can fail the
// domain's provisioning, so "unsure" must read as "not available".
func capabilityAvailableForAccount(
	ctx context.Context,
	accountID uuid.UUID,
	capability string,
	now time.Time,
	staleAfter time.Duration,
	accounts wafAccountLookup,
	healthLookup wafHealthLookup,
) bool {
	account, err := accounts.FindByID(ctx, accountID)
	if err != nil || account == nil || account.NodeID == nil {
		return false
	}
	health, err := healthLookup.Get(ctx, *account.NodeID)
	if err != nil || health.IsStale(now, staleAfter) {
		return false
	}
	return health.HasCapability(capability)
}

func (h *Handler) wafAvailableForAccount(r *http.Request, accountID uuid.UUID) bool {
	if h.accounts == nil || h.nodeHealth == nil {
		return false
	}
	return capabilityAvailableForAccount(
		r.Context(), accountID, capabilityWAF, time.Now(), h.config.HeartbeatStaleAfter,
		h.accounts, h.nodeHealth,
	)
}

// SetDomainWAF sets the domain's WAF mode (off / on / detect). The
// agent renders ModSecurity vhost directives accordingly and fails
// the domain's provisioning closed when the node lacks the nginx
// module, so an unsupported host surfaces as a provisioning error
// rather than a silently unprotected site. Emits EventDomainUpdated
// so the push hook carries Domain.waf_mode to the agent.
func (h *Handler) SetDomainWAF(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	var req struct {
		WAFMode string `json:"waf_mode"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if !models.ValidWAFMode(req.WAFMode) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_waf_mode")
		return
	}
	mode := models.NormalizeWAFMode(req.WAFMode)
	// Enabling requires a node that can actually serve it; otherwise the
	// domain's next provisioning fails closed and the tenant is left with a
	// setting that reads as protection it never had. Turning the WAF off
	// stays allowed unconditionally, so a domain is never stranded enabled
	// on a node that has since lost the capability.
	if mode != models.WAFModeOff && !h.wafAvailableForAccount(r, accountID) {
		httputil.RespondError(w, http.StatusConflict, "waf_unavailable_on_node")
		return
	}
	if err := h.domains.SetWAFMode(r.Context(), domain.ID, mode); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "waf_mode_save_failed")
		return
	}
	// The push hook reads e.Domain.WAFMode directly, so reflect the
	// new value on the in-memory domain before emitting.
	domain.WAFMode = mode
	h.emitDomainUpdated(r, accountID, domain)
	h.audit.Log(r, models.AuditUpdate, "domain_waf_mode", domain.ID.String(), map[string]string{
		"domain":   domain.Name,
		"waf_mode": mode,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"waf_mode": mode})
}
