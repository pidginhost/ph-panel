package admin

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ListAuditLogs returns a paginated, filterable list of audit log entries.
// @Summary List audit logs
// @Tags Admin
// @Security BearerAuth
// @Produce json
// @Param page query int false "Page number" default(1)
// @Param per_page query int false "Items per page" default(25)
// @Param action query string false "Filter by action"
// @Param resource_type query string false "Filter by resource type"
// @Param user_id query string false "Filter by user ID"
// @Param since query string false "Filter logs after this time (RFC3339)"
// @Param until query string false "Filter logs before this time (RFC3339)"
// @Success 200 {object} httputil.JSONResponse
// @Router /admin/audit-logs [get]
func (h *Handler) ListAuditLogs(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	q := r.URL.Query()

	var filter repo.AuditFilter
	if v := q.Get("action"); v != "" {
		filter.Action = v
	}
	if v := q.Get("resource_type"); v != "" {
		filter.ResourceType = v
	}
	if v := q.Get("user_id"); v != "" {
		if uid, err := uuid.Parse(v); err == nil {
			filter.UserID = &uid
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

	logs, total, err := h.auditLogs.List(r.Context(), filter, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "audit_list_failed")
		return
	}

	httputil.RespondList(w, logs, pg.Page, pg.PerPage, total)
}
