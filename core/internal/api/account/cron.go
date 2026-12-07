package account

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// cronShortcuts: @-form schedules accepted verbatim.
var cronShortcuts = map[string]bool{
	"@reboot":   true,
	"@yearly":   true,
	"@annually": true,
	"@monthly":  true,
	"@weekly":   true,
	"@daily":    true,
	"@midnight": true,
	"@hourly":   true,
}

// cronFieldRE accepts digits, ranges, step, comma lists, names, *.
// crontab(1) does the strict lint at install time.
var cronFieldRE = regexp.MustCompile(`^[0-9*/,\-A-Za-z]+$`)

const maxCronCommandLen = 4096

// containsCronLineBreak rejects \n \r \x00 that would split a row.
func containsCronLineBreak(s string) bool {
	return strings.ContainsAny(s, "\n\r\x00")
}

// validateCronSchedule returns "" or an error tag.
func validateCronSchedule(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "schedule_required"
	}
	if cronShortcuts[s] {
		return ""
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return "invalid_cron_field_count"
	}
	for _, f := range fields {
		if !cronFieldRE.MatchString(f) {
			return "invalid_cron_field"
		}
	}
	return ""
}

func (h *Handler) ListCronJobs(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	jobs, err := h.cronJobs.ListByAccount(r.Context(), accountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cron_list_failed")
		return
	}
	if jobs == nil {
		jobs = []models.CronJob{}
	}
	httputil.RespondJSON(w, http.StatusOK, jobs)
}

type cronJobInput struct {
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Comment  string `json:"comment"`
	Enabled  *bool  `json:"enabled,omitempty"`
}

func (h *Handler) CreateCronJob(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	var req cronJobInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if errMsg := validateCronSchedule(req.Schedule); errMsg != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errMsg)
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "command_required")
		return
	}
	if len(req.Command) > maxCronCommandLen {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "command_too_long")
		return
	}
	if containsCronLineBreak(req.Command) || containsCronLineBreak(req.Comment) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_control_chars")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	job := &models.CronJob{
		AccountID: accountID,
		Schedule:  strings.TrimSpace(req.Schedule),
		Command:   strings.TrimSpace(req.Command),
		Comment:   strings.TrimSpace(req.Comment),
		Enabled:   enabled,
	}
	if err := h.cronJobs.Create(r.Context(), job); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cron_create_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "cron_job", job.ID.String(),
		map[string]string{"schedule": job.Schedule, "enabled": boolStr(enabled)})
	h.events.Emit(r.Context(), service.Event{
		Type:      service.EventCronJobCreated,
		AccountID: accountID,
		CronJob:   job,
	})
	httputil.RespondJSON(w, http.StatusCreated, job)
}

func (h *Handler) UpdateCronJob(w http.ResponseWriter, r *http.Request) {
	jobID, err := uuid.Parse(chi.URLParam(r, "jobID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_job_id")
		return
	}
	job, err := h.cronJobs.FindByID(r.Context(), jobID)
	if err != nil || job == nil {
		httputil.RespondError(w, http.StatusNotFound, "cron_job_not_found")
		return
	}
	if job.AccountID != mw.AccountIDFromCtx(r.Context()) {
		httputil.RespondError(w, http.StatusNotFound, "cron_job_not_found")
		return
	}
	var req cronJobInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if errMsg := validateCronSchedule(req.Schedule); errMsg != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errMsg)
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "command_required")
		return
	}
	if len(req.Command) > maxCronCommandLen {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "command_too_long")
		return
	}
	if containsCronLineBreak(req.Command) || containsCronLineBreak(req.Comment) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_control_chars")
		return
	}
	job.Schedule = strings.TrimSpace(req.Schedule)
	job.Command = strings.TrimSpace(req.Command)
	job.Comment = strings.TrimSpace(req.Comment)
	if req.Enabled != nil {
		job.Enabled = *req.Enabled
	}
	if err := h.cronJobs.Update(r.Context(), job); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cron_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "cron_job", job.ID.String(),
		map[string]string{"schedule": job.Schedule, "enabled": boolStr(job.Enabled)})
	h.events.Emit(r.Context(), service.Event{
		Type:      service.EventCronJobUpdated,
		AccountID: job.AccountID,
		CronJob:   job,
	})
	httputil.RespondJSON(w, http.StatusOK, job)
}

func (h *Handler) DeleteCronJob(w http.ResponseWriter, r *http.Request) {
	jobID, err := uuid.Parse(chi.URLParam(r, "jobID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_job_id")
		return
	}
	job, err := h.cronJobs.FindByID(r.Context(), jobID)
	if err != nil || job == nil {
		httputil.RespondError(w, http.StatusNotFound, "cron_job_not_found")
		return
	}
	if job.AccountID != mw.AccountIDFromCtx(r.Context()) {
		httputil.RespondError(w, http.StatusNotFound, "cron_job_not_found")
		return
	}
	if err := h.cronJobs.Delete(r.Context(), jobID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cron_delete_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "cron_job", jobID.String(), nil)
	h.events.Emit(r.Context(), service.Event{
		Type:      service.EventCronJobDeleted,
		AccountID: job.AccountID,
		CronJob:   job,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
