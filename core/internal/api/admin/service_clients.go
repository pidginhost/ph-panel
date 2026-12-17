package admin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
)

func managementError(w http.ResponseWriter, err error) {
	var code serviceaccess.Refusal
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httputil.RespondError(w, 404, "not_found")
	case errors.Is(err, repo.ErrTooManyCredentials):
		httputil.RespondError(w, 409, "too_many_credentials")
	case errors.Is(err, repo.ErrInvalidServiceCredential):
		httputil.RespondError(w, 422, "invalid_credential")
	case errors.As(err, &code):
		status := 422
		if code == "client_exists" || code == "client_has_accounts" {
			status = 409
		}
		httputil.RespondError(w, status, string(code))
	default:
		httputil.RespondError(w, 500, "service_management_failed")
	}
}
func clientBody(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || d.Decode(new(any)) != io.EOF {
		httputil.RespondError(w, 400, "invalid_json")
		return false
	}
	return true
}
func (h *Handler) clientResult(w http.ResponseWriter, r *http.Request, id uuid.UUID, action string, err error) {
	if err != nil {
		managementError(w, err)
		return
	}
	h.audit.Log(r, action, "service_client", id.String(), nil)
	w.WriteHeader(http.StatusNoContent)
}

// ListServiceClients lists clients and the metadata of their credentials.
func (h *Handler) ListServiceClients(w http.ResponseWriter, r *http.Request) {
	rows, err := (serviceaccess.Management{DB: h.db}).List(r.Context())
	if err != nil {
		managementError(w, err)
		return
	}
	httputil.RespondJSON(w, 200, rows)
}

// CreateServiceClient binds a billing integration to a reseller or to the authenticated owner.
func (h *Handler) CreateServiceClient(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string     `json:"name"`
		Reseller *uuid.UUID `json:"reseller_id"`
		Node     *uuid.UUID `json:"node_id"`
		Plan     uuid.UUID  `json:"plan_id"`
	}
	if !clientBody(w, r, &body) {
		return
	}
	m := serviceaccess.Management{DB: h.db}
	var c *models.ServiceClient
	var err error
	switch {
	case body.Node != nil && body.Reseller == nil:
		c, err = m.CreateDirect(r.Context(), body.Name, mw.UserIDFromCtx(r.Context()), *body.Node, body.Plan)
	case body.Reseller != nil && body.Node == nil:
		c, err = m.Create(r.Context(), body.Name, *body.Reseller, body.Plan)
	default:
		managementError(w, serviceaccess.Refusal("invalid_provider"))
		return
	}
	if err != nil {
		managementError(w, err)
		return
	}
	h.audit.Log(r, "create", "service_client", c.ID.String(), nil)
	httputil.RespondJSON(w, 201, c)
}
func serviceID(r *http.Request) uuid.UUID {
	id, _ := uuid.Parse(chi.URLParam(r, "clientID"))
	return id
}

// UpdateServiceClient pauses or resumes calls and changes hourly removal limits.
func (h *Handler) UpdateServiceClient(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AdditionalPlans *[]uuid.UUID `json:"additional_plan_ids"`
		Paused          *bool        `json:"paused"`
		Accounts        *int         `json:"removals_per_hour"`
		Sites           *int         `json:"site_removals_per_hour"`
	}
	if !clientBody(w, r, &body) {
		return
	}
	id := serviceID(r)
	if body.AdditionalPlans != nil {
		if body.Paused != nil || body.Accounts != nil || body.Sites != nil {
			managementError(w, serviceaccess.InvalidLimits)
			return
		}
		h.clientResult(w, r, id, "update", (serviceaccess.Management{DB: h.db}).ReplacePlans(r.Context(), id, mw.UserIDFromCtx(r.Context()), *body.AdditionalPlans))
		return
	}
	h.clientResult(w, r, id, "update", (serviceaccess.Management{DB: h.db}).Update(r.Context(), id, body.Paused, body.Accounts, body.Sites))
}

// DeleteServiceClient removes a client with no account history.
func (h *Handler) DeleteServiceClient(w http.ResponseWriter, r *http.Request) {
	id := serviceID(r)
	h.clientResult(w, r, id, "delete", (serviceaccess.Management{DB: h.db}).Delete(r.Context(), id))
}

// IssueServiceCredential returns the plaintext once, limited to specific source networks.
func (h *Handler) IssueServiceCredential(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Allowed []string   `json:"allowed_cidrs"`
		Expires *time.Time `json:"expires_at"`
	}
	if !clientBody(w, r, &body) {
		return
	}
	k, raw, err := (serviceaccess.Management{DB: h.db}).Issue(r.Context(), serviceID(r), body.Allowed, body.Expires)
	if err != nil {
		managementError(w, err)
		return
	}
	h.audit.Log(r, "create", "service_credential", k.ID.String(), nil)
	w.Header().Set("Cache-Control", "no-store")
	httputil.RespondJSON(w, 201, map[string]any{"credential": k, "secret": raw})
}

// RevokeServiceCredential disables future calls and can also cancel access issued since the incident.
func (h *Handler) RevokeServiceCredential(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Since *time.Time `json:"also_created_since"`
	}
	if r.ContentLength != 0 && !clientBody(w, r, &body) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "credentialID"))
	if err != nil {
		httputil.RespondError(w, 400, "invalid_id")
		return
	}
	err = (serviceaccess.Management{DB: h.db}).Revoke(r.Context(), serviceID(r), id, body.Since)
	if err != nil {
		managementError(w, err)
		return
	}
	h.audit.Log(r, "disable", "service_credential", id.String(), body)
	w.WriteHeader(http.StatusNoContent)
}
