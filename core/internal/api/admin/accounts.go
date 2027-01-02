package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type createAccountRequest struct {
	FirstName   string     `json:"first_name"`
	LastName    string     `json:"last_name"`
	Username    string     `json:"username"`
	Email       string     `json:"email"`
	Password    string     `json:"password"`
	DisplayName string     `json:"display_name"`
	PlanID      *uuid.UUID `json:"plan_id"`
	NodeID      *uuid.UUID `json:"node_id"`
	ResellerID  *uuid.UUID `json:"reseller_id"`
	MainDomain  string     `json:"main_domain"`
}

// CreateAccount creates a new hosting account. The admin can assign it to any reseller or to themselves.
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
			status, code := service.DomainNameErrorResponse(err)
			if status == http.StatusInternalServerError {
				slog.Error("main domain name check failed", "error", err)
			}
			httputil.RespondError(w, status, code)
			return
		}
		req.MainDomain = name
	}

	// Default parent to the admin user if no reseller specified
	ownerID := mw.UserIDFromCtx(r.Context())
	parentID := ownerID
	if req.ResellerID != nil {
		parentID = *req.ResellerID
	}

	account, user, err := h.accountSvc.CreateAccount(r.Context(), service.CreateAccountInput{
		Contact:     contact,
		Username:    req.Username,
		Email:       req.Email,
		Password:    req.Password,
		DisplayName: req.DisplayName,
		PlanID:      req.PlanID,
		NodeID:      req.NodeID,
		ResellerID:  parentID,
		MainDomain:  req.MainDomain,
	})
	if err != nil {
		if errors.Is(err, service.ErrDomainNameTaken) || errors.Is(err, service.ErrDomainNameForeignParent) {
			status, code := service.DomainNameErrorResponse(err)
			httputil.RespondError(w, status, code)
			return
		}
		// Placer-side capacity exhaustion is a 422, not a 409 —
		// the request was well-formed; the fleet just can't host
		// it. Operators see a clear message and add a node.
		if errors.Is(err, service.ErrNoEligibleNode) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_eligible_node")
			return
		}
		if errors.Is(err, service.ErrNoDedicatedIPAvailable) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
			return
		}
		httputil.RespondError(w, http.StatusConflict, err.Error())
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

// GetAccount returns a single account by ID with enriched info.
func (h *Handler) GetAccount(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	account, err := h.accounts.FindByID(r.Context(), id)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}
	ips, err := repo.NewNodeIPRepo(h.db).ByAccounts(r.Context(), []uuid.UUID{id})
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}

	httputil.RespondJSON(w, http.StatusOK, accountWithIPs{Account: account, DedicatedIPs: ips[id]})
}

// accountWithIPs is an account with the dedicated addresses it holds.
type accountWithIPs struct {
	*models.Account
	DedicatedIPs []string `json:"dedicated_ips"`
}

type updateAccountRequest struct {
	Email                    string        `json:"email"`
	DisplayName              string        `json:"display_name"`
	Status                   string        `json:"status"`
	PlanID                   *uuid.UUID    `json:"plan_id"`
	NodeID                   *uuid.UUID    `json:"node_id,omitempty"`
	RuntimeName              string        `json:"runtime_name,omitempty"`
	RuntimeVersion           string        `json:"runtime_version,omitempty"`
	OverrideDiskSpaceMB      optionalInt64 `json:"override_disk_space_mb"`
	OverrideBandwidthMB      optionalInt64 `json:"override_bandwidth_mb"`
	OverrideMaxDomains       optionalInt   `json:"override_max_domains"`
	OverrideMaxSubdomains    optionalInt   `json:"override_max_subdomains"`
	OverrideMaxEmailAccounts optionalInt   `json:"override_max_email_accounts"`
	OverrideMaxDatabases     optionalInt   `json:"override_max_databases"`
	OverrideRedisMaxMemoryMB optionalInt   `json:"override_redis_max_memory_mb"`
}

