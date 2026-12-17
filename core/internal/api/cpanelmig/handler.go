// Package cpanelmig serves the cPanel account import API.
//
// One handler set behind two mounts. The admin mount and the reseller mount
// answer the same routes with the same rules; what separates them is the
// caller's role, which the scope below reads from the request rather than
// from anything the caller can set. Duplicating the surface per mount would
// let the two drift, and a drift here is a cross-operator isolation hole.
package cpanelmig

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Deps are the collaborators the routes need. Service is what does the work;
// the repositories here only answer the ownership questions the routes ask
// before handing over.
type Deps struct {
	Jobs    *repo.CpanelMigrationRepo
	Service *cpanel.MigrationService
	Users   *repo.UserRepo
	Plans   *repo.PlanRepo
	Nodes   *repo.NodeRepo
	Audit   *service.AuditLogger
}

type Handler struct {
	jobs  *repo.CpanelMigrationRepo
	svc   *cpanel.MigrationService
	users *repo.UserRepo
	plans *repo.PlanRepo
	nodes *repo.NodeRepo
	audit *service.AuditLogger
}

func New(deps Deps) *Handler {
	return &Handler{
		jobs:  deps.Jobs,
		svc:   deps.Service,
		users: deps.Users,
		plans: deps.Plans,
		nodes: deps.Nodes,
		audit: deps.Audit,
	}
}

// Routes mounts the migration API except the archive upload. The caller
// supplies the surrounding router, which already carries the mount's
// authentication and role gate.
func (h *Handler) Routes(r chi.Router) {
	r.Post("/cpanel-migrations/probe", h.Probe)
	r.Get("/cpanel-migrations", h.List)
	r.Post("/cpanel-migrations", h.Create)
	r.Get("/cpanel-migrations/{id}", h.Get)
	r.Get("/cpanel-migrations/{id}/plan", h.Plan)
	r.Post("/cpanel-migrations/{id}/apply", h.Apply)
	r.Post("/cpanel-migrations/{id}/cancel", h.Cancel)
	r.Get("/cpanel-migrations/{id}/credentials", h.Credentials)
	r.Delete("/cpanel-migrations/{id}", h.Delete)
}

// ArchiveRoutes mounts the archive upload, which is a bulk transfer rather
// than a run of operator mutations: one archive is thousands of slices. The
// caller mounts it outside the per-user mutation limit, which would stall an
// upload after a minute's worth of slices.
func (h *Handler) ArchiveRoutes(r chi.Router) {
	r.Get("/cpanel-migrations/{id}/archive", h.ArchiveOffset)
	r.Post("/cpanel-migrations/{id}/archive", h.UploadArchive)
}

// scope is who is asking. An owner may act for any operator and place on any
// node; everyone else acts only for themselves. It is derived from the
// authenticated request, never from the body, which is what stops a reseller
// naming another operator as the job's owner.
type scope struct {
	operator uuid.UUID
	owner    bool
}

func scopeOf(r *http.Request) scope {
	return scope{
		operator: mw.UserIDFromCtx(r.Context()),
		owner:    mw.RoleFromCtx(r.Context()) == models.RoleOwner,
	}
}

type probeRequest struct {
	SourceHost      string `json:"source_host"`
	SourcePort      int    `json:"source_port"`
	SourceUsername  string `json:"source_username"`
	SourceToken     string `json:"source_token"`
	InsecureSkipTLS bool   `json:"insecure_skip_tls"`
}

// Probe reports what a source would offer, before a job exists.
// @Summary Probe a cPanel source
// @Tags Migrations
// @Security BearerAuth
// @Accept json
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/probe [post]
func (h *Handler) Probe(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	fieldErrs := make(httputil.FieldErrors)
	httputil.ValidateRequired(fieldErrs, "source_host", req.SourceHost)
	httputil.ValidateRequired(fieldErrs, "source_username", req.SourceUsername)
	httputil.ValidateRequired(fieldErrs, "source_token", req.SourceToken)
	if fieldErrs.HasErrors() {
		fieldErrs.Respond(w)
		return
	}

	report, err := h.svc.Probe(r.Context(), cpanel.ProbeInput{
		Host:            req.SourceHost,
		Port:            req.SourcePort,
		Username:        req.SourceUsername,
		Token:           req.SourceToken,
		InsecureSkipTLS: req.InsecureSkipTLS,
	})
	if err != nil {
		// The raw error names the resolved address and the port's state and
		// can quote the target, so it goes to the panel's log only; the
		// caller gets a fixed reason.
		reason := cpanel.ProbeFailureReason(err)
		slog.Warn("cpanel migration: probe failed", "host", req.SourceHost, "port", req.SourcePort, "reason", reason, "error", err)
		status := http.StatusBadGateway
		if reason == cpanel.ProbeSourceInvalid || reason == cpanel.ProbeSourcePortNotAllowed || reason == cpanel.ProbeSourceUsernameInvalid {
			status = http.StatusUnprocessableEntity
		}
		httputil.RespondError(w, status, reason)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, report)
}

