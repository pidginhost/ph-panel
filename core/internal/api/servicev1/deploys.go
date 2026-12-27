package servicev1

import (
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

func (s siteRequest) issuer(r *http.Request) *staticsite.ServiceIssuer {
	c, k, _ := mw.ServiceClientFromCtx(r.Context())
	return &staticsite.ServiceIssuer{ClientID: c.ID, CredentialID: k, Ref: s.account.Ref, Owner: s.account.Owner}
}

// Refuse issuance before writing a secret if the caller cannot use it
// over HTTPS. In particular, never infer an origin from the request Host.
func (h *Handler) origin(w http.ResponseWriter) string {
	origin, err := (&config.Config{AccountPublicURL: h.publicURL}).AccountOrigin()
	if err != nil || !strings.HasPrefix(origin, "https://") {
		fail(w, 503, "account_url_unavailable")
		return ""
	}
	return origin
}

func (h *Handler) openDeploy(w http.ResponseWriter, r *http.Request, s siteRequest) {
	var input struct {
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
		Note   string `json:"note"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Size < 1 {
		fail(w, 422, "invalid_size")
		return
	}
	sum, err := hex.DecodeString(input.SHA256)
	if err != nil || len(sum) != 32 || strings.ToLower(input.SHA256) != input.SHA256 {
		fail(w, 422, "invalid_sha256")
		return
	}
	origin := h.origin(w)
	if origin == "" {
		return
	}
	limits, err := h.deploys.Limits(r.Context())
	if err != nil {
		siteError(w, err)
		return
	}
	if input.Size > limits.ArchiveBytes {
		fail(w, 413, "archive_too_large")
		return
	}
	dep, ticket, err := h.deploys.Open(r.Context(), staticsite.OpenInput{Domain: s.domain, Source: models.StaticDeploySourceService, Issuer: s.issuer(r), Note: input.Note, Size: input.Size, SHA256: sum})
	if err != nil {
		siteError(w, err)
		return
	}
	h.log(r, "service.deploy.open")
	respond(w, 201, map[string]any{"id": dep.ID, "ticket": ticket, "upload_url": origin + staticdeploy.Prefix + "/" + dep.ID.String(), "expires_at": dep.TicketExpiresAt.UTC(), "limits": limits})
}

func deployFailure(why staticsite.DeployError) map[string]any {
	var line *int
	if why.Line > 0 {
		line = &why.Line
	}
	return map[string]any{"code": why.Code, "message": why.Message, "line": line}
}

func deployView(st *staticsite.DeployState) map[string]any {
	var failure map[string]any
	if st.Error != nil {
		failure = deployFailure(*st.Error)
	}
	return map[string]any{"id": st.ID, "state": st.State, "size": st.TotalBytes, "received": st.ReceivedBytes, "note": st.Note, "notices": st.Notices, "created_at": st.CreatedAt, "error": failure}
}

func (h *Handler) getDeploy(w http.ResponseWriter, r *http.Request, s siteRequest) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, 404, "deploy_not_found")
		return
	}
	dep, err := h.deploys.Get(r.Context(), id)
	if err != nil {
		siteError(w, err)
		return
	}
	if dep.DomainID != s.domain.ID || dep.AccountID != s.account.ID {
		fail(w, 404, "deploy_not_found")
		return
	}
	state, err := h.deploys.State(r.Context(), dep)
	if err != nil {
		siteError(w, err)
		return
	}
	respond(w, 200, deployView(state))
}

func (h *Handler) listDeploys(w http.ResponseWriter, r *http.Request, s siteRequest) {
	deps, err := repo.NewStaticDeployRepo(h.db).ListByDomain(r.Context(), s.domain.ID)
	if err != nil {
		siteError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(deps))
	for i := range deps {
		if deps[i].AccountID != s.account.ID {
			continue
		}
		state, err := h.deploys.State(r.Context(), &deps[i])
		if err != nil {
			siteError(w, err)
			return
		}
		out = append(out, deployView(state))
	}
	respond(w, 200, out)
}

func (h *Handler) listReleases(w http.ResponseWriter, r *http.Request, s siteRequest) {
	releases, err := h.sites.Releases(r.Context(), s.domain)
	if err != nil {
		siteError(w, err)
		return
	}
	out := make([]map[string]any, 0, len(releases))
	for _, rel := range releases {
		out = append(out, map[string]any{"id": rel.ID, "created_at": rel.CreatedAt, "size": rel.Bytes, "note": rel.Note, "live": rel.Live, "stored_bytes": rel.StoredBytes, "incomplete": rel.Incomplete})
	}
	respond(w, 200, out)
}

func (h *Handler) changeRelease(w http.ResponseWriter, r *http.Request, s siteRequest) {
	var input struct {
		AcceptIncomplete bool `json:"accept_incomplete"`
	}
	if r.Method == http.MethodDelete {
		if !emptyBody(w, r) {
			return
		}
	} else if !readObject(w, r, &input, true) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, 404, "release_missing")
		return
	}
	if r.Method == http.MethodDelete {
		err = h.sites.DeleteRelease(r.Context(), s.domain, id, func() { h.log(r, "service.release.delete") })
		if err != nil {
			siteError(w, err)
			return
		}
		respond(w, 204, nil)
		return
	}
	result, err := h.sites.Activate(r.Context(), s.domain, id, input.AcceptIncomplete, func() {
		// The entry is written before the node answers, so it tells an accepted
		// version from one that may be refused for the files it lacks.
		var details any
		if input.AcceptIncomplete {
			details = map[string]bool{"accept_incomplete": true}
		}
		h.logDetails(r, "service.release.activate", details)
	})
	if err != nil {
		siteError(w, err)
		return
	}
	status := 200
	if result.Running {
		status = 202
	}
	respond(w, status, result)
}

func (h *Handler) inventory(w http.ResponseWriter, r *http.Request, s siteRequest) {
	w.Header().Set("Cache-Control", "no-store")
	if !emptyBody(w, r) {
		return
	}
	inv, err := h.sites.Inventory(r.Context(), s.domain)
	if err != nil {
		siteError(w, err)
		return
	}
	respond(w, http.StatusOK, inv)
}