type optionalInt64 struct {
	set   bool
	value *int64
}

func (o *optionalInt64) UnmarshalJSON(data []byte) error {
	o.set = true
	if string(data) == "null" {
		o.value = nil
		return nil
	}
	var value int64
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	o.value = &value
	return nil
}

type optionalInt struct {
	set   bool
	value *int
}

func (o *optionalInt) UnmarshalJSON(data []byte) error {
	o.set = true
	if string(data) == "null" {
		o.value = nil
		return nil
	}
	var value int
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	o.value = &value
	return nil
}

type migrateAccountRequest struct {
	ToNodeID uuid.UUID `json:"to_node_id"`
}

type changeAccountPlanRequest struct {
	PlanID uuid.UUID `json:"plan_id"`
}

// UpdateAccount updates an account's details.
func (h *Handler) UpdateAccount(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	account, err := h.accounts.FindByID(r.Context(), id)
	if err != nil || account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	}

	var req updateAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	fieldErrs := make(httputil.FieldErrors)
	if req.Status != "" && req.Status != models.StatusActive && req.Status != models.StatusSuspended {
		fieldErrs["status"] = "invalid_status"
	}
	validateOptionalInt64NonNegative(fieldErrs, "override_disk_space_mb", req.OverrideDiskSpaceMB)
	validateOptionalInt64NonNegative(fieldErrs, "override_bandwidth_mb", req.OverrideBandwidthMB)
	validateOptionalIntNonNegative(fieldErrs, "override_max_domains", req.OverrideMaxDomains)
	validateOptionalIntNonNegative(fieldErrs, "override_max_subdomains", req.OverrideMaxSubdomains)
	validateOptionalIntNonNegative(fieldErrs, "override_max_email_accounts", req.OverrideMaxEmailAccounts)
	validateOptionalIntNonNegative(fieldErrs, "override_max_databases", req.OverrideMaxDatabases)
	validateOptionalIntNonNegative(fieldErrs, "override_redis_max_memory_mb", req.OverrideRedisMaxMemoryMB)
	if fieldErrs.HasErrors() {
		fieldErrs.Respond(w)
		return
	}

	// Signed zones keep their keys on the current primary. The agent
	// call stays outside the transaction and its locks.
	if req.NodeID != nil && account.NodeID != nil && *req.NodeID != *account.NodeID {
		dnssecCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		err := service.CheckSignedZones(dnssecCtx, h.db, h.applyPusher, id, *account.NodeID)
		cancel()
		if err != nil {
			if !respondClusterRefusal(w, err) {
				httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
			}
			return
		}
	}

	// Capture the predecessor under the same lock as the update, so
	// concurrent requests emit the actual sequence of node transitions.
	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}
	defer tx.Rollback() //nolint:errcheck
	// A node change is checked against the DNS cluster under the fleet
	// lock, which is taken before the account row lock.
	if req.NodeID != nil {
		if err := repo.LockDNSFleetActivation(r.Context(), tx); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
			return
		}
	}
	accounts := repo.NewAccountRepo(tx)
	users := repo.NewUserRepo(tx)
	account, err = service.LockAccountForChange(r.Context(), tx, id)
	switch {
	case errors.Is(err, service.ErrAccountNotFound):
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	case errors.Is(err, service.ErrAccountBusy):
		httputil.RespondError(w, http.StatusConflict, "account_busy")
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}
	user, err := users.FindByID(r.Context(), account.UserID)
	if err != nil || user == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "user_not_found")
		return
	}
	auditDetails := accountUpdateAuditDetails(account, user, req)
	if (req.Email != "" && req.Email != user.Email) ||
		changesOverride(req.OverrideDiskSpaceMB.set, req.OverrideDiskSpaceMB.value, account.OverrideDiskSpaceMB) ||
		changesOverride(req.OverrideBandwidthMB.set, req.OverrideBandwidthMB.value, account.OverrideBandwidthMB) ||
		changesOverride(req.OverrideMaxDomains.set, req.OverrideMaxDomains.value, account.OverrideMaxDomains) {
		managed, err := accounts.BillingManaged(r.Context(), account)
		if err != nil {
			respondAccountChangeError(w, err, "account_update_failed")
			return
		}
		if managed {
			respondAccountChangeError(w, service.ErrManagedAccount, "")
			return
		}
	}
	previousNodeID := account.NodeID
	previousPlanID := account.PlanID

	if req.Email != "" {
		user.Email = req.Email
	}
	if req.DisplayName != "" {
		user.DisplayName = req.DisplayName
	}
	if req.Status != "" {
		user.Status = req.Status
		account.Status = req.Status
		// An operator-set status is the operator's, even when it repeats
		// a bandwidth suspension, so the enforcer must not lift it.
		account.SuspensionReason = ""
	}
	if req.PlanID != nil {
		plan, err := repo.NewPlanRepo(tx).FindByID(r.Context(), *req.PlanID)
		if err != nil {
			httputil.RespondError(w, 500, "plan_lookup_failed")
			return
		}
		if plan == nil {
			httputil.RespondError(w, 404, "plan_not_found")
			return
		}
		if plan.Kind != account.Kind {
			httputil.RespondError(w, http.StatusConflict, "plan_kind_mismatch")
			return
		}
		user.PlanID = req.PlanID
		account.PlanID = req.PlanID
	}
	// Allow re-binding an existing account to a node. Used to
	// recover from the legacy "auto" SelectItem bug where the
	// create flow stored node_id=NULL. Setting a node here makes
	// the AgentPushHooks UPDATE fire on save, but the agent
	// rejects UPDATE for an unknown tenant — the install/manual-
	// provision flows that need this account on the agent must
	// then drive a Tenant CREATE explicitly. WP install handler
	// does this correctly.
	if req.NodeID != nil {
		if !sameNode(previousNodeID, req.NodeID) {
			var placementErr error
			if account.Kind == models.KindStatic {
				placementErr = service.ReserveStaticSlot(r.Context(), tx, *req.NodeID)
			} else {
				node, err := repo.NewNodeRepo(tx).FindByID(r.Context(), *req.NodeID)
				placementErr = err
				if err == nil {
					placementErr = service.CheckPlacement(r.Context(), tx, node, string(account.Kind))
				}
			}
			if placementErr != nil {
				switch {
				case errors.Is(placementErr, models.ErrNodeKindMismatch), errors.Is(placementErr, models.ErrNodeDNSOnly):
					httputil.RespondError(w, 409, placementErr.Error())
				case errors.Is(placementErr, service.ErrNoEligibleNode):
					httputil.RespondError(w, 409, "no_eligible_node")
				default:
					httputil.RespondError(w, 500, "account_update_failed")
				}
				return
			}
			if err := h.clusterGuard.CheckAccountMove(r.Context(), tx, id); err != nil {
				if !respondClusterRefusal(w, err) {
					httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
				}
				return
			}
			err := service.CheckStaticSiteNode(r.Context(), tx, id, *req.NodeID, h.config.HeartbeatStaleAfter)
			if errors.Is(err, service.ErrNodeLacksStaticSites) {
				httputil.RespondError(w, http.StatusConflict, "node_unsupported")
				return
			}
			if err != nil {
				httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
				return
			}
		}
		account.NodeID = req.NodeID
	}
	applyOptionalInt64(req.OverrideDiskSpaceMB, &account.OverrideDiskSpaceMB)
	applyOptionalInt64(req.OverrideBandwidthMB, &account.OverrideBandwidthMB)
	applyOptionalInt(req.OverrideMaxDomains, &account.OverrideMaxDomains)
	applyOptionalInt(req.OverrideMaxSubdomains, &account.OverrideMaxSubdomains)
	applyOptionalInt(req.OverrideMaxEmailAccounts, &account.OverrideMaxEmailAccounts)
	applyOptionalInt(req.OverrideMaxDatabases, &account.OverrideMaxDatabases)
	applyOptionalInt(req.OverrideRedisMaxMemoryMB, &account.OverrideRedisMaxMemoryMB)
	// Keeping the current runtime must not block unrelated account edits
	// after a node stops advertising it. A node change still needs validation,
	// even when the request omits the runtime fields.
	runtimeName, runtimeVersion := account.RuntimeName, account.RuntimeVersion
	if req.RuntimeName != "" || req.RuntimeVersion != "" {
		runtimeName, runtimeVersion = req.RuntimeName, req.RuntimeVersion
	}
	if account.Kind == models.KindStatic {
		if runtimeName != "static" || runtimeVersion != "" {
			httputil.RespondError(w, http.StatusConflict, "not_available_on_static")
			return
		}
	} else if runtimeName != account.RuntimeName || runtimeVersion != account.RuntimeVersion || !sameNode(previousNodeID, account.NodeID) {
		errCode, err := h.validateRuntimeForAccount(r.Context(), account, runtimeName, runtimeVersion)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "runtime_validation_failed")
			return
		}
		if errCode != "" {
			httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
			return
		}
	}
	account.RuntimeName = runtimeName
	account.RuntimeVersion = runtimeVersion

	if err := users.Update(r.Context(), user); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}
	if err := accounts.Update(r.Context(), account); err != nil {
		if errors.Is(err, models.ErrPlanKindMismatch) || errors.Is(err, models.ErrNodeKindMismatch) {
			httputil.RespondError(w, http.StatusConflict, err.Error())
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}
	// A new plan or node needs a free dedicated address; an unchanged one
	// keeps the account editable while none is free.
	addrs, err := service.SyncDedicatedIPs(r.Context(), tx, account,
		!sameNode(previousPlanID, account.PlanID) || !sameNode(previousNodeID, account.NodeID))
	if errors.Is(err, service.ErrNoDedicatedIPAvailable) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_update_failed")
		return
	}

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventAccountUpdated, AccountID: account.ID,
		Account: account, User: user,
	})
	if addrs.Changed && sameNode(previousNodeID, account.NodeID) && account.NodeID != nil {
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventAccountAddressChanged, AccountID: account.ID,
			Account: account, User: user,
			NodeID: account.NodeID, PreviousNodeID: account.NodeID, PreviousIPs: addrs.Previous,
		})
	}
	if !sameNode(previousNodeID, account.NodeID) {
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventAccountNodeChanged, AccountID: account.ID,
			Account: account, User: user,
			NodeID: account.NodeID, PreviousNodeID: previousNodeID, PreviousIPs: addrs.Previous,
		})
	}
	h.audit.Log(r, models.AuditUpdate, "account", id.String(), auditDetailsOrNil(auditDetails))
	httputil.RespondJSON(w, http.StatusOK, account)
}

