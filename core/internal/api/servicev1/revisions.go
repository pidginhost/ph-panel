package servicev1

import (
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func (h *Handler) revisionsAccount(r *http.Request) (*models.Account, error) {
	v, err := h.siteAccount(r)
	if err != nil {
		return nil, err
	}
	a, err := repo.NewAccountRepo(h.db).FindByID(r.Context(), v.ID)
	if err == nil && a == nil {
		err = serviceaccess.Missing
	}
	return a, err
}

// GetRevisions reports whether an account keeps earlier versions of its sites.
func (h *Handler) GetRevisions(w http.ResponseWriter, r *http.Request) {
	a, err := h.revisionsAccount(r)
	if err != nil {
		siteError(w, err)
		return
	}
	view, err := h.sites.Revisions(r.Context(), a)
	if err != nil {
		siteError(w, err)
		return
	}
	respond(w, 200, view)
}

// SetRevisions stores whether an account keeps earlier versions of its sites.
// Turning them off deletes those there are and needs delete_versions.
func (h *Handler) SetRevisions(w http.ResponseWriter, r *http.Request) {
	a, err := h.revisionsAccount(r)
	if err != nil {
		siteError(w, err)
		return
	}
	var input struct {
		Enabled        *bool `json:"enabled"`
		DeleteVersions bool  `json:"delete_versions"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Enabled == nil {
		fail(w, 400, "invalid_json")
		return
	}
	view, err := h.sites.SetRevisions(r.Context(), a, *input.Enabled, input.DeleteVersions)
	if err != nil {
		siteError(w, err)
		return
	}
	if view.Changed {
		action := "service.revisions.off"
		if *input.Enabled {
			action = "service.revisions.on"
		}
		h.log(r, action)
	}
	respond(w, 200, view)
}

// incompleteFailure always has the count and the paths, also when the version
// is only marked and no file is known to be missing.
func incompleteFailure(why staticsite.DeployError) map[string]any {
	return map[string]any{"code": why.Code, "message": why.Message, "count": why.Count, "paths": why.Paths}
}
