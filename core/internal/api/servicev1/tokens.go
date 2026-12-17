package servicev1

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

type tokenView struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
	Token   string    `json:"token,omitempty"`
	URL     string    `json:"deploy_url,omitempty"`
}

func siteScope(d *models.Domain) string { return "sites:domain:" + d.ID.String() }

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request, s siteRequest) {
	var input struct {
		Name    string    `json:"name"`
		Expires time.Time `json:"expires_at"`
	}
	if !decode(w, r, &input) {
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		fail(w, 422, "invalid_name")
		return
	}
	if !input.Expires.After(time.Now()) {
		fail(w, 422, "invalid_expiry")
		return
	}
	origin := h.origin(w)
	if origin == "" {
		return
	}
	out := tokenView{Name: name, Expires: input.Expires, URL: origin + "/api/account/domains/" + s.domain.ID.String() + "/static-site/deploys"}
	if err := h.issueToken(r.Context(), s.domain, s.issuer(r), &out); err != nil {
		siteError(w, err)
		return
	}
	h.log(r, "service.token.create")
	respond(w, 201, out)
}

func (h *Handler) issueToken(ctx context.Context, d *models.Domain, issuer *staticsite.ServiceIssuer, out *tokenView) error {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer serviceaccess.Rollback(tx)
	if err = issuer.Lock(ctx, tx, d.AccountID); err != nil {
		return err
	}
	site, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
	if err != nil {
		return err
	}
	if site == nil {
		return staticsite.ErrDomainGone
	}
	a, err := repo.NewAccountRepo(tx).FindByIDForUpdate(ctx, d.AccountID)
	if err != nil {
		return err
	}
	if a == nil {
		return staticsite.ErrDomainGone
	}
	if a.EffectiveStatus() != models.StatusActive {
		return staticsite.ErrAccountSuspended
	}
	current, err := repo.NewDomainRepo(tx).FindByIDForUpdate(ctx, d.ID)
	if err != nil {
		return err
	}
	if current == nil || current.AccountID != a.ID || current.Status == models.DomainStatusDeleted {
		return staticsite.ErrDomainGone
	}
	raw, hash, err := auth.GenerateAPIToken()
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO api_tokens (user_id,name,token_hash,scopes,expires_at,service_credential_id)
 VALUES($1,$2,$3,ARRAY[$4]::text[],$5,$6) RETURNING id,created_at,expires_at`,
		a.UserID, out.Name, hash, siteScope(d), out.Expires, issuer.CredentialID).Scan(&out.ID, &out.Created, &out.Expires)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	out.Token = raw
	return nil
}

func (h *Handler) listTokens(w http.ResponseWriter, r *http.Request, s siteRequest) {
	rows, err := h.db.QueryContext(r.Context(), `SELECT t.id,t.name,t.created_at,t.expires_at FROM api_tokens t
 JOIN accounts a ON a.user_id=t.user_id
 WHERE a.id=$1 AND t.scopes=ARRAY[$2]::text[] AND t.service_credential_id IS NOT NULL ORDER BY t.created_at DESC`, s.account.ID, siteScope(s.domain))
	if err != nil {
		siteError(w, err)
		return
	}
	defer rows.Close() //nolint:errcheck
	out := []tokenView{}
	for rows.Next() {
		var row tokenView
		if err = rows.Scan(&row.ID, &row.Name, &row.Created, &row.Expires); err != nil {
			siteError(w, err)
			return
		}
		out = append(out, row)
	}
	if err = rows.Err(); err != nil {
		siteError(w, err)
		return
	}
	respond(w, 200, out)
}

func (h *Handler) deleteToken(w http.ResponseWriter, r *http.Request, s siteRequest) {
	if !emptyBody(w, r) {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, 404, "token_not_found")
		return
	}
	result, err := h.db.ExecContext(r.Context(), `DELETE FROM api_tokens t USING accounts a WHERE t.id=$1
 AND t.user_id=a.user_id AND a.id=$2 AND t.scopes=ARRAY[$3]::text[] AND t.service_credential_id IS NOT NULL`, id, s.account.ID, siteScope(s.domain))
	if err != nil {
		siteError(w, err)
		return
	}
	count, err := result.RowsAffected()
	if err != nil {
		siteError(w, err)
		return
	}
	if count == 0 {
		fail(w, 404, "token_not_found")
		return
	}
	h.log(r, "service.token.delete")
	respond(w, 204, nil)
}
