package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// AlertEntry is the per-row shape returned by GET /fleet/alerts. Wraps
// models.Alert with explicit `state` and decoded `metadata` so the
// frontend doesn't need to derive either.
type AlertEntry struct {
	ID             string         `json:"id"`
	Rule           string         `json:"rule"`
	ScopeKey       string         `json:"scope_key"`
	NodeID         *string        `json:"node_id,omitempty"`
	Severity       string         `json:"severity"`
	State          string         `json:"state"`
	Message        string         `json:"message"`
	Metadata       map[string]any `json:"metadata"`
	FirstFiredAt   time.Time      `json:"first_fired_at"`
	LastFiredAt    time.Time      `json:"last_fired_at"`
	ResolvedAt     *time.Time     `json:"resolved_at,omitempty"`
	SilencedReason *string        `json:"silenced_reason,omitempty"`
	LastNotifiedAt *time.Time     `json:"last_notified_at,omitempty"`
	NotifyCount    int            `json:"notify_count"`
}

func toAlertEntry(a models.Alert) AlertEntry {
	var meta map[string]any
	if len(a.Metadata) > 0 {
		_ = json.Unmarshal(a.Metadata, &meta) //nolint:errcheck
	}
	out := AlertEntry{
		ID:             a.ID.String(),
		Rule:           a.Rule,
		ScopeKey:       a.ScopeKey,
		Severity:       a.Severity,
		State:          a.State(),
		Message:        a.Message,
		Metadata:       meta,
		FirstFiredAt:   a.FirstFiredAt,
		LastFiredAt:    a.LastFiredAt,
		ResolvedAt:     a.ResolvedAt,
		SilencedReason: a.SilencedReason,
		LastNotifiedAt: a.LastNotifiedAt,
		NotifyCount:    a.NotifyCount,
	}
	if a.NodeID != nil {
		s := a.NodeID.String()
		out.NodeID = &s
	}
	return out
}

// ListAlerts handles GET /api/admin/fleet/alerts.
func (h *Handler) ListAlerts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := repo.AlertFilter{
		Rule:     q.Get("rule"),
		Severity: q.Get("severity"),
		State:    q.Get("state"),
	}
	if raw := q.Get("node_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
			return
		}
		filter.NodeID = id
	}
	if raw := q.Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_since")
			return
		}
		filter.Since = t
	}
	if raw := q.Get("until"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_until")
			return
		}
		filter.Until = t
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		filter.Limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_offset")
			return
		}
		filter.Offset = n
	}

	rows, total, err := h.alerts.List(r.Context(), filter)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "alerts_list_failed")
		return
	}
	entries := make([]AlertEntry, 0, len(rows))
	for _, a := range rows {
		entries = append(entries, toAlertEntry(a))
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"alerts": entries,
		"total":  total,
		"limit":  clampLimit(filter.Limit),
		"offset": filter.Offset,
	})
}

type silenceRequest struct {
	Reason string `json:"reason"`
}

// SilenceAlert handles POST /api/admin/fleet/alerts/{id}/silence.
func (h *Handler) SilenceAlert(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	var req silenceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Reason == "" {
		httputil.RespondError(w, http.StatusBadRequest, "reason_required")
		return
	}

	if err := h.alerts.Silence(r.Context(), id, req.Reason, time.Now().UTC()); err != nil {
		if errors.Is(err, repo.ErrAlertNotOpen) {
			httputil.RespondError(w, http.StatusNotFound, "alert_not_open")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "silence_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "alert", id.String(), map[string]string{
		"action": "silence",
		"reason": req.Reason,
	})
	w.WriteHeader(http.StatusNoContent)
}

