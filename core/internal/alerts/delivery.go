package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// Payload is the JSON shape every channel receives. Frozen for v1 —
// downstream consumers (Slack, PagerDuty, custom forwarders) depend on
// the exact field names. Changing this requires either a v2 endpoint
// or a config-time payload-version selector.
type Payload struct {
	AlertID      string         `json:"alert_id"`
	Rule         string         `json:"rule"`
	Severity     string         `json:"severity"`
	State        string         `json:"state"`
	NodeID       string         `json:"node_id,omitempty"`
	ScopeKey     string         `json:"scope_key"`
	Message      string         `json:"message"`
	FirstFiredAt time.Time      `json:"first_fired_at"`
	LastFiredAt  time.Time      `json:"last_fired_at"`
	ResolvedAt   *time.Time     `json:"resolved_at,omitempty"`
	Metadata     map[string]any `json:"metadata"`
	PanelURL     string         `json:"panel_url,omitempty"`
}

// BuildPayload assembles the delivery payload for an alert. publicURL
// is the optional PHPANEL_PUBLIC_URL — empty leaves the panel_url field
// unset so consumers fall back to alert_id.
func BuildPayload(a *models.Alert, state, publicURL string) (Payload, error) {
	if a == nil {
		return Payload{}, errors.New("alerts: nil alert")
	}
	var meta map[string]any
	if len(a.Metadata) > 0 {
		if err := json.Unmarshal(a.Metadata, &meta); err != nil {
			return Payload{}, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}
	p := Payload{
		AlertID:      a.ID.String(),
		Rule:         a.Rule,
		Severity:     a.Severity,
		State:        state,
		ScopeKey:     a.ScopeKey,
		Message:      a.Message,
		FirstFiredAt: a.FirstFiredAt,
		LastFiredAt:  a.LastFiredAt,
		ResolvedAt:   a.ResolvedAt,
		Metadata:     meta,
	}
	if a.NodeID != nil {
		p.NodeID = a.NodeID.String()
	}
	if publicURL != "" {
		p.PanelURL = publicURL + "/fleet/alerts/" + a.ID.String()
	}
	return p, nil
}

// Channel is one delivery target. Implementations are stateless from
// the notifier's perspective — they receive a payload and report
// success / failure.
type Channel interface {
	ID() uuid.UUID
	MinSeverity() string
	Deliver(ctx context.Context, payload Payload) DeliveryResult
}

// DeliveryResult is the per-attempt outcome the notifier records in
// alert_deliveries. Status is "sent" on success and "failed" on every
// non-2xx outcome (including transport errors).
type DeliveryResult struct {
	Status     string // "sent" | "failed"
	HTTPStatus *int
	Error      string
}

// WebhookFormatSlack makes a webhook channel post a Slack incoming-webhook
// message instead of the generic Payload. An empty format is the generic
// payload.
const WebhookFormatSlack = "slack"

// ValidWebhookFormat reports whether format names a supported body.
func ValidWebhookFormat(format string) bool {
	return format == "" || format == WebhookFormatSlack
}

// WebhookChannel posts the payload to URL with optional HMAC signing.
// Retries 5xx and transport errors twice with exponential backoff;
// 3xx and 4xx responses and a refused address are NOT retried because
// they signal a misconfiguration no amount of retrying will fix.
type WebhookChannel struct {
	id          uuid.UUID
	minSeverity string
	URL         string
	Secret      string
	Client      *http.Client
	// Format selects the request body: "" for the generic Payload JSON,
	// WebhookFormatSlack for a Slack message.
	Format string
}

// NewWebhookClient is the delivery policy for alert channels. The operator
// chose the URL and is inside the trust boundary, and receivers are often on
// the operator's own network (an internal Alertmanager, ntfy, or chat
// server), so the client may reach any address class: it uses netguard's
// allowPrivate mode. The rest of the policy is the tenant webhook's: no
// environment proxy, no redirects, and only fixed failure reasons recorded.
// Tests pass a guard with a stubbed resolver to run this same policy.
func NewWebhookClient(guard *netguard.Guard) *http.Client {
	return guard.HTTPClient(5*time.Second, true)
}

// webhookClient is the default for every channel. One shared client keeps
// connection reuse across channel rebuilds, which happen on every notifier
// tick.
var webhookClient = NewWebhookClient(netguard.New(netguard.Options{}))

// NewWebhookChannel constructs a channel with sane defaults: 5s
// per-request timeout, 2 retries, 1s/3s backoff. Tests pass a custom
// http.Client to point at httptest.Server.
func NewWebhookChannel(id uuid.UUID, minSeverity, url, secret string, client *http.Client) *WebhookChannel {
	if client == nil {
		client = webhookClient
	}
	return &WebhookChannel{
		id: id, minSeverity: minSeverity, URL: url, Secret: secret, Client: client,
	}
}

func (c *WebhookChannel) ID() uuid.UUID       { return c.id }
func (c *WebhookChannel) MinSeverity() string { return c.minSeverity }

func (c *WebhookChannel) Deliver(ctx context.Context, payload Payload) DeliveryResult {
	var body []byte
	var err error
	if c.Format == WebhookFormatSlack {
		body, err = json.Marshal(map[string]string{"text": slackText(payload)})
	} else {
		body, err = json.Marshal(payload)
	}
	if err != nil {
		return DeliveryResult{Status: "failed", Error: "marshal payload: " + err.Error()}
	}

	const maxAttempts = 3
	backoff := []time.Duration{1 * time.Second, 3 * time.Second}

	var last DeliveryResult
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			// attempt is in [1, maxAttempts-1] = [1, 2] inside this branch,
			// so attempt-1 is always a valid index into backoff (len 2).
			select {
			case <-ctx.Done():
				return DeliveryResult{Status: "failed", Error: "context cancelled during backoff"}
			case <-time.After(backoff[attempt-1]): // #nosec G602 -- guarded by `if attempt > 0` and the loop bound
			}
		}
		var retry bool
		last, retry = c.attempt(ctx, body)
		if last.Status == "sent" || !retry {
			return last
		}
	}
	return last
}

