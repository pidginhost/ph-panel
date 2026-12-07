package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

func (h *Handler) ListOperationalReports(w http.ResponseWriter, r *http.Request) {
	days := 14
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_days")
			return
		}
		days = n
	}
	if days > 90 {
		days = 90
	}
	now := time.Now()
	if err := h.reports.GenerateRecent(r.Context(), days, now); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "operational_report_generate_failed")
		return
	}
	reports, err := h.reports.ListRecent(r.Context(), days, now)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "operational_reports_list_failed")
		return
	}
	if reports == nil {
		reports = []models.OperationalReport{}
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"reports": reports,
		"days":    days,
	})
}
