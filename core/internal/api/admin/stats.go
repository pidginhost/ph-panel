package admin

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type statsResponse struct {
	TotalAccounts    int   `json:"total_accounts"`
	TotalResellers   int   `json:"total_resellers"`
	TotalDiskUsedMB  int64 `json:"total_disk_used_mb"`
	TotalBandwidthMB int64 `json:"total_bandwidth_used_mb"`
}

// GetStats returns global usage statistics.
func (h *Handler) GetStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	accountCount, _ := h.accounts.CountAll(ctx)
	_, resellerCount, _ := h.users.ListByRole(ctx, models.RoleReseller, 0, 0)
	diskUsed, _ := h.accounts.TotalDiskUsed(ctx)
	bwUsed, _ := h.accounts.TotalBandwidthUsed(ctx)

	httputil.RespondJSON(w, http.StatusOK, statsResponse{
		TotalAccounts:    accountCount,
		TotalResellers:   resellerCount,
		TotalDiskUsedMB:  diskUsed,
		TotalBandwidthMB: bwUsed,
	})
}

type enrichedAccount struct {
	models.Account
	Username         string                 `json:"username"`
	Email            string                 `json:"email"`
	Role             string                 `json:"role"`
	ResellerUsername string                 `json:"reseller_username"`
	PlanName         *string                `json:"plan_name"`
	NodeName         *string                `json:"node_name"`
	Contact          *models.AccountContact `json:"contact,omitempty"`
	DedicatedIPs     []string               `json:"dedicated_ips"`
}

// ListAllAccounts returns a paginated list of all accounts with user details.
func (h *Handler) ListAllAccounts(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	accounts, total, err := h.accounts.List(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}

	ids := make([]uuid.UUID, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	contacts, err := h.accounts.Contacts(r.Context(), ids)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}
	ips, err := repo.NewNodeIPRepo(h.db).ByAccounts(r.Context(), ids)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}

	result := make([]enrichedAccount, 0, len(accounts))
	for _, a := range accounts {
		ea := enrichedAccount{Account: a, Contact: contacts[a.ID], DedicatedIPs: ips[a.ID]}

		// Get user info
		if user, _ := h.users.FindByID(r.Context(), a.UserID); user != nil {
			ea.Username = user.Username
			ea.Email = user.Email
			ea.Role = user.Role
		}

		// Get reseller username
		if reseller, _ := h.users.FindByID(r.Context(), a.ResellerID); reseller != nil {
			ea.ResellerUsername = reseller.Username
		}

		// Get plan name
		if a.PlanID != nil {
			if plan, _ := h.plans.FindByID(r.Context(), *a.PlanID); plan != nil {
				ea.PlanName = &plan.Name
			}
		}

		// Get node name
		if a.NodeID != nil {
			if node, _ := h.nodes.FindByID(r.Context(), *a.NodeID); node != nil {
				ea.NodeName = &node.Name
			}
		}

		result = append(result, ea)
	}

	httputil.RespondList(w, result, pg.Page, pg.PerPage, total)
}

// ListAllUsers returns all users for filtering/selection purposes.
func (h *Handler) ListAllUsers(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)

	roleFilter := r.URL.Query().Get("role")
	if roleFilter != "" {
		users, total, err := h.users.ListByRole(r.Context(), roleFilter, pg.PerPage, pg.Offset)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
			return
		}
		httputil.RespondList(w, users, pg.Page, pg.PerPage, total)
		return
	}

	// All users
	users, total, err := h.users.ListAll(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}
	httputil.RespondList(w, users, pg.Page, pg.PerPage, total)
}

// Impersonate begins an owner -> tenant impersonation. The tenant UI
// lives in the account SPA, a different origin from the admin SPA, so a
// token minted here cannot be handed over through shared storage.
// Instead we mint a one-time handoff code and return it with the account
// SPA's origin; the admin SPA redirects the operator's browser there,
// and the account SPA exchanges the code at /api/auth/impersonation-
// handoff for the tenant session. See internal/impersonation.
func (h *Handler) Impersonate(w http.ResponseWriter, r *http.Request) {
	if h.redis == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "impersonation_unavailable")
		return
	}
	accountURL := strings.TrimRight(h.config.AccountPublicURL, "/")
	if accountURL == "" {
		httputil.RespondError(w, http.StatusServiceUnavailable, "account_url_not_configured")
		return
	}
	adminURL := strings.TrimRight(h.config.AdminPublicURL, "/")
	if adminURL == "" {
		adminURL = strings.TrimRight(h.config.PublicURL, "/")
	}
	if adminURL == "" {
		httputil.RespondError(w, http.StatusServiceUnavailable, "admin_url_not_configured")
		return
	}

	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	user, err := h.users.FindByID(r.Context(), targetID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}

	actorID := mw.UserIDFromCtx(r.Context())
	code, err := impersonation.Create(r.Context(), h.redis, actorID, user.ID, impersonation.DefaultTTL)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "handoff_failed")
		return
	}

	h.audit.Log(r, "impersonate", "user", user.ID.String(), map[string]string{"username": user.Username})

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"handoff_code": code,
		"account_url":  accountURL,
	})
}