type createRequest struct {
	SourceKind      string     `json:"source_kind"`
	SourceHost      string     `json:"source_host"`
	SourcePort      int        `json:"source_port"`
	SourceUsername  string     `json:"source_username"`
	SourceToken     string     `json:"source_token"`
	InsecureSkipTLS bool       `json:"insecure_skip_tls"`
	NodeID          *uuid.UUID `json:"node_id"`
	PlanID          *uuid.UUID `json:"plan_id"`
	AutoApply       bool       `json:"auto_apply"`
	// ResellerID names the operator the imported account belongs to. It is
	// read only for an owner; for anyone else the job's owner is the caller,
	// whatever the body says.
	ResellerID *uuid.UUID `json:"reseller_id"`
}

// Create records a new import job. It performs no work: the runner picks the
// job up and drives it, because an import runs for hours.
// @Summary Create a cPanel migration
// @Tags Migrations
// @Security BearerAuth
// @Accept json
// @Produce json
// @Success 201 {object} httputil.JSONResponse
// @Router /cpanel-migrations [post]
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	caller := scopeOf(r)

	resellerID := caller.operator
	if caller.owner && req.ResellerID != nil {
		resellerID = *req.ResellerID
	}

	if !h.authorizePlan(w, r, caller, req.PlanID) {
		return
	}
	if !h.authorizeNode(w, r, caller, req.NodeID) {
		return
	}

	job, err := h.svc.Create(r.Context(), cpanel.CreateMigrationInput{
		CreatedBy:       caller.operator,
		ResellerID:      resellerID,
		SourceKind:      req.SourceKind,
		SourceHost:      req.SourceHost,
		SourcePort:      req.SourcePort,
		SourceUsername:  req.SourceUsername,
		SourceToken:     req.SourceToken,
		InsecureSkipTLS: req.InsecureSkipTLS,
		NodeID:          req.NodeID,
		PlanID:          req.PlanID,
		AutoApply:       req.AutoApply,
	})
	if err != nil {
		reason := cpanel.CreateFailureReason(err)
		if reason == "" {
			slog.Error("cpanel migration: create failed", "operator", caller.operator, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "cpanel_migration_create_failed")
			return
		}
		slog.Warn("cpanel migration: create refused", "operator", caller.operator, "reason", reason, "error", err)
		httputil.RespondError(w, http.StatusUnprocessableEntity, reason)
		return
	}

	h.audit.Log(r, models.AuditCreate, "cpanel_migration", job.ID.String(), map[string]string{
		"source_kind": job.SourceKind,
		"source_host": job.SourceHost,
	})
	httputil.RespondJSON(w, http.StatusCreated, job)
}

// authorizePlan mirrors the account-creation rule: a reseller must name a
// plan, since a plan-less account has no limits, and may only use one they
// own, so an import cannot attach a system plan or another reseller's plan by
// id.
func (h *Handler) authorizePlan(w http.ResponseWriter, r *http.Request, caller scope, planID *uuid.UUID) bool {
	if planID == nil && caller.owner {
		return true
	}
	if planID == nil {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "plan_required")
		return false
	}
	plan, err := h.plans.FindByID(r.Context(), *planID)
	if err != nil || plan == nil {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_found")
		return false
	}
	if !caller.owner && (plan.CreatedBy == nil || *plan.CreatedBy != caller.operator) {
		httputil.RespondError(w, http.StatusForbidden, "plan_not_assignable")
		return false
	}
	if plan.Kind == models.KindStatic {
		httputil.RespondError(w, 409, "plan_kind_mismatch")
		return false
	}
	return true
}

// authorizeNode constrains placement to the caller's node allocation, and
// fails closed when a configured allocation parses to no usable node.
func (h *Handler) authorizeNode(w http.ResponseWriter, r *http.Request, caller scope, nodeID *uuid.UUID) bool {
	if nodeID != nil {
		node, err := h.nodes.FindByID(r.Context(), *nodeID)
		if err != nil || node == nil {
			httputil.RespondError(w, http.StatusNotFound, "node_not_found")
			return false
		}
		if err := node.CheckKind(models.KindHosting); err != nil {
			httputil.RespondError(w, http.StatusConflict, err.Error())
			return false
		}
	}
	if caller.owner {
		return true
	}
	operator, err := h.users.FindByID(r.Context(), caller.operator)
	if err != nil || operator == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "operator_lookup_failed")
		return false
	}
	if _, usable := operator.NodeAllocation(); !usable {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "no_eligible_node")
		return false
	}
	if nodeID != nil && !operator.AllowsNode(*nodeID) {
		httputil.RespondError(w, http.StatusForbidden, "node_not_allowed")
		return false
	}
	return true
}

// List returns the caller's jobs. An owner sees the installation's.
// @Summary List cPanel migrations
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations [get]
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	caller := scopeOf(r)

	var (
		jobs  []models.CpanelMigration
		total int
		err   error
	)
	if caller.owner {
		jobs, total, err = h.jobs.List(r.Context(), pg.PerPage, pg.Offset)
	} else {
		jobs, total, err = h.jobs.ListByCreator(r.Context(), caller.operator, pg.PerPage, pg.Offset)
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cpanel_migrations_list_failed")
		return
	}
	httputil.RespondList(w, jobs, pg.Page, pg.PerPage, total)
}

