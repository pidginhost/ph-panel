package reseller

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// ListAccounts returns accounts managed by the authenticated reseller.
func (h *Handler) ListAccounts(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellerID := mw.UserIDFromCtx(r.Context())

	accounts, total, err := h.accounts.ListByReseller(r.Context(), resellerID, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}
	userIDs := make([]uuid.UUID, 0, len(accounts))
	for _, a := range accounts {
		userIDs = append(userIDs, a.UserID)
	}
	users, err := h.users.ListByIDs(r.Context(), userIDs)
	if err != nil {
		slog.ErrorContext(r.Context(), "list reseller accounts: load logins", "reseller_id", resellerID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}
	logins := make(map[uuid.UUID]models.User, len(users))
	for _, u := range users {
		logins[u.ID] = u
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
		slog.ErrorContext(r.Context(), "list reseller accounts: load dedicated addresses", "reseller_id", resellerID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "accounts_list_failed")
		return
	}
	out := make([]listedAccount, 0, len(accounts))
	for _, a := range accounts {
		login := logins[a.UserID]
		out = append(out, listedAccount{Account: a, Username: login.Username, Email: login.Email, Contact: contacts[a.ID], DedicatedIPs: ips[a.ID]})
	}
	httputil.RespondList(w, out, pg.Page, pg.PerPage, total)
}

// listedAccount is an account plus the login of the user it belongs to.
type listedAccount struct {
	models.Account
	Username     string                 `json:"username"`
	Email        string                 `json:"email"`
	Contact      *models.AccountContact `json:"contact,omitempty"`
	DedicatedIPs []string               `json:"dedicated_ips"`
}

type createAccountRequest struct {
	FirstName   string     `json:"first_name"`
	LastName    string     `json:"last_name"`
	Username    string     `json:"username"`
	Email       string     `json:"email"`
	Password    string     `json:"password"`
	DisplayName string     `json:"display_name"`
	PlanID      *uuid.UUID `json:"plan_id"`
	NodeID      *uuid.UUID `json:"node_id"`
	MainDomain  string     `json:"main_domain"`
}

// CreateAccount creates a new hosting account under this reseller.
func (h *Handler) CreateAccount(w http.ResponseWriter, r *http.Request) {
	var req createAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	fieldErrs := make(httputil.FieldErrors)
	httputil.ValidateRequired(fieldErrs, "username", req.Username)
	if _, missing := fieldErrs["username"]; !missing {
		if err := service.ValidateTenantUsername(req.Username); err != nil {
			fieldErrs["username"] = err.Error()
		}
	}
	httputil.ValidateRequired(fieldErrs, "password", req.Password)
	httputil.ValidateMinLength(fieldErrs, "password", req.Password, 6)
	contact := models.AccountContact{FirstName: req.FirstName, LastName: req.LastName}
	if !contact.Normalize(false) {
		fieldErrs["contact"] = "invalid_contact"
	}
	if fieldErrs.HasErrors() {
		fieldErrs.Respond(w)
		return
	}

	if req.MainDomain != "" {
		name, err := h.domainNames.CheckNewDomain(r.Context(), uuid.Nil, req.MainDomain)
		if err != nil {
			respondMainDomainError(w, err)
			return
		}
		req.MainDomain = name
	}

	resellerID := mw.UserIDFromCtx(r.Context())
	role := mw.RoleFromCtx(r.Context())

	// A plan-less account has no limits at all, so only an owner may create
	// one.
	if req.PlanID == nil {
		if role != models.RoleOwner {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "plan_required")
			return
		}
	} else if !h.authorizePlan(w, r, *req.PlanID) {
		return
	}

	// Constrain placement to the reseller's node allocation. Owners have no
	// allocation restriction. An empty allocation means unrestricted, and an
	// allocation that parses to nothing fails closed rather than degrading to
	// it -- see models.User.NodeAllocation.
	var allowedNodes []uuid.UUID
	if role != models.RoleOwner {
		reseller, err := h.users.FindByID(r.Context(), resellerID)
		if err != nil || reseller == nil {
			httputil.RespondError(w, http.StatusInternalServerError, "reseller_lookup_failed")
			return
		}
		usable := false
		allowedNodes, usable = reseller.NodeAllocation()
		if !usable {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_eligible_node")
			return
		}
	}

	account, user, err := h.accountSvc.CreateAccount(r.Context(), service.CreateAccountInput{
		Contact:        contact,
		Username:       req.Username,
		Email:          req.Email,
		Password:       req.Password,
		DisplayName:    req.DisplayName,
		PlanID:         req.PlanID,
		NodeID:         req.NodeID,
		ResellerID:     resellerID,
		MainDomain:     req.MainDomain,
		AllowedNodeIDs: allowedNodes,
	})
	if err != nil {
		if errors.Is(err, service.ErrDomainNameTaken) || errors.Is(err, service.ErrDomainNameForeignParent) {
			status, code := service.DomainNameErrorResponse(err)
			httputil.RespondError(w, status, code)
			return
		}
		switch {
		case errors.Is(err, models.ErrNodeKindMismatch), errors.Is(err, models.ErrNodeDNSOnly):
			httputil.RespondError(w, http.StatusConflict, err.Error())
		case errors.Is(err, service.ErrNodeNotAllowed):
			httputil.RespondError(w, http.StatusForbidden, "node_not_allowed")
		case errors.Is(err, service.ErrNoEligibleNode):
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_eligible_node")
		case errors.Is(err, service.ErrNoDedicatedIPAvailable):
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
		default:
			httputil.RespondError(w, http.StatusConflict, err.Error())
		}
		return
	}

	h.audit.Log(r, models.AuditCreate, "account", account.ID.String(), map[string]string{"username": req.Username, "domain": req.MainDomain})

	// Propagation to the agent happens via EventAccountCreated →
	// AgentPushHooks.onAccountCreated (targeted Tenant CREATE with
	// limits + any initial domain). The handler does not wait on
	// the push; the hook dispatches in a detached goroutine.

	httputil.RespondJSON(w, http.StatusCreated, map[string]interface{}{
		"account": account,
		"user":    user,
	})
}