// respondAccountChangeError answers a refused account change with 409, and any
// other failure with fallback.
func respondAccountChangeError(w http.ResponseWriter, err error, fallback string) {
	if errors.Is(err, service.ErrManagedAccount) {
		httputil.RespondError(w, http.StatusConflict, "account_managed_by_billing")
		return
	}
	if errors.Is(err, service.ErrAccountBusy) {
		httputil.RespondError(w, http.StatusConflict, "account_busy")
		return
	}
	if errors.Is(err, repo.ErrZoneHoldsNameservers) {
		httputil.RespondErrorDetail(w, http.StatusConflict, "zone_holds_nameservers", err.Error())
		return
	}
	httputil.RespondError(w, http.StatusInternalServerError, fallback)
}

func sameNode(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func accountUpdateAuditDetails(account *models.Account, user *models.User, req updateAccountRequest) map[string]string {
	details := map[string]string{}
	if req.Email != "" && req.Email != user.Email {
		details["email"] = "changed"
	}
	if req.DisplayName != "" && req.DisplayName != user.DisplayName {
		details["display_name"] = "changed"
	}
	if req.Status != "" && req.Status != account.Status {
		details["status"] = "changed"
	}
	if req.PlanID != nil && (account.PlanID == nil || *account.PlanID != *req.PlanID) {
		details["plan_id"] = "changed"
	}
	if req.NodeID != nil && (account.NodeID == nil || *account.NodeID != *req.NodeID) {
		details["node_id"] = "changed"
	}
	if req.RuntimeName != "" && req.RuntimeName != account.RuntimeName {
		details["runtime_name"] = "changed"
	}
	if req.RuntimeVersion != "" && req.RuntimeVersion != account.RuntimeVersion {
		details["runtime_version"] = "changed"
	}
	markOptionalInt64Change(details, "override_disk_space_mb", req.OverrideDiskSpaceMB, account.OverrideDiskSpaceMB)
	markOptionalInt64Change(details, "override_bandwidth_mb", req.OverrideBandwidthMB, account.OverrideBandwidthMB)
	markOptionalIntChange(details, "override_max_domains", req.OverrideMaxDomains, account.OverrideMaxDomains)
	markOptionalIntChange(details, "override_max_subdomains", req.OverrideMaxSubdomains, account.OverrideMaxSubdomains)
	markOptionalIntChange(details, "override_max_email_accounts", req.OverrideMaxEmailAccounts, account.OverrideMaxEmailAccounts)
	markOptionalIntChange(details, "override_max_databases", req.OverrideMaxDatabases, account.OverrideMaxDatabases)
	markOptionalIntChange(details, "override_redis_max_memory_mb", req.OverrideRedisMaxMemoryMB, account.OverrideRedisMaxMemoryMB)
	return details
}

func auditDetailsOrNil(details map[string]string) map[string]string {
	if len(details) == 0 {
		return nil
	}
	return details
}

func changesOverride[T comparable](set bool, next, current *T) bool {
	if !set || next == current {
		return false
	}
	return next == nil || current == nil || *next != *current
}

func markOptionalInt64Change(details map[string]string, key string, next optionalInt64, current *int64) {
	if changesOverride(next.set, next.value, current) {
		details[key] = "changed"
	}
}

func markOptionalIntChange(details map[string]string, key string, next optionalInt, current *int) {
	if changesOverride(next.set, next.value, current) {
		details[key] = "changed"
	}
}

func validateOptionalInt64NonNegative(errors httputil.FieldErrors, field string, value optionalInt64) {
	if value.set && value.value != nil && *value.value < 0 {
		errors[field] = "must be greater than or equal to 0"
	}
}

func validateOptionalIntNonNegative(errors httputil.FieldErrors, field string, value optionalInt) {
	if value.set && value.value != nil && *value.value < 0 {
		errors[field] = "must be greater than or equal to 0"
	}
}

func applyOptionalInt64(value optionalInt64, target **int64) {
	if value.set {
		*target = value.value
	}
}

func applyOptionalInt(value optionalInt, target **int) {
	if value.set {
		*target = value.value
	}
}

func (h *Handler) ChangeAccountPlan(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}

	var req changeAccountPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.PlanID == uuid.Nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	account, _, plan, err := h.accountSvc.ChangeAccountPlan(r.Context(), id, req.PlanID)
	switch {
	case err == nil:
	case errors.Is(err, service.ErrAccountNotFound):
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return
	case errors.Is(err, service.ErrPlanKindMismatch):
		httputil.RespondError(w, http.StatusConflict, "plan_kind_mismatch")
		return
	case errors.Is(err, service.ErrPlanNotFound):
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	case errors.Is(err, service.ErrAccountBusy):
		httputil.RespondError(w, http.StatusConflict, "account_busy")
		return
	case errors.Is(err, service.ErrNoDedicatedIPAvailable):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
		return
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "plan_change_failed")
		return
	}

	h.audit.Log(r, models.AuditAssign, "plan", req.PlanID.String(), map[string]string{"account_id": id.String()})
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"account": account,
		"plan":    plan,
	})
}

