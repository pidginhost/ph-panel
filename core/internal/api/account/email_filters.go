package account

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const maxMailboxFilters = 25

func (h *Handler) UpdateEmailAccountFilters(w http.ResponseWriter, r *http.Request) {
	email, ok := h.accountEmailFromParam(w, r)
	if !ok {
		return
	}

	var req struct {
		Filters *[]models.EmailFilter `json:"filters"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Filters == nil {
		httputil.RespondError(w, http.StatusBadRequest, "filters_required")
		return
	}
	filters, errCode := normalizeEmailFilters(*req.Filters)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	if err := h.emails.UpdateFilters(r.Context(), email.ID, filters); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_filters_update_failed")
		return
	}

	email.Filters = filters
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: email.AccountID, Email: email,
	})
	h.audit.Log(r, models.AuditUpdate, "email_account", email.ID.String(), map[string]string{
		"field": "filters",
		"count": strconv.Itoa(len(filters)),
	})
	httputil.RespondJSON(w, http.StatusOK, email)
}

func normalizeEmailFilters(filters []models.EmailFilter) ([]models.EmailFilter, string) {
	if len(filters) > maxMailboxFilters {
		return nil, "email_filters_too_many"
	}
	out := make([]models.EmailFilter, 0, len(filters))
	for i, filter := range filters {
		normalized, errCode := normalizeEmailFilter(filter, i+1)
		if errCode != "" {
			return nil, errCode
		}
		out = append(out, normalized)
	}
	return out, ""
}

func normalizeEmailFilter(filter models.EmailFilter, index int) (models.EmailFilter, string) {
	filter.ID = strings.TrimSpace(filter.ID)
	if filter.ID == "" {
		filter.ID = uuid.NewString()
	}
	filter.Name = strings.TrimSpace(filter.Name)
	if filter.Name == "" {
		filter.Name = fmt.Sprintf("Filter %d", index)
	}
	filter.Field = strings.ToLower(strings.TrimSpace(filter.Field))
	filter.Operator = strings.ToLower(strings.TrimSpace(filter.Operator))
	filter.Value = strings.TrimSpace(filter.Value)
	filter.Action = strings.ToLower(strings.TrimSpace(filter.Action))
	filter.Destination = strings.TrimSpace(filter.Destination)

	if len(filter.Name) > 80 || containsLineBreak(filter.Name) {
		return filter, "email_filter_name_invalid"
	}
	switch filter.Field {
	case "from", "to", "cc", "subject", "body":
	default:
		return filter, "email_filter_field_invalid"
	}
	switch filter.Operator {
	case "contains", "is":
	default:
		return filter, "email_filter_operator_invalid"
	}
	if filter.Value == "" || len(filter.Value) > 255 || containsLineBreak(filter.Value) {
		return filter, "email_filter_value_invalid"
	}
	switch filter.Action {
	case "keep", "discard":
		filter.Destination = ""
	case "redirect":
		if filter.Destination == "" || len(filter.Destination) > 255 || containsLineBreak(filter.Destination) {
			return filter, "email_filter_destination_invalid"
		}
		if _, err := mail.ParseAddress(filter.Destination); err != nil {
			return filter, "email_filter_destination_invalid"
		}
	case "fileinto":
		if filter.Destination == "" || len(filter.Destination) > 255 || containsLineBreak(filter.Destination) {
			return filter, "email_filter_destination_invalid"
		}
	default:
		return filter, "email_filter_action_invalid"
	}
	return filter, ""
}

func containsLineBreak(value string) bool {
	return strings.ContainsAny(value, "\r\n")
}