// authorizeAccount loads the account identified by accountID and verifies the
// caller may manage it. Owners may manage any account; a reseller may manage
// only accounts they own (account.ResellerID == caller). On success it returns
// the loaded account and true. On failure it writes the appropriate error
// response — 404 when the account does not exist, 403 when it belongs to
// another reseller — and returns false, so callers should `return` immediately.
//
// Every reseller handler that acts on an account identified by a URL parameter
// MUST route through this helper before touching account-scoped data; skipping
// it is a cross-tenant isolation hole.
func (h *Handler) authorizeAccount(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (*models.Account, bool) {
	account, err := h.accounts.FindByID(r.Context(), accountID)
	// A soft-deleted account is gone for every caller: lists hide it, and the
	// agent no longer serves it as a managed tenant.
	if err != nil || account == nil || account.Status == models.StatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return nil, false
	}
	role := mw.RoleFromCtx(r.Context())
	if role != models.RoleOwner && account.ResellerID != mw.UserIDFromCtx(r.Context()) {
		httputil.RespondError(w, http.StatusForbidden, "not_your_account")
		return nil, false
	}
	return account, true
}

// authorizePlan verifies the caller may put an account on planID: owners may
// use any plan, a reseller only one they created, so a reseller cannot attach
// a system plan or another reseller's plan by id. On failure it writes the
// error response and returns false.
func (h *Handler) authorizePlan(w http.ResponseWriter, r *http.Request, planID uuid.UUID) bool {
	plan, err := h.plans.FindByID(r.Context(), planID)
	if err != nil || plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return false
	}
	if mw.RoleFromCtx(r.Context()) != models.RoleOwner &&
		(plan.CreatedBy == nil || *plan.CreatedBy != mw.UserIDFromCtx(r.Context())) {
		httputil.RespondError(w, http.StatusForbidden, "plan_not_assignable")
		return false
	}
	return true
}

// GetAccount returns a single account by ID (scoped to reseller).
func (h *Handler) GetAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	account, ok := h.authorizeAccount(w, r, accountID)
	if !ok {
		return
	}
	ips, err := repo.NewNodeIPRepo(h.db).ByAccounts(r.Context(), []uuid.UUID{accountID})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, struct {
		*models.Account
		DedicatedIPs []string `json:"dedicated_ips"`
	}{account, ips[accountID]})
}

type updateAccountRequest struct {
	MainDomain               string     `json:"main_domain"`
	Status                   string     `json:"status"`
	PlanID                   *uuid.UUID `json:"plan_id"`
	OverrideDiskSpaceMB      *int64     `json:"override_disk_space_mb"`
	OverrideBandwidthMB      *int64     `json:"override_bandwidth_mb"`
	OverrideMaxDomains       *int       `json:"override_max_domains"`
	OverrideMaxSubdomains    *int       `json:"override_max_subdomains"`
	OverrideMaxEmailAccounts *int       `json:"override_max_email_accounts"`
	OverrideMaxDatabases     *int       `json:"override_max_databases"`
}