func (h *Handler) validateRuntimeForAccount(ctx context.Context, account *models.Account, name, version string) (string, error) {
	rows, err := h.runtimes.List(ctx)
	if err != nil {
		return "", err
	}
	choices := service.RuntimeChoicesFromCatalog(rows)
	if !service.RuntimeChoiceValid(choices, name, version) {
		if _, ok := choices[strings.TrimSpace(name)]; !ok {
			return "invalid_runtime_name", nil
		}
		return "invalid_runtime_version", nil
	}
	if account.NodeID != nil && h.nodeHealth != nil {
		capabilities, err := h.nodeHealth.Capabilities(ctx, *account.NodeID)
		if err != nil {
			return "", err
		}
		if !service.RuntimeInstalledOnNode(capabilities, name, version) {
			return "runtime_not_available_on_node", nil
		}
	}
	rt, err := h.runtimes.FindByNameVersion(ctx, name, version)
	if err != nil {
		return "", err
	}
	if rt == nil || len(rt.Scope) == 0 || account.NodeID == nil {
		return "", nil
	}
	node, err := h.nodes.FindByID(ctx, *account.NodeID)
	if err != nil {
		return "", err
	}
	if node != nil && !service.ScopeMatchesLabels(rt.Scope, node.Labels) {
		return "runtime_not_available_on_node", nil
	}
	return "", nil
}