// AlertChannelEntry redacts the secret while still surfacing whether
// one is set, so the operator can distinguish "signed" from "unsigned"
// channels in the UI without leaking the secret itself.
type AlertChannelEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	URL         string `json:"url,omitempty"`
	SecretSet   bool   `json:"secret_set"`
	Format      string `json:"format"`
	Enabled     bool   `json:"enabled"`
	MinSeverity string `json:"min_severity"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type webhookConfig struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
	// Format is "" for the generic JSON payload or "slack".
	Format string `json:"format,omitempty"`
}

func toAlertChannelEntry(c models.AlertChannel) AlertChannelEntry {
	out := AlertChannelEntry{
		ID:          c.ID.String(),
		Name:        c.Name,
		Kind:        c.Kind,
		Enabled:     c.Enabled,
		MinSeverity: c.MinSeverity,
		CreatedAt:   c.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:   c.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if c.Kind == models.AlertChannelKindWebhook {
		var cfg webhookConfig
		if err := json.Unmarshal(c.Config, &cfg); err == nil {
			out.URL = cfg.URL
			out.SecretSet = cfg.Secret != ""
			out.Format = cfg.Format
		}
	}
	return out
}

// alertChannelURLError returns "invalid_url" for a channel URL the panel
// cannot post to, or "". The operator chooses alert receivers and they may be
// on a private network, so only a malformed URL is refused: not http(s), no
// host, an unusable port, or a host that is not a hostname or a canonical
// address.
func alertChannelURLError(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "invalid_url"
	}
	if err := netguard.CheckHost(parsed.Hostname(), true); err != nil {
		return "invalid_url"
	}
	// url.Parse checks that the port is numeric, but not that TCP can use it.
	if rawPort := parsed.Port(); rawPort != "" {
		port, err := strconv.ParseUint(rawPort, 10, 16)
		if err != nil || port == 0 {
			return "invalid_url"
		}
	}
	return ""
}

// ListAlertChannels handles GET /api/admin/fleet/alert-channels.
func (h *Handler) ListAlertChannels(w http.ResponseWriter, r *http.Request) {
	rows, err := h.alertChannels.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channels_list_failed")
		return
	}
	out := make([]AlertChannelEntry, 0, len(rows))
	for _, c := range rows {
		out = append(out, toAlertChannelEntry(c))
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

type createChannelRequest struct {
	Name        string        `json:"name"`
	Kind        string        `json:"kind"`
	Enabled     bool          `json:"enabled"`
	MinSeverity string        `json:"min_severity"`
	Config      webhookConfig `json:"config"`
}

// CreateAlertChannel handles POST /api/admin/fleet/alert-channels.
func (h *Handler) CreateAlertChannel(w http.ResponseWriter, r *http.Request) {
	var req createChannelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Name == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name_required")
		return
	}
	if req.Kind != models.AlertChannelKindWebhook {
		httputil.RespondError(w, http.StatusBadRequest, "unsupported_kind")
		return
	}
	if req.Config.URL == "" {
		httputil.RespondError(w, http.StatusBadRequest, "url_required")
		return
	}
	if code := alertChannelURLError(req.Config.URL); code != "" {
		httputil.RespondError(w, http.StatusBadRequest, code)
		return
	}
	if !alerts.ValidWebhookFormat(req.Config.Format) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_format")
		return
	}
	if req.MinSeverity == "" {
		req.MinSeverity = models.AlertSeverityWarn
	}
	if req.MinSeverity != models.AlertSeverityWarn && req.MinSeverity != models.AlertSeverityError {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_min_severity")
		return
	}
	// The "secret" field is the channel's HMAC signing secret. Marshaling
	// to JSON here is the encrypt-at-rest path (the bytes are immediately
	// encrypted by AlertChannelRepo.Create via crypto.Encrypt before they
	// touch storage). Plaintext only lives in process memory long enough
	// to seal it.
	cfgJSON, err := json.Marshal(req.Config) // #nosec G117 -- plaintext is encrypted before persistence; never logged or returned
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_config")
		return
	}
	c := &models.AlertChannel{
		Name: req.Name, Kind: req.Kind, Enabled: req.Enabled,
		MinSeverity: req.MinSeverity, Config: cfgJSON,
	}
	if err := h.alertChannels.Create(r.Context(), c); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channel_create_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "alert_channel", c.ID.String(), map[string]string{
		"name": req.Name, "kind": req.Kind,
	})
	httputil.RespondJSON(w, http.StatusCreated, toAlertChannelEntry(*c))
}

type updateChannelRequest struct {
	Name        string               `json:"name"`
	Enabled     bool                 `json:"enabled"`
	MinSeverity string               `json:"min_severity"`
	Config      *updateWebhookConfig `json:"config,omitempty"`
}

type updateWebhookConfig struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
	// Omission preserves the format; an explicit empty string selects JSON.
	Format *string `json:"format"`
}

// UpdateAlertChannel handles PATCH /api/admin/fleet/alert-channels/{id}.
func (h *Handler) UpdateAlertChannel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	var req updateChannelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Name == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name_required")
		return
	}
	if req.MinSeverity == "" {
		req.MinSeverity = models.AlertSeverityWarn
	}
	if req.MinSeverity != models.AlertSeverityWarn && req.MinSeverity != models.AlertSeverityError {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_min_severity")
		return
	}

	var configJSON json.RawMessage
	if req.Config != nil {
		if req.Config.URL == "" {
			httputil.RespondError(w, http.StatusBadRequest, "url_required")
			return
		}
		if code := alertChannelURLError(req.Config.URL); code != "" {
			httputil.RespondError(w, http.StatusBadRequest, code)
			return
		}
		if req.Config.Format != nil && !alerts.ValidWebhookFormat(*req.Config.Format) {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_format")
			return
		}
		// Omitted format and blank secret retain their stored values.
		existing, ferr := h.alertChannels.FindByID(r.Context(), id)
		if ferr != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "channel_lookup_failed")
			return
		}
		if existing == nil {
			httputil.RespondError(w, http.StatusNotFound, "channel_not_found")
			return
		}
		var merged webhookConfig
		if err := json.Unmarshal(existing.Config, &merged); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "channel_config_invalid")
			return
		}
		merged.URL = req.Config.URL
		if req.Config.Secret != "" {
			merged.Secret = req.Config.Secret
		}
		if req.Config.Format != nil {
			merged.Format = *req.Config.Format
		}
		// Same reasoning as the Create path above: the marshalled bytes
		// (including the secret) are encrypted before reaching storage.
		raw, merr := json.Marshal(merged) // #nosec G117 -- plaintext is encrypted before persistence; never logged or returned
		if merr != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_config")
			return
		}
		configJSON = raw
	}

	if err := h.alertChannels.Update(r.Context(), id, req.Name, req.MinSeverity, req.Enabled, configJSON); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channel_update_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "alert_channel", id.String(), map[string]string{
		"name": req.Name, "enabled": strconv.FormatBool(req.Enabled),
	})
	w.WriteHeader(http.StatusNoContent)
}

// DeleteAlertChannel handles DELETE /api/admin/fleet/alert-channels/{id}.
func (h *Handler) DeleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	if err := h.alertChannels.Delete(r.Context(), id); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channel_delete_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "alert_channel", id.String(), nil)
	w.WriteHeader(http.StatusNoContent)
}

// TestAlertChannel handles POST /api/admin/fleet/alert-channels/{id}/test.
// Synthesises a fake firing payload and dispatches it once. The result
// (HTTP status + error) is returned in the response body so the
// operator can debug delivery without watching the deliveries log.
func (h *Handler) TestAlertChannel(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	c, err := h.alertChannels.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channel_lookup_failed")
		return
	}
	if c == nil {
		httputil.RespondError(w, http.StatusNotFound, "channel_not_found")
		return
	}
	channel, err := alerts.BuildChannel(*c)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "channel_config_invalid")
		return
	}

	now := time.Now().UTC()
	payload := alerts.Payload{
		AlertID:      uuid.New().String(),
		Rule:         "test",
		Severity:     models.AlertSeverityWarn,
		State:        models.AlertStateFiring,
		ScopeKey:     "test:" + c.Name,
		Message:      "test alert from PH Panel — channel " + c.Name,
		FirstFiredAt: now,
		LastFiredAt:  now,
		Metadata:     map[string]any{"channel_name": c.Name, "test": true},
	}

	// Detach from the request context so a closed browser tab does not
	// abort an in-flight HTTP delivery.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result := channel.Deliver(ctx, payload)

	h.audit.Log(r, models.AuditUpdate, "alert_channel", id.String(), map[string]string{
		"action": "test", "status": result.Status,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"status":      result.Status,
		"http_status": result.HTTPStatus,
		"error":       result.Error,
	})
}

// ListAlertDeliveries handles GET /api/admin/fleet/alerts/{id}/deliveries
// — used by the per-alert detail panel in the UI.
func (h *Handler) ListAlertDeliveries(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	rows, err := h.alertDeliveries.ListByAlert(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "deliveries_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rows)
}
