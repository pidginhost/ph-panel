package reseller

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ListAuditLogs returns audit logs scoped to the reseller and their child users.
// Uses ParentOrSelf filter so the DB does the scoping via subquery.
func (h *Handler) ListAuditLogs(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellerID := mw.UserIDFromCtx(r.Context())

	q := r.URL.Query()
	filter := repo.AuditFilter{
		ParentOrSelf: &resellerID,
	}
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