// overrideError checks the limit overrides: none may be negative, and under
// a reseller cap each set override must be within it. A nil override falls
// back to the account's plan, which the cap already bounds.
func overrideError(req *updateAccountRequest, cap *models.Plan) string {
	type override struct {
		val   int64
		limit int64
		code  string
	}
	var set []override
	add64 := func(v *int64, limit int64, code string) {
		if v != nil {
			set = append(set, override{*v, limit, code})
		}
	}
	add := func(v *int, limit int, code string) {
		if v != nil {
			set = append(set, override{int64(*v), int64(limit), code})
		}
	}
	var c models.Plan
	if cap != nil {
		c = *cap
	}
	add64(req.OverrideDiskSpaceMB, c.DiskSpaceMB, "plan_exceeds_disk")
	add64(req.OverrideBandwidthMB, c.BandwidthMB, "plan_exceeds_bandwidth")
	add(req.OverrideMaxDomains, c.MaxDomains, "plan_exceeds_domains")
	add(req.OverrideMaxSubdomains, c.MaxSubdomains, "plan_exceeds_subdomains")
	add(req.OverrideMaxEmailAccounts, c.MaxEmailAccounts, "plan_exceeds_email_accounts")
	add(req.OverrideMaxDatabases, c.MaxDatabases, "plan_exceeds_databases")
	for _, o := range set {
		if o.val < 0 {
			return "invalid_override"
		}
	}
	for _, o := range set {
		if exceedsCap(o.val, o.limit) {
			return o.code
		}
	}
	return ""
}

func respondMainDomainError(w http.ResponseWriter, err error) {
	status, code := service.DomainNameErrorResponse(err)
	if status == http.StatusInternalServerError {
		slog.Error("main domain name check failed", "error", err)
	}
	httputil.RespondError(w, status, code)
}

// A main domain can already be hosted on this account. For a new name
// apply the same zone and ownership checks as at account creation.
func (h *Handler) mainDomain(ctx context.Context, accountID uuid.UUID, raw string) (string, error) {
	name, err := h.domainNames.Validate(ctx, raw)
	if err != nil {
		return "", err
	}
	if err := domainname.CheckZoneName(name); err != nil {
		return "", err
	}
	err = h.domainNames.CheckAvailable(ctx, accountID, name)
	if errors.Is(err, service.ErrDomainNameTaken) {
		hosted, lookupErr := h.domains.FindActiveByNames(ctx, []string{name})
		if lookupErr != nil {
			return "", lookupErr
		}
		if len(hosted) == 1 && hosted[0].AccountID == accountID {
			return name, nil
		}
	}
	return name, err
}

// UpdateAccount updates an account's settings, plan, status and limit
// overrides.
func (h *Handler) UpdateAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	account, ok := h.authorizeAccount(w, r, accountID)
	if !ok {
		return
	}

	var req updateAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Status != "" && req.Status != models.StatusActive && req.Status != models.StatusSuspended {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_status")
		return
	}
	// Do not write back an unchanged legacy name over a concurrent edit.
	if req.MainDomain == account.MainDomain {
		req.MainDomain = ""
	} else if req.MainDomain != "" {
		req.MainDomain, err = h.mainDomain(r.Context(), accountID, req.MainDomain)
		if err != nil {
			respondMainDomainError(w, err)
			return
		}
	}
	owner := mw.RoleFromCtx(r.Context()) == models.RoleOwner
	var cap *models.Plan
	if !owner {
		cap, err = h.getResellerPlanCap(r.Context(), mw.UserIDFromCtx(r.Context()))
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "plan_cap_lookup_failed")
			return
		}
	}
	if code := overrideError(&req, cap); code != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, code)
		return
	}

	// Limits and status share one committed snapshot. Keep their agent
	// deliveries ordered while preserving the separate webhook events.
	pushCtx, runPushes := service.OrderedAgentPushes(r.Context())
	defer runPushes()
	updated, err := h.accountSvc.UpdateAccount(pushCtx, accountID, service.UpdateAccountInput{
		MainDomain: req.MainDomain, PlanID: req.PlanID, Status: req.Status,
		OverrideDiskSpaceMB: req.OverrideDiskSpaceMB, OverrideBandwidthMB: req.OverrideBandwidthMB,
		OverrideMaxDomains: req.OverrideMaxDomains, OverrideMaxSubdomains: req.OverrideMaxSubdomains,
		OverrideMaxEmailAccounts: req.OverrideMaxEmailAccounts, OverrideMaxDatabases: req.OverrideMaxDatabases,
	}, owner)
	if err != nil {
		respondAccountServiceError(w, err, "account_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "account", accountID.String(), nil)
	if req.PlanID != nil {
		h.audit.Log(r, models.AuditAssign, "plan", req.PlanID.String(), map[string]string{"account_id": accountID.String()})
	}
	httputil.RespondJSON(w, http.StatusOK, updated)
}

// setAccountStatus suspends or activates the account. An owner may lift any
// suspension; a reseller only one they set.
func (h *Handler) setAccountStatus(ctx context.Context, owner bool, accountID uuid.UUID, status string) error {
	switch {
	case owner && status == models.StatusSuspended:
		return h.accountSvc.SuspendAccount(ctx, accountID)
	case owner:
		return h.accountSvc.ActivateAccount(ctx, accountID)
	case status == models.StatusSuspended:
		return h.accountSvc.SuspendAccountAsReseller(ctx, accountID)
	default:
		return h.accountSvc.ActivateAccountAsReseller(ctx, accountID)
	}
}

// respondAccountServiceError maps an AccountService error to a response,
// using fallback for anything unexpected.
func respondAccountServiceError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, service.ErrAccountNotFound):
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
	case errors.Is(err, service.ErrPlanKindMismatch):
		httputil.RespondError(w, http.StatusConflict, "plan_kind_mismatch")
	case errors.Is(err, service.ErrPlanNotFound):
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
	case errors.Is(err, service.ErrPlanNotAssignable):
		httputil.RespondError(w, http.StatusForbidden, "plan_not_assignable")
	case errors.Is(err, service.ErrSuspensionNotOwned):
		httputil.RespondError(w, http.StatusForbidden, "suspension_not_owned")
	case errors.Is(err, service.ErrAccountBusy):
		httputil.RespondError(w, http.StatusConflict, "account_busy")
	case errors.Is(err, service.ErrNoDedicatedIPAvailable):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
	default:
		slog.Error("reseller account change failed", "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, fallback)
	}
}

