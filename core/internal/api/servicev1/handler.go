// Package servicev1 exposes the billing API. No account is identified by its
// panel UUID in this API: every lookup starts with the authenticated client.
package servicev1

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

type Handler struct {
	db       *sql.DB
	accounts *serviceaccess.Accounts
	sites    *staticsite.Service
	deploys  *staticsite.Deploys
	events   *service.EventDispatcher

	publicURL string
	audit     *service.AuditLogger
}

func New(db *sql.DB, wiring *service.EventWiring, deploys *staticsite.Deploys, cfg *config.Config, audit *service.AuditLogger, wake func()) *Handler {
	policy := service.NewDomainNamePolicy(db, cfg.PanelHostnames())
	sites := staticsite.NewServiceFromPusher(db, wiring.Events, service.NewLimitChecker(db), wiring.Pusher, cfg.HeartbeatStaleAfter).WithNamePolicy(policy).WithRepair(func(id uuid.UUID) {
		if wiring.Repair != nil {
			wiring.Repair.Schedule(id)
		}
	}).WithWake(deploys.Wake)
	return &Handler{db: db, accounts: &serviceaccess.Accounts{DB: db, Wake: wake}, sites: sites, deploys: deploys, events: wiring.Events, publicURL: strings.TrimRight(cfg.AccountPublicURL, "/"), audit: audit}
}

func (h *Handler) Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.sites.Stop(ctx); err != nil {
		slog.Warn("stop service site operations", "error", err)
	}
}
func (h *Handler) Routes(r chi.Router) {
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "not_found") })
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) { fail(w, 405, "method_not_allowed") })
	r.Get("/nodes", h.Nodes)
	r.Get("/plans", h.Plans)
	r.Post("/capacity", h.Capacity)
	r.Get("/accounts/{ref}", h.GetAccount)
	r.Put("/accounts/{ref}", h.EnsureAccount)
	r.Put("/accounts/{ref}/limits", h.SetLimits)
	r.Post("/accounts/{ref}/suspend", h.Suspend)
	r.Post("/accounts/{ref}/activate", h.Activate)
	r.Delete("/accounts/{ref}", h.Remove)
	r.Post("/accounts/{ref}/transfer", h.Transfer)
	r.Get("/accounts/{ref}/revisions", h.GetRevisions)
	r.Put("/accounts/{ref}/revisions", h.SetRevisions)
	h.siteRoutes(r)
}

func fail(w http.ResponseWriter, status int, code string) {
	respond(w, status, map[string]string{"code": code, "message": strings.ReplaceAll(code, "_", " ")})
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status != http.StatusNoContent {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			slog.Warn("write service response", "error", err)
		}
	}
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return readObject(w, r, v, false)
}

func emptyBody(w http.ResponseWriter, r *http.Request) bool {
	return readObject(w, r, &struct{}{}, true)
}

func readObject(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	b = bytes.TrimSpace(b)
	if optional && err == nil && len(b) == 0 {
		return true
	}
	if err != nil || len(b) == 0 || b[0] != '{' {
		fail(w, 400, "invalid_json")
		return false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid_json")
		return false
	}
	return true
}
func problem(w http.ResponseWriter, err error) {
	var code serviceaccess.Refusal
	if !errors.As(err, &code) {
		slog.Error("service API request failed", "error", err)
		fail(w, 500, "internal_error")
		return
	}
	status := 409
	switch code {
	case serviceaccess.Missing:
		status = 404
	case serviceaccess.InvalidLimits, serviceaccess.PlanNotAssignable, "invalid_identifier", "invalid_contact":
		status = 422
	case serviceaccess.NoCapacity, serviceaccess.Busy, "reseller_unavailable":
		status = 503
	case serviceaccess.RemovalLimit:
		w.Header().Set("Retry-After", "3600")
		status = 429
	}
	fail(w, status, string(code))
}
func client(r *http.Request) *models.ServiceClient {
	c, _, _ := mw.ServiceClientFromCtx(r.Context())
	return c
}
func ref(r *http.Request) string                      { return chi.URLParam(r, "ref") }
func (h *Handler) log(r *http.Request, action string) { h.logDetails(r, action, nil) }

