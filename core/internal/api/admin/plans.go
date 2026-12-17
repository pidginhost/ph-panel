package admin

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// ListPlans returns a paginated list of plans.
// @Summary List plans
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Param page query int false "Page number" default(1)
// @Param per_page query int false "Items per page" default(25)
// @Success 200 {object} api.jsonResponse
// @Router /admin/plans [get]
func (h *Handler) ListPlans(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)

	// Optional filter by creator (reseller)
	if v := r.URL.Query().Get("created_by"); v != "" {
		creatorID, err := uuid.Parse(v)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
			return
		}
		plans, total, err := h.plans.ListByCreator(r.Context(), creatorID, pg.PerPage, pg.Offset)
		if err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "plans_list_failed")
			return
		}
		httputil.RespondList(w, plans, pg.Page, pg.PerPage, total)
		return
	}

	plans, total, err := h.plans.List(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "plans_list_failed")
		return
	}
	httputil.RespondList(w, plans, pg.Page, pg.PerPage, total)
}

type createPlanRequest struct {
	Kind                string       `json:"kind"`
	Name                string       `json:"name"`
	Description         string       `json:"description"`
	DiskSpaceMB         int64        `json:"disk_space_mb"`
	BandwidthMB         int64        `json:"bandwidth_mb"`
	MemoryMB            int          `json:"memory_mb"`
	CPUCores            int          `json:"cpu_cores"`
	MaxDomains          int          `json:"max_domains"`
	MaxSubdomains       int          `json:"max_subdomains"`
	MaxParkedDomains    int          `json:"max_parked_domains"`
	MaxEmailAccounts    int          `json:"max_email_accounts"`
	MaxEmailForwarders  int          `json:"max_email_forwarders"`
	MaxEmailLists       int          `json:"max_email_lists"`
	EmailQuotaMB        int          `json:"email_quota_mb"`
	OutboundMailPerHour int          `json:"outbound_mail_per_hour"`
	RedisMaxMemoryMB    int          `json:"redis_max_memory_mb"`
	MaxDatabases        int          `json:"max_databases"`
	MaxDatabaseUsers    int          `json:"max_database_users"`
	AppsEnabled         []string     `json:"apps_enabled"`
	IsDefault           bool         `json:"is_default"`
	CPULimit            optionalInt  `json:"cpu_limit"`
	PmemMB              optionalInt  `json:"pmem_mb"`
	VmemMB              optionalInt  `json:"vmem_mb"`
	MaxEntryProcs       optionalInt  `json:"max_entry_procs"`
	Nproc               optionalInt  `json:"nproc"`
	IOLimit             optionalInt  `json:"io_limit"`
	IOPSLimit           optionalInt  `json:"iops_limit"`
	InodesSoft          optionalInt  `json:"inodes_soft"`
	InodesHard          optionalInt  `json:"inodes_hard"`
	MysqlCPULimit       optionalInt  `json:"mysql_cpu_limit"`
	MysqlIOLimit        optionalInt  `json:"mysql_io_limit"`
	DedicatedIP         optionalBool `json:"dedicated_ip"`
}

type optionalBool struct {
	set   bool
	value *bool
}

func (o *optionalBool) UnmarshalJSON(data []byte) error {
	o.set = true
	if string(data) == "null" {
		o.value = nil
		return nil
	}
	var value bool
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	o.value = &value
	return nil
}

func optionalIntValue(value optionalInt) int {
	if value.value == nil {
		return 0
	}
	return *value.value
}

func optionalBoolValue(value optionalBool) bool {
	return value.value != nil && *value.value
}

func applyOptionalPlanInt(value optionalInt, target *int) {
	if !value.set {
		return
	}
	*target = optionalIntValue(value)
}

func validatePlanLVEFields(errors httputil.FieldErrors, req createPlanRequest) {
	validateOptionalIntNonNegative(errors, "cpu_limit", req.CPULimit)
	validateOptionalIntNonNegative(errors, "pmem_mb", req.PmemMB)
	validateOptionalIntNonNegative(errors, "vmem_mb", req.VmemMB)
	validateOptionalIntNonNegative(errors, "max_entry_procs", req.MaxEntryProcs)
	validateOptionalIntNonNegative(errors, "nproc", req.Nproc)
	validateOptionalIntNonNegative(errors, "io_limit", req.IOLimit)
	validateOptionalIntNonNegative(errors, "iops_limit", req.IOPSLimit)
	validateOptionalIntNonNegative(errors, "inodes_soft", req.InodesSoft)
	validateOptionalIntNonNegative(errors, "inodes_hard", req.InodesHard)
	validateOptionalIntNonNegative(errors, "mysql_cpu_limit", req.MysqlCPULimit)
	validateOptionalIntNonNegative(errors, "mysql_io_limit", req.MysqlIOLimit)
}

