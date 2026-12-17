package reseller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func (h *Handler) ListPlans(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellerID := mw.UserIDFromCtx(r.Context())

	plans, total, err := h.plans.ListByCreator(r.Context(), resellerID, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "plans_list_failed")
		return
	}
	httputil.RespondList(w, plans, pg.Page, pg.PerPage, total)
}

func (h *Handler) GetPlan(w http.ResponseWriter, r *http.Request) {
	resellerID := mw.UserIDFromCtx(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	plan, err := h.plans.FindByID(r.Context(), id)
	if err != nil || plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}
	if plan.CreatedBy == nil || *plan.CreatedBy != resellerID {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}

	count, _ := h.plans.AccountCount(r.Context(), id)
	type planWithCount struct {
		models.Plan
		AccountCount int `json:"account_count"`
	}
	httputil.RespondJSON(w, http.StatusOK, planWithCount{Plan: *plan, AccountCount: count})
}

type planRequest struct {
	Kind                string `json:"kind"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	DiskSpaceMB         int64  `json:"disk_space_mb"`
	BandwidthMB         int64  `json:"bandwidth_mb"`
	MemoryMB            int    `json:"memory_mb"`
	CPUCores            int    `json:"cpu_cores"`
	MaxDomains          int    `json:"max_domains"`
	MaxSubdomains       int    `json:"max_subdomains"`
	MaxParkedDomains    int    `json:"max_parked_domains"`
	MaxEmailAccounts    int    `json:"max_email_accounts"`
	MaxEmailForwarders  int    `json:"max_email_forwarders"`
	MaxEmailLists       int    `json:"max_email_lists"`
	EmailQuotaMB        int    `json:"email_quota_mb"`
	OutboundMailPerHour int    `json:"outbound_mail_per_hour"`
	MaxDatabases        int    `json:"max_databases"`
	MaxDatabaseUsers    int    `json:"max_database_users"`
	IsDefault           bool   `json:"is_default"`
	CPULimit            int    `json:"cpu_limit"`
	PmemMB              int    `json:"pmem_mb"`
	VmemMB              int    `json:"vmem_mb"`
	MaxEntryProcs       int    `json:"max_entry_procs"`
	Nproc               int    `json:"nproc"`
	IOLimit             int    `json:"io_limit"`
	IOPSLimit           int    `json:"iops_limit"`
	InodesSoft          int    `json:"inodes_soft"`
	InodesHard          int    `json:"inodes_hard"`
	MysqlCPULimit       int    `json:"mysql_cpu_limit"`
	MysqlIOLimit        int    `json:"mysql_io_limit"`
	DedicatedIP         bool   `json:"dedicated_ip"`
}

// getResellerPlanCap loads the reseller's own plan to use as the ceiling for their plans.
func (h *Handler) getResellerPlanCap(ctx context.Context, resellerID uuid.UUID) (*models.Plan, error) {
	reseller, err := h.users.FindByID(ctx, resellerID)
	if err != nil || reseller == nil {
		return nil, fmt.Errorf("reseller not found")
	}
	if reseller.PlanID == nil {
		return nil, nil // no plan assigned, no cap
	}
	plan, err := h.plans.FindByID(ctx, *reseller.PlanID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		// The reseller has an assigned plan id that no longer resolves to a
		// row. Surface it as an error so callers fail closed rather than
		// silently dropping the ceiling and letting the reseller mint an
		// uncapped plan. (A nil plan id above is the legitimate no-cap case.)
		return nil, fmt.Errorf("reseller plan %s not found", *reseller.PlanID)
	}
	return plan, nil
}

// exceedsCap reports whether val breaks a reseller ceiling. 0 means
// unlimited in the limit checks and the agent limits, so a 0 cap leaves the
// field open and a value of 0 (or below) breaks any finite cap.
func exceedsCap(val, limit int64) bool {
	return limit > 0 && (val <= 0 || val > limit)
}

// A reseller's static form offers only disk, transfer and site count.
// Inherit limits that still apply to the Linux user. Never accept hidden
// fields from the caller or turn a finite parent limit into unlimited.
func applyStaticPlanCaps(req *planRequest, cap *models.Plan) {
	if req.Kind != models.KindStatic {
		return
	}
	*req = planRequest{Kind: req.Kind, Name: req.Name, Description: req.Description, DiskSpaceMB: req.DiskSpaceMB, BandwidthMB: req.BandwidthMB, MaxDomains: req.MaxDomains, IsDefault: req.IsDefault}
	if cap != nil {
		req.CPULimit, req.CPUCores = cap.CPULimit, cap.CPUCores
		req.PmemMB, req.VmemMB, req.MemoryMB = cap.PmemMB, cap.VmemMB, cap.MemoryMB
		req.MaxEntryProcs, req.Nproc = cap.MaxEntryProcs, cap.Nproc
		req.IOLimit, req.IOPSLimit = cap.IOLimit, cap.IOPSLimit
		req.InodesSoft, req.InodesHard = cap.InodesSoft, cap.InodesHard
	}
}

// validatePlanAgainstCap checks that every plan field is within the reseller's
// plan limits.
func validatePlanAgainstCap(req *planRequest, cap *models.Plan) string {
	if cap == nil {
		return ""
	}
	if req.Kind == models.KindStatic {
		// All other resources are unavailable or inherited above.
		cap = &models.Plan{DiskSpaceMB: cap.DiskSpaceMB, BandwidthMB: cap.BandwidthMB, MaxDomains: cap.MaxDomains}
	}
	requested := models.Plan{VmemMB: req.VmemMB, MemoryMB: req.MemoryMB}
	checks := []struct {
		val, limit int64
		code       string
	}{
		{req.DiskSpaceMB, cap.DiskSpaceMB, "plan_exceeds_disk"},
		{req.BandwidthMB, cap.BandwidthMB, "plan_exceeds_bandwidth"},
		{int64(req.MaxDomains), int64(cap.MaxDomains), "plan_exceeds_domains"},
		{int64(req.MaxSubdomains), int64(cap.MaxSubdomains), "plan_exceeds_subdomains"},
		{int64(req.MaxParkedDomains), int64(cap.MaxParkedDomains), "plan_exceeds_parked_domains"},
		{int64(req.MaxEmailAccounts), int64(cap.MaxEmailAccounts), "plan_exceeds_email_accounts"},
		{int64(req.MaxEmailForwarders), int64(cap.MaxEmailForwarders), "plan_exceeds_email_forwarders"},
		{int64(req.EmailQuotaMB), int64(cap.EmailQuotaMB), "plan_exceeds_email_quota"},
		{int64(req.OutboundMailPerHour), int64(cap.OutboundMailPerHour), "plan_exceeds_outbound_mail"},
		{int64(req.MaxDatabases), int64(cap.MaxDatabases), "plan_exceeds_databases"},
		{int64(req.MaxDatabaseUsers), int64(cap.MaxDatabaseUsers), "plan_exceeds_database_users"},
		{int64(req.CPULimit), int64(cap.CPULimit), "plan_exceeds_cpu"},
		{int64(req.PmemMB), int64(cap.PmemMB), "plan_exceeds_pmem"},
		// The agent enforces VmemMB and falls back to MemoryMB, so compare
		// what each plan actually enforces.
		{int64(requested.EnforcedMemoryMB()), int64(cap.EnforcedMemoryMB()), "plan_exceeds_vmem"},
		{int64(req.MaxEntryProcs), int64(cap.MaxEntryProcs), "plan_exceeds_entry_procs"},
		{int64(req.Nproc), int64(cap.Nproc), "plan_exceeds_nproc"},
		{int64(req.IOLimit), int64(cap.IOLimit), "plan_exceeds_io"},
		{int64(req.IOPSLimit), int64(cap.IOPSLimit), "plan_exceeds_iops"},
		{int64(req.InodesSoft), int64(cap.InodesSoft), "plan_exceeds_inodes"},
		{int64(req.InodesHard), int64(cap.InodesHard), "plan_exceeds_inodes"},
		{int64(req.MysqlCPULimit), int64(cap.MysqlCPULimit), "plan_exceeds_mysql_cpu"},
		{int64(req.MysqlIOLimit), int64(cap.MysqlIOLimit), "plan_exceeds_mysql_io"},
	}
	for _, c := range checks {
		if exceedsCap(c.val, c.limit) {
			return c.code
		}
	}
	return ""
}

func (h *Handler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	resellerID := mw.UserIDFromCtx(r.Context())

	var req planRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Name == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "plan_name_required")
		return
	}

	// Validate against reseller's plan cap. Fail closed: a lookup error must
	// not silently drop the ceiling and let a reseller mint an uncapped plan.
	cap, err := h.getResellerPlanCap(r.Context(), resellerID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "plan_cap_lookup_failed")
		return
	}
	applyStaticPlanCaps(&req, cap)
	if errCode := validatePlanAgainstCap(&req, cap); errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}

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
		MaxDatabases:        req.MaxDatabases,
		MaxDatabaseUsers:    req.MaxDatabaseUsers,
		IsDefault:           req.IsDefault,
		CPULimit:            req.CPULimit,
		PmemMB:              req.PmemMB,
		VmemMB:              req.VmemMB,
		MaxEntryProcs:       req.MaxEntryProcs,
		Nproc:               req.Nproc,
		IOLimit:             req.IOLimit,
		IOPSLimit:           req.IOPSLimit,
		InodesSoft:          req.InodesSoft,
		InodesHard:          req.InodesHard,
		MysqlCPULimit:       req.MysqlCPULimit,
		MysqlIOLimit:        req.MysqlIOLimit,
		DedicatedIP:         false, // resellers cannot assign dedicated IPs
		CreatedBy:           &resellerID,
	}

	if err := h.plans.Create(r.Context(), plan); err != nil {
		if repo.IsPlanNameConflict(err) {
			httputil.RespondError(w, http.StatusConflict, "plan_name_taken")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "plan_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "plan", plan.ID.String(), map[string]string{"name": plan.Name})
	httputil.RespondJSON(w, http.StatusCreated, plan)
}

func (h *Handler) UpdatePlan(w http.ResponseWriter, r *http.Request) {
	resellerID := mw.UserIDFromCtx(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	plan, err := h.plans.FindByID(r.Context(), id)
	if err != nil || plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}
	if plan.CreatedBy == nil || *plan.CreatedBy != resellerID {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}

	var req planRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.Kind != "" && req.Kind != string(plan.Kind) {
		httputil.RespondError(w, http.StatusConflict, "plan_kind_mismatch")
		return
	}
	req.Kind = string(plan.Kind)
	// Validate against reseller's plan cap. Fail closed: a lookup error must
	// not silently drop the ceiling and let a reseller mint an uncapped plan.
	capPlan, err := h.getResellerPlanCap(r.Context(), resellerID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "plan_cap_lookup_failed")
		return
	}
	applyStaticPlanCaps(&req, capPlan)
	if errCode := validatePlanAgainstCap(&req, capPlan); errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}

	plan.Name = req.Name
	plan.Description = req.Description
	plan.DiskSpaceMB = req.DiskSpaceMB
	plan.BandwidthMB = req.BandwidthMB
	plan.MemoryMB = req.MemoryMB
	plan.CPUCores = req.CPUCores
	plan.MaxDomains = req.MaxDomains
	plan.MaxSubdomains = req.MaxSubdomains
	plan.MaxParkedDomains = req.MaxParkedDomains
	plan.MaxEmailAccounts = req.MaxEmailAccounts
	plan.MaxEmailForwarders = req.MaxEmailForwarders
	plan.MaxEmailLists = req.MaxEmailLists
	plan.EmailQuotaMB = req.EmailQuotaMB
	plan.OutboundMailPerHour = req.OutboundMailPerHour
	plan.MaxDatabases = req.MaxDatabases
	plan.MaxDatabaseUsers = req.MaxDatabaseUsers
	plan.IsDefault = req.IsDefault
	plan.CPULimit = req.CPULimit
	plan.PmemMB = req.PmemMB
	plan.VmemMB = req.VmemMB
	plan.MaxEntryProcs = req.MaxEntryProcs
	plan.Nproc = req.Nproc
	plan.IOLimit = req.IOLimit
	plan.IOPSLimit = req.IOPSLimit
	plan.InodesSoft = req.InodesSoft
	plan.InodesHard = req.InodesHard
	plan.MysqlCPULimit = req.MysqlCPULimit
	plan.MysqlIOLimit = req.MysqlIOLimit
	plan.DedicatedIP = false // resellers cannot assign dedicated IPs

	if err := h.plans.Update(r.Context(), plan); err != nil {
		if repo.IsPlanNameConflict(err) {
			httputil.RespondError(w, http.StatusConflict, "plan_name_taken")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "plan_update_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "plan", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, plan)
}

func (h *Handler) DeletePlan(w http.ResponseWriter, r *http.Request) {
	resellerID := mw.UserIDFromCtx(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_plan_id")
		return
	}

	plan, err := h.plans.FindByID(r.Context(), id)
	if err != nil || plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}
	if plan.CreatedBy == nil || *plan.CreatedBy != resellerID {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return
	}

	if err := h.plans.Delete(r.Context(), id); err != nil {
		httputil.RespondError(w, http.StatusConflict, "plan_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "plan", id.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
