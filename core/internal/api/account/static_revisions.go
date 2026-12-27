package account

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// GetStaticRevisions reports whether the account keeps earlier versions of
// its static sites, and what they take.
func (h *Handler) GetStaticRevisions(w http.ResponseWriter, r *http.Request) {
	account, ok := h.revisionsAccount(w, r)
	if !ok {
		return
	}
	view, err := h.staticSites.Revisions(r.Context(), account)
	if err != nil {
		respondRevisionsError(w, r, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, view)
}

// PutStaticRevisions stores whether the account keeps earlier versions of
// its static sites. Turning them off deletes those there are and needs
// delete_versions. The node confirms the choice later.
func (h *Handler) PutStaticRevisions(w http.ResponseWriter, r *http.Request) {
	account, ok := h.revisionsAccount(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled        *bool `json:"enabled"`
		DeleteVersions bool  `json:"delete_versions"`
	}
	if !decodeStrictBody(w, r, &req, false) {
		return
	}
	if req.Enabled == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	view, err := h.staticSites.SetRevisions(r.Context(), account, *req.Enabled, req.DeleteVersions)
	if err != nil {
		respondRevisionsError(w, r, err)
		return
	}
	if view.Changed {
		h.audit.Log(r, models.AuditUpdate, "static_revisions", account.ID.String(), map[string]bool{"enabled": *req.Enabled})
	}
	httputil.RespondJSON(w, http.StatusOK, view)
}

func (h *Handler) revisionsAccount(w http.ResponseWriter, r *http.Request) (*models.Account, bool) {
	account, err := h.accounts.FindByID(r.Context(), mw.AccountIDFromCtx(r.Context()))
	if err != nil {
		respondRevisionsError(w, r, err)
		return nil, false
	}
	if account == nil {
		httputil.RespondError(w, http.StatusNotFound, "account_not_found")
		return nil, false
	}
	return account, true
}

func respondRevisionsError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, staticsite.ErrConfirmationRequired):
		httputil.RespondError(w, http.StatusUnprocessableEntity, "confirmation_required")
	case errors.Is(err, staticsite.ErrNodeUnsupported):
		httputil.RespondError(w, http.StatusConflict, "node_unsupported")
	case errors.Is(err, staticsite.ErrAccountSuspended):
		httputil.RespondError(w, http.StatusForbidden, "account_suspended")
	default:
		slog.ErrorContext(r.Context(), "earlier versions of static sites failed",
			"account_id", mw.AccountIDFromCtx(r.Context()), "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "internal_error")
	}
}

// decodeStrictBody reads one JSON object and refuses fields dst does not
// have. With optional, an empty body leaves dst as it is.
func decodeStrictBody(w http.ResponseWriter, r *http.Request, dst any, optional bool) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSiteControlRequestBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
		return false
	}
	body = bytes.TrimSpace(body)
	if err == nil && optional && len(body) == 0 {
		return true
	}
	if err == nil && (len(body) == 0 || body[0] != '{') {
		err = errors.New("not a JSON object")
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err = dec.Decode(dst); err == nil && dec.Decode(new(any)) != io.EOF {
			err = errors.New("more than one JSON value")
		}
	}
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return false
	}
	return true
}