// CreatePlan creates a new resource plan.
// @Summary Create plan
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param body body createPlanRequest true "Plan details"
// @Success 201 {object} api.jsonResponse
// @Failure 409 {object} map[string]string "plan_name_taken"
// @Router /admin/plans [post]
func (h *Handler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	var req createPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errors := make(httputil.FieldErrors)
	httputil.ValidateRequired(errors, "name", req.Name)
	validatePlanLVEFields(errors, req)
	if errors.HasErrors() {
		errors.Respond(w)
		return
	}

	userID := mw.UserIDFromCtx(r.Context())
	if req.Kind != "" && req.Kind != models.KindHosting && req.Kind != models.KindStatic {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_kind")
		return
	}
	plan := &models.Plan{Kind: models.AccountKind(req.Kind),
		Name:                req.Name,
		Description:         req.Description,
		DiskSpaceMB:         req.DiskSpaceMB,
		BandwidthMB:         req.BandwidthMB,
		MemoryMB:            req.MemoryMB,
		CPUCores:            req.CPUCores,
		MaxDomains:          req.MaxDomains,
		MaxSubdomains:       req.MaxSubdomains,
		MaxParkedDomains:    req.MaxParkedDomains,
		MaxEmailAccounts:    req.MaxEmailAccounts,
		MaxEmailForwarders:  req.MaxEmailForwarders,
		MaxEmailLists:       req.MaxEmailLists,
		EmailQuotaMB:        req.EmailQuotaMB,
		OutboundMailPerHour: req.OutboundMailPerHour,
		RedisMaxMemoryMB:    req.RedisMaxMemoryMB,
		MaxDatabases:        req.MaxDatabases,
		MaxDatabaseUsers:    req.MaxDatabaseUsers,
		AppsEnabled:         req.AppsEnabled,
		IsDefault:           req.IsDefault,
		CPULimit:            optionalIntValue(req.CPULimit),
		PmemMB:              optionalIntValue(req.PmemMB),
		VmemMB:              optionalIntValue(req.VmemMB),
		MaxEntryProcs:       optionalIntValue(req.MaxEntryProcs),
		Nproc:               optionalIntValue(req.Nproc),
		IOLimit:             optionalIntValue(req.IOLimit),
		IOPSLimit:           optionalIntValue(req.IOPSLimit),
		InodesSoft:          optionalIntValue(req.InodesSoft),
		InodesHard:          optionalIntValue(req.InodesHard),
		MysqlCPULimit:       optionalIntValue(req.MysqlCPULimit),
		MysqlIOLimit:        optionalIntValue(req.MysqlIOLimit),
		DedicatedIP:         optionalBoolValue(req.DedicatedIP),
		CreatedBy:           &userID,
	}

	if err := h.plans.Create(r.Context(), plan); err != nil {
		if repo.IsPlanNameConflict(err) {
			httputil.RespondError(w, http.StatusConflict, "plan_name_taken")
			return
		}
		// Surface the driver error to the operator log so a malformed
		// request body, a NOT NULL violation, or an unknown column does
		// not present as an opaque 500. The HTTP body stays generic so
		// the failure mode never leaks DB internals to the caller.
		slog.Error("plan create failed", "name", plan.Name, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "plan_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "plan", plan.ID.String(), map[string]string{"name": plan.Name})
	httputil.RespondJSON(w, http.StatusCreated, plan)
}

// GetPlan returns a single plan by ID.
// @Summary Get plan
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Param id path string true "Plan ID"
// @Success 200 {object} api.jsonResponse
// @Router /admin/plans/{id} [get]
func (h *Handler) GetPlan(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	plan, err := h.plans.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "plan_get_failed")
		return
	}
	if plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}

	// Include account count
	count, _ := h.plans.AccountCount(r.Context(), id)
	type planWithCount struct {
		*models.Plan
		AccountCount int `json:"account_count"`
	}
	httputil.RespondJSON(w, http.StatusOK, planWithCount{Plan: plan, AccountCount: count})
}