// MigrateAccount accepts a suspended backup/restore move to a destination
// node with compatible backup repository access. It answers 202 once the
// migration row exists; the move runs as a background job because it takes
// far longer than a proxy keeps the request open. The admin UI follows the
// row on the Migrations page.
func (h *Handler) MigrateAccount(w http.ResponseWriter, r *http.Request) {
	if h.backupSvc == nil || h.backupConfigs == nil || h.nodePush == nil || h.jobs == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "migration_not_configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	var req migrateAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.ToNodeID == uuid.Nil {
		httputil.RespondError(w, http.StatusBadRequest, "missing_to_node_id")
		return
	}

	migrationSvc := service.NewTenantMigrationService(h.db, h.backupConfigs, h.backupSvc, h.nodePush, h.accountSvc, h.events, nil).
		WithDNSSEC(h.applyPusher).
		WithHeartbeatStaleAfter(h.config.HeartbeatStaleAfter)
	migration, err := migrationSvc.Start(r.Context(), service.TenantMigrationInput{
		AccountID: id,
		ToNodeID:  req.ToNodeID,
	})
	if err != nil {
		if errors.Is(err, repo.ErrAccountMigrationInProgress) {
			httputil.RespondError(w, http.StatusConflict, "account_migration_in_progress")
			return
		}
		if errors.Is(err, repo.ErrBackupRestoreInProgress) {
			httputil.RespondError(w, http.StatusConflict, "restore_in_progress")
			return
		}
		if respondClusterRefusal(w, err) {
			return
		}
		respondMoveRefusal(w, r, id, migration, err)
		return
	}

	// Run updates the row it is given as it advances; hand it a copy so the
	// response below does not race the job.
	job := *migration
	if err := h.jobs.Go(r.Context(), "account_migration", service.AccountMigrationJobTimeout, func(ctx context.Context) {
		if _, err := migrationSvc.Run(ctx, &job); err != nil {
			slog.WarnContext(ctx, "account migration failed",
				"migration_id", migration.ID, "account_id", id, "error", err)
		}
	}); err != nil {
		if _, abandonErr := migrationSvc.Abandon(r.Context(), migration, err); abandonErr != nil {
			slog.WarnContext(r.Context(), "account migration abandoned",
				"migration_id", migration.ID, "account_id", id, "error", abandonErr)
		}
		httputil.RespondError(w, http.StatusServiceUnavailable, "panel_shutting_down")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "account_migration", migration.ID.String(), map[string]string{
		"account_id":     id.String(),
		"source_node_id": migration.SourceNodeID.String(),
		"dest_node_id":   migration.DestNodeID.String(),
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]any{"migration": migration})
}

