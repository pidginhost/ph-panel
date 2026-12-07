package admin

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func (h *Handler) ListConnectionLogs(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	q := r.URL.Query()

	var filter repo.ConnectionLogFilter
	if v := q.Get("level"); v != "" {
		filter.Level = v
	}
	if v := q.Get("node_id"); v != "" {
		if uid, err := uuid.Parse(v); err == nil {
			filter.NodeID = &uid
		}
	}
	if v := q.Get("since"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			filter.Since = &t
		}
	}
	if v := q.Get("until"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			filter.Until = &t
		}
	}

	logs, total, err := h.connLogRepo.List(r.Context(), filter, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "connection_logs_failed")
		return
	}
	httputil.RespondList(w, logs, pg.Page, pg.PerPage, total)
}

func (h *Handler) GetConnectionLogStats(w http.ResponseWriter, r *http.Request) {
	total, success, warning, errors, err := h.connLogRepo.Stats(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "connection_logs_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]int{
		"total": total, "success": success, "warning": warning, "errors": errors,
	})
}