// job loads the addressed job and verifies the caller owns it.
//
// A stranger is answered as if the job did not exist. Job ids are not
// enumerable through any listing this mount serves, so a distinct "forbidden"
// would be the only way for one operator to learn another's job exists.
func (h *Handler) job(w http.ResponseWriter, r *http.Request) (*models.CpanelMigration, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_migration_id")
		return nil, false
	}
	job, err := h.jobs.FindByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repo.ErrCpanelMigrationNotFound) {
			httputil.RespondError(w, http.StatusNotFound, "migration_not_found")
			return nil, false
		}
		httputil.RespondError(w, http.StatusInternalServerError, "cpanel_migration_lookup_failed")
		return nil, false
	}
	caller := scopeOf(r)
	if !caller.owner && job.CreatedBy != caller.operator {
		httputil.RespondError(w, http.StatusNotFound, "migration_not_found")
		return nil, false
	}
	return job, true
}

// Get returns one job.
// @Summary Get a cPanel migration
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id} [get]
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	httputil.RespondJSON(w, http.StatusOK, job)
}

// Plan returns the parsed migration plan for the operator's review.
// @Summary Get a cPanel migration plan
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/plan [get]
func (h *Handler) Plan(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	if len(job.PlanJSON) == 0 {
		httputil.RespondError(w, http.StatusNotFound, "plan_not_ready")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, job.PlanJSON)
}

// Apply records the operator's review so the job can carry on.
// @Summary Confirm a reviewed cPanel migration
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/apply [post]
func (h *Handler) Apply(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	if err := h.svc.ConfirmApply(r.Context(), job); err != nil {
		respondMigrationError(w, err)
		return
	}
	h.audit.Log(r, "apply", "cpanel_migration", job.ID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"phase": models.CpanelMigrationPhaseApplying})
}

// Cancel stops a job and releases the node's staging slot.
// @Summary Cancel a cPanel migration
// @Tags Migrations
// @Security BearerAuth
// @Accept json
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/cancel [post]
func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	// The reason is optional; a cancel with an unreadable body is still a
	// cancel, so a decode failure only costs the note.
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	reason := req.Reason
	if reason == "" {
		reason = "canceled by the operator"
	}

	if err := h.svc.Cancel(r.Context(), job, reason); err != nil {
		respondMigrationError(w, err)
		return
	}
	h.audit.Log(r, "cancel", "cpanel_migration", job.ID.String(), map[string]string{"reason": reason})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": models.CpanelMigrationStatusCanceled})
}

// Credentials hands the generated passwords over exactly once.
// @Summary Reveal a cPanel migration's generated credentials
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id}/credentials [get]
func (h *Handler) Credentials(w http.ResponseWriter, r *http.Request) {
	// Readiness changes as provisioning completes, so errors must not be
	// cached either. A cached refusal would hide the eventual one-time reveal.
	w.Header().Set("Cache-Control", "no-store")
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	creds, err := h.svc.RevealCredentials(r.Context(), job)
	if err != nil {
		respondMigrationError(w, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, creds)
}

// Delete discards a finished job and whatever it still holds on the node.
// @Summary Delete a finished cPanel migration
// @Tags Migrations
// @Security BearerAuth
// @Produce json
// @Success 200 {object} httputil.JSONResponse
// @Router /cpanel-migrations/{id} [delete]
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	job, ok := h.job(w, r)
	if !ok {
		return
	}
	if err := h.svc.Discard(r.Context(), job); err != nil {
		respondMigrationError(w, err)
		return
	}
	h.audit.Log(r, models.AuditDelete, "cpanel_migration", job.ID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// respondMigrationError maps a service refusal onto the wire. Shared so the
// two mounts cannot answer the same refusal differently.
func respondMigrationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repo.ErrCpanelMigrationCredentialsNotReady):
		httputil.RespondError(w, http.StatusConflict, "credentials_not_ready")
	case errors.Is(err, repo.ErrCpanelMigrationNoCredentials):
		// Gone rather than not-found: the credentials existed and were handed
		// over, and the operator needs to know it was their own earlier read
		// that consumed them rather than look for a job that never had any.
		httputil.RespondError(w, http.StatusGone, "credentials_already_revealed")
	case errors.Is(err, repo.ErrCpanelMigrationNotFound):
		httputil.RespondError(w, http.StatusNotFound, "migration_not_found")
	case errors.Is(err, cpanel.ErrMigrationNotAwaitingReview):
		httputil.RespondError(w, http.StatusConflict, "migration_not_awaiting_review")
	case errors.Is(err, cpanel.ErrMigrationFinished), errors.Is(err, repo.ErrCpanelMigrationFinished):
		httputil.RespondError(w, http.StatusConflict, "migration_finished")
	case errors.Is(err, cpanel.ErrMigrationRunning), errors.Is(err, repo.ErrCpanelMigrationRunning):
		httputil.RespondError(w, http.StatusConflict, "migration_running")
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "cpanel_migration_failed")
	}
}