func (h *Handler) logDetails(r *http.Request, action string, details any) {
	if h.audit != nil {
		h.audit.Log(r, action, "service_account", ref(r), details)
	}
}
func (h *Handler) result(w http.ResponseWriter, r *http.Request, action string, v *serviceaccess.View, err error) {
	if err != nil {
		problem(w, err)
		return
	}
	status := 200
	if action != "" {
		h.log(r, action)
		if v.Operation != nil {
			status = 202
		}
	}
	respond(w, status, v)
}

// GetAccount reads one billing reference, including any outstanding operation.
func (h *Handler) GetAccount(w http.ResponseWriter, r *http.Request) {
	v, err := h.accounts.Get(r.Context(), client(r), ref(r))
	h.result(w, r, "", v, err)
}

// Plans lists the static plans granted to this direct billing integration.
func (h *Handler) Plans(w http.ResponseWriter, r *http.Request) {
	out, err := h.accounts.Plans(r.Context(), client(r))
	if err != nil {
		problem(w, err)
		return
	}
	respond(w, 200, out)
}

// Capacity checks a prospective purchase without exposing node telemetry.
func (h *Handler) Capacity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlanID *uuid.UUID           `json:"plan_id"`
		Ref    string               `json:"ref"`
		Limits serviceaccess.Limits `json:"limits"`
	}
	w.Header().Set("Cache-Control", "no-store")
	if !decode(w, r, &body) {
		return
	}
	if err := h.accounts.CheckCapacity(r.Context(), client(r), body.Ref, body.Limits, body.PlanID); err != nil {
		problem(w, err)
		return
	}
	respond(w, 200, map[string]bool{"available": true})
}

// EnsureAccount provisions a static account or returns the original one.
func (h *Handler) EnsureAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PlanID  *uuid.UUID             `json:"plan_id"`
		Contact *models.AccountContact `json:"contact"`
		Owner   string                 `json:"owner"`
		Limits  serviceaccess.Limits   `json:"limits"`
	}
	if !decode(w, r, &body) {
		return
	}
	v, _, err := h.accounts.EnsureContact(r.Context(), client(r), ref(r), body.Owner, body.Limits, body.PlanID, body.Contact)
	h.result(w, r, "service.ensure", v, err)
}

// SetLimits replaces the domain, storage and transfer limits.
func (h *Handler) SetLimits(w http.ResponseWriter, r *http.Request) {
	var l struct {
		serviceaccess.Limits
		PlanID *uuid.UUID `json:"plan_id"`
	}
	if !decode(w, r, &l) {
		return
	}
	v, err := h.accounts.SetLimitsInPlan(r.Context(), client(r), ref(r), l.Limits, l.PlanID)
	h.result(w, r, "service.limits", v, err)
}

// Suspend places a billing hold on an account.
func (h *Handler) Suspend(w http.ResponseWriter, r *http.Request) {
	if !emptyBody(w, r) {
		return
	}
	v, err := h.accounts.SetBillingHold(r.Context(), client(r), ref(r), true)
	h.result(w, r, "service.suspend", v, err)
}

// Activate lifts only the billing hold.
func (h *Handler) Activate(w http.ResponseWriter, r *http.Request) {
	if !emptyBody(w, r) {
		return
	}
	v, err := h.accounts.SetBillingHold(r.Context(), client(r), ref(r), false)
	h.result(w, r, "service.activate", v, err)
}

// Remove queues permanent removal of this service account.
func (h *Handler) Remove(w http.ResponseWriter, r *http.Request) {
	if !emptyBody(w, r) {
		return
	}
	v, err := h.accounts.Remove(r.Context(), client(r), ref(r))
	h.result(w, r, "service.remove", v, err)
}