// respondMoveRefusal answers a move that Start refused. The cause names
// accounts and nodes by id, so it goes to the log and the caller gets a code.
// A migration row is sent along when Start recorded the failed attempt.
func respondMoveRefusal(w http.ResponseWriter, r *http.Request, accountID uuid.UUID, migration *models.AccountMigration, err error) {
	status, code := http.StatusInternalServerError, "account_migration_failed"
	switch {
	case errors.Is(err, service.ErrNoDedicatedIPAvailable):
		status, code = http.StatusUnprocessableEntity, "no_dedicated_ip_available"
	case errors.Is(err, service.ErrMigrationAccountNotFound):
		status, code = http.StatusNotFound, "account_not_found"
	case errors.Is(err, service.ErrMigrationSameNode):
		status, code = http.StatusConflict, "account_already_on_node"
	case errors.Is(err, service.ErrMigrationNodeUnavailable):
		status, code = http.StatusConflict, "migration_node_unavailable"
	case errors.Is(err, models.ErrNodeKindMismatch), errors.Is(err, service.ErrNoEligibleNode):
		status, code = http.StatusConflict, "node_kind_mismatch"
	case errors.Is(err, models.ErrNodeDNSOnly):
		status, code = http.StatusConflict, "node_dns_only"
	case errors.Is(err, service.ErrNodeLacksStaticSites):
		status, code = http.StatusConflict, "node_unsupported"
	case errors.Is(err, service.ErrBackupRepositoryMismatch):
		status, code = http.StatusConflict, "backup_repository_mismatch"
	}
	if status == http.StatusInternalServerError {
		slog.ErrorContext(r.Context(), "account migration could not start", "account_id", accountID, "error", err)
	} else {
		slog.WarnContext(r.Context(), "account migration refused", "account_id", accountID, "code", code, "error", err)
	}
	if migration != nil {
		publicMigration := *migration
		publicMigration.Error = ""
		httputil.RespondErrorData(w, status, code, map[string]any{"migration": publicMigration})
		return
	}
	httputil.RespondError(w, status, code)
}

