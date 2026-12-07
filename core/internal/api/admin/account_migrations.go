package admin

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type accountMigrationRow struct {
	models.AccountMigration
	Username       string `json:"username,omitempty"`
	MainDomain     string `json:"main_domain,omitempty"`
	SourceNodeName string `json:"source_node_name,omitempty"`
	DestNodeName   string `json:"dest_node_name,omitempty"`
}

func (h *Handler) ListAccountMigrations(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	migrations := repo.NewAccountMigrationRepo(h.db)

	var (
		rows  []models.AccountMigration
		total int
		err   error
	)
	if raw := r.URL.Query().Get("account_id"); raw != "" {
		accountID, parseErr := uuid.Parse(raw)
		if parseErr != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
			return
		}
		rows, total, err = migrations.ListByAccount(r.Context(), accountID, pg.PerPage, pg.Offset)
	} else {
		rows, total, err = migrations.List(r.Context(), pg.PerPage, pg.Offset)
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_migrations_list_failed")
		return
	}
	httputil.RespondList(w, h.enrichAccountMigrations(r, rows), pg.Page, pg.PerPage, total)
}

func (h *Handler) ListAccountMigrationsForAccount(w http.ResponseWriter, r *http.Request) {
	accountID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	pg := httputil.ParsePagination(r)
	rows, total, err := repo.NewAccountMigrationRepo(h.db).ListByAccount(r.Context(), accountID, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "account_migrations_list_failed")
		return
	}
	httputil.RespondList(w, h.enrichAccountMigrations(r, rows), pg.Page, pg.PerPage, total)
}

func (h *Handler) enrichAccountMigrations(r *http.Request, rows []models.AccountMigration) []accountMigrationRow {
	out := make([]accountMigrationRow, 0, len(rows))
	for _, row := range rows {
		item := accountMigrationRow{AccountMigration: row}
		if acct, _ := h.accounts.FindByID(r.Context(), row.AccountID); acct != nil {
			item.MainDomain = acct.MainDomain
			if user, _ := h.users.FindByID(r.Context(), acct.UserID); user != nil {
				item.Username = user.Username
			}
		}
		if node, _ := h.nodes.FindByID(r.Context(), row.SourceNodeID); node != nil {
			item.SourceNodeName = node.Name
		}
		if node, _ := h.nodes.FindByID(r.Context(), row.DestNodeID); node != nil {
			item.DestNodeName = node.Name
		}
		out = append(out, item)
	}
	return out
}