// slackEscaper escapes the three characters Slack's message text treats
// as markup.
var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// slackText renders p as one Slack message line, with the panel link on a
// second line when PHPANEL_PUBLIC_URL is set.
func slackText(p Payload) string {
	text := slackEscaper.Replace(fmt.Sprintf("%s %s %s: %s", strings.ToUpper(p.State), p.Severity, p.Rule, p.Message))
	if p.PanelURL != "" {
		text += "\n" + slackEscaper.Replace(p.PanelURL)
	}
	return text
}

// attempt makes one request and reports whether a failure is worth retrying.
// The Error it records is a fixed reason, never the client's error text: the
// raw error names the resolved address and can quote the target's reply.
func (c *WebhookChannel) attempt(ctx context.Context, body []byte) (DeliveryResult, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return DeliveryResult{Status: "failed", Error: "invalid url"}, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "phpanel-alerts/1.0")
	if c.Secret != "" {
		mac := hmac.New(sha256.New, []byte(c.Secret))
		mac.Write(body)
		req.Header.Set("X-PHPanel-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	resp, err := c.Client.Do(req)
	if err != nil {
		slog.Debug("alerts: webhook attempt failed", "channel_id", c.id, "error", err)
		return DeliveryResult{Status: "failed", Error: netguard.FailureReason(err)},
			!errors.Is(err, netguard.ErrBlockedAddress)
	}
	defer resp.Body.Close() //nolint:errcheck
	// Drain body so the connection can be reused — also bounded so a
	// hostile target sending an unbounded stream cannot exhaust memory.
	_, _ = io.CopyN(io.Discard, resp.Body, 1<<14)

	status := resp.StatusCode
	if status >= 200 && status < 300 {
		return DeliveryResult{Status: "sent", HTTPStatus: &status}, false
	}
	// 3xx (the client does not follow redirects) and 4xx are terminal.
	return DeliveryResult{
		Status:     "failed",
		HTTPStatus: &status,
		Error:      fmt.Sprintf("non-2xx response: %d", status),
	}, status >= 500
}