// UpdatePlan updates an existing plan.
// @Summary Update plan
// @Tags Admin
// @Security BearerAuth
// @Accept json
// @Produce json
// @Param id path string true "Plan ID"
// @Param body body createPlanRequest true "Plan details"
// @Success 200 {object} api.jsonResponse
// @Failure 409 {object} map[string]string "plan_name_taken"
// @Router /admin/plans/{id} [put]
func (h *Handler) UpdatePlan(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	existing, err := h.plans.FindByID(r.Context(), id)
	if err != nil || existing == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}

	var req createPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	fields := make(httputil.FieldErrors)
	httputil.ValidateRequired(fields, "name", req.Name)
	validatePlanLVEFields(fields, req)
	if fields.HasErrors() {
		fields.Respond(w)
		return
	}

	if req.Kind != "" && req.Kind != string(existing.Kind) {
		httputil.RespondError(w, http.StatusConflict, "plan_kind_mismatch")
		return
	}
	existing.Name = req.Name
	existing.Description = req.Description
	existing.DiskSpaceMB = req.DiskSpaceMB
	existing.BandwidthMB = req.BandwidthMB
	existing.MemoryMB = req.MemoryMB
	existing.CPUCores = req.CPUCores
	existing.MaxDomains = req.MaxDomains
	existing.MaxSubdomains = req.MaxSubdomains
	existing.MaxParkedDomains = req.MaxParkedDomains
	existing.MaxEmailAccounts = req.MaxEmailAccounts
	existing.MaxEmailForwarders = req.MaxEmailForwarders
	existing.MaxEmailLists = req.MaxEmailLists
	existing.EmailQuotaMB = req.EmailQuotaMB
	existing.OutboundMailPerHour = req.OutboundMailPerHour
	existing.RedisMaxMemoryMB = req.RedisMaxMemoryMB
	existing.MaxDatabases = req.MaxDatabases
	existing.MaxDatabaseUsers = req.MaxDatabaseUsers
	existing.AppsEnabled = req.AppsEnabled
	existing.IsDefault = req.IsDefault
	applyOptionalPlanInt(req.CPULimit, &existing.CPULimit)
	applyOptionalPlanInt(req.PmemMB, &existing.PmemMB)
	applyOptionalPlanInt(req.VmemMB, &existing.VmemMB)
	applyOptionalPlanInt(req.MaxEntryProcs, &existing.MaxEntryProcs)
	applyOptionalPlanInt(req.Nproc, &existing.Nproc)
	applyOptionalPlanInt(req.IOLimit, &existing.IOLimit)
	applyOptionalPlanInt(req.IOPSLimit, &existing.IOPSLimit)
	applyOptionalPlanInt(req.InodesSoft, &existing.InodesSoft)
	applyOptionalPlanInt(req.InodesHard, &existing.InodesHard)
	applyOptionalPlanInt(req.MysqlCPULimit, &existing.MysqlCPULimit)
	applyOptionalPlanInt(req.MysqlIOLimit, &existing.MysqlIOLimit)
	var dedicated *bool
	if req.DedicatedIP.set {
		value := optionalBoolValue(req.DedicatedIP)
		dedicated = &value
	}

	if err := h.accountSvc.UpdatePlan(r.Context(), existing, dedicated); err != nil {
		if errors.Is(err, service.ErrNoDedicatedIPAvailable) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "no_dedicated_ip_available")
			return
		}
		if errors.Is(err, service.ErrAccountBusy) {
			httputil.RespondError(w, http.StatusConflict, "account_busy")
			return
		}
		if errors.Is(err, service.ErrPlanNotFound) {
			httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
			return
		}
		if repo.IsPlanNameConflict(err) {
			httputil.RespondError(w, http.StatusConflict, "plan_name_taken")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "plan_update_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "plan", existing.ID.String(), map[string]string{"name": existing.Name})
	httputil.RespondJSON(w, http.StatusOK, existing)
}

// DeletePlan removes a plan. Fails if accounts are using it.
// @Summary Delete plan
// @Tags Admin
// @Security BearerAuth
// @Param id path string true "Plan ID"
// @Success 200 {object} api.jsonResponse
// @Failure 409 {object} api.jsonResponse
// @Router /admin/plans/{id} [delete]
func (h *Handler) DeletePlan(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	if err := h.plans.Delete(r.Context(), id); err != nil {
		slog.Warn("admin: delete plan refused", "plan_id", id, "error", err)
		httputil.RespondError(w, http.StatusConflict, "plan_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "plan", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