// SuspendAccount transitions the account to `suspended`. The agent
// stops the tenant's php-fpm pool, returns a suspended page from
// nginx, and stops mail delivery; DBs stay online (read-only) so an
// unsuspend doesn't lose data. DNS records are left intact so the
// domain still resolves and shows the suspended page.
func (h *Handler) SuspendAccount(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if err := h.accountSvc.SuspendAccount(r.Context(), id); err != nil {
		respondAccountChangeError(w, err, "suspend_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "account", id.String(), map[string]string{"action": "suspend"})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "suspended"})
}

// ActivateAccount reverses Suspend: php-fpm restarts, nginx serves
// the normal vhost again, mail resumes. Idempotent; calling on an
// already-active account is a no-op.
func (h *Handler) ActivateAccount(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if err := h.accountSvc.ActivateAccount(r.Context(), id); err != nil {
		respondAccountChangeError(w, err, "activate_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "account", id.String(), map[string]string{"action": "activate"})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "active"})
}

// TerminateAccount tears the tenant down: agent deprovisions
// everything, panel soft-deletes account + user rows. No grace
// period, no undo — the SPA's confirmation modal is the operator
// safety. Audit logs preserve the action for post-mortem.
func (h *Handler) TerminateAccount(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if err := h.accountSvc.TerminateAccount(r.Context(), id); err != nil {
		respondAccountChangeError(w, err, "terminate_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "account", id.String(), map[string]string{"action": "terminate"})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