// SuspendAccount suspends an account and its user.
func (h *Handler) SuspendAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}

	owner := mw.RoleFromCtx(r.Context()) == models.RoleOwner
	if err := h.setAccountStatus(r.Context(), owner, accountID, models.StatusSuspended); err != nil {
		respondAccountServiceError(w, err, "account_suspend_failed")
		return
	}

	h.audit.Log(r, models.AuditSuspend, "account", accountID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "suspended"})
}

// ActivateAccount re-activates a suspended account.
func (h *Handler) ActivateAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}

	owner := mw.RoleFromCtx(r.Context()) == models.RoleOwner
	if err := h.setAccountStatus(r.Context(), owner, accountID, models.StatusActive); err != nil {
		respondAccountServiceError(w, err, "account_activate_failed")
		return
	}

	h.audit.Log(r, models.AuditActivate, "account", accountID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "activated"})
}

// AssignPlan assigns a plan to an account.
func (h *Handler) AssignPlan(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	var req struct {
		PlanID uuid.UUID `json:"plan_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.PlanID == uuid.Nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	if _, ok := h.authorizeAccount(w, r, accountID); !ok {
		return
	}
	if !h.authorizePlan(w, r, req.PlanID) {
		return
	}

	account, _, _, err := h.accountSvc.ChangeAccountPlan(r.Context(), accountID, req.PlanID)
	if err != nil {
		respondAccountServiceError(w, err, "plan_assign_failed")
		return
	}

	h.audit.Log(r, models.AuditAssign, "plan", req.PlanID.String(), map[string]string{"account_id": accountID.String()})
	httputil.RespondJSON(w, http.StatusOK, account)
}

// Impersonate begins a reseller -> tenant impersonation. Like the owner
// flow it returns a one-time handoff code plus the account SPA origin
// rather than a token: the tenant UI is on a different origin, so the
// admin SPA redirects the operator's browser to the account SPA, which
// exchanges the code at /api/auth/impersonation-handoff. See
// internal/impersonation.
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

	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	account, ok := h.authorizeAccount(w, r, accountID)
	if !ok {
		return
	}

	// Scope check: reseller can only impersonate their own accounts, and an
	// owner impersonates through the admin route.
	resellerID := mw.UserIDFromCtx(r.Context())
	if account.ResellerID != resellerID {
		httputil.RespondError(w, http.StatusForbidden, "not_your_account")
		return
	}

	user, err := h.users.FindByID(r.Context(), account.UserID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusNotFound, "user_not_found")
		return
	}

	code, err := impersonation.Create(r.Context(), h.redis, mw.HandoffActor(r.Context()), user.ID, impersonation.DefaultTTL)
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
