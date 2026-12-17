package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

var panelWebhookEvents = []EventType{
	EventAccountCreated,
	EventAccountUpdated,
	EventTenantStatusChanged,
	EventTenantDeleted,
	EventDomainCreated,
	EventDomainUpdated,
	EventDomainDeleted,
	EventDomainDnsChanged,
	EventDomainSSLChanged,
	EventDomainMailPolicyChanged,
	EventSubdomainCreated,
	EventSubdomainDeleted,
	EventEmailCreated,
	EventEmailUpdated,
	EventEmailDeleted,
	EventEmailForwarderCreated,
	EventEmailForwarderUpdated,
	EventEmailForwarderDeleted,
	EventDatabaseCreated,
	EventDatabaseUpdated,
	EventDatabaseDeleted,
	EventDatabaseUserCreated,
	EventDatabaseUserUpdated,
	EventDatabaseUserDeleted,
	EventCronJobCreated,
	EventCronJobUpdated,
	EventCronJobDeleted,
	EventBackupCompleted,
	EventBackupFailed,
	EventBackupRestored,
	EventSecurityFinding,
	EventStaticSiteDeployed,
	EventStaticSiteDeployFailed,
}

// WebhookEndpointSource lists the endpoints an event fans out to.
// *repo.WebhookEndpointRepo satisfies it.
type WebhookEndpointSource interface {
	ListEnabledForEvent(ctx context.Context, eventType string, accountID uuid.UUID) ([]models.WebhookEndpoint, error)
}

// WebhookDeliveryStore records delivery attempts. *repo.WebhookDeliveryRepo
// satisfies it.
type WebhookDeliveryStore interface {
	Insert(ctx context.Context, d *models.WebhookDelivery) error
	MarkResult(ctx context.Context, id uuid.UUID, status string, attempts int, httpStatus *int, errText string) error
}

// webhookRequestTimeout bounds one delivery attempt, connect to last byte.
const webhookRequestTimeout = 5 * time.Second

// WebhookPorts are the only destination ports an event webhook connects to.
// On any other port a tenant could aim the panel at a service that is not a
// web receiver and read its state back from the delivery log.
var WebhookPorts = []uint16{80, 443}

// Delivery errors a tenant reads back, besides the netguard reasons and
// "HTTP <status>". Nothing else about a failed delivery is stored.
const (
	webhookReasonInvalidURL = "invalid url"
	webhookReasonQueueFull  = "delivery queue full"
)

type WebhookDispatcher struct {
	endpoints  WebhookEndpointSource
	deliveries WebhookDeliveryStore
	client     *http.Client
	logger     *slog.Logger
	spawn      func(func())
	scheduler  *webhookScheduler
}

// NewWebhookDispatcher delivers through a guard that refuses deny's addresses
// on top of the address-class and port rules. Production passes
// FleetAddresses.Deny, so a webhook cannot reach the panel host or a node.
func NewWebhookDispatcher(endpoints WebhookEndpointSource, deliveries WebhookDeliveryStore, deny netguard.DenyFunc, logger *slog.Logger) *WebhookDispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	d := &WebhookDispatcher{
		endpoints:  endpoints,
		deliveries: deliveries,
		client:     newWebhookHTTPClient(netguard.New(netguard.Options{Deny: deny})),
		logger:     logger,
		spawn: func(fn func()) {
			go fn()
		},
	}
	// Read through d so WithSpawn after construction still applies.
	d.scheduler = newWebhookScheduler(func(fn func()) { d.spawn(fn) })
	return d
}

// newWebhookHTTPClient is the delivery policy for event webhooks. A tenant
// chooses the URL, so the panel host never reaches a private address on its
// behalf: allowPrivate is false, and there is deliberately no switch. Only
// WebhookPorts are dialed. Tests pass a guard with a stubbed resolver to run
// this same policy.
func newWebhookHTTPClient(guard *netguard.Guard) *http.Client {
	return guard.HTTPClient(webhookRequestTimeout, false, WebhookPorts...)
}

func (d *WebhookDispatcher) WithClient(client *http.Client) *WebhookDispatcher {
	if client != nil {
		d.client = client
	}
	return d
}

func (d *WebhookDispatcher) WithSpawn(spawn func(func())) *WebhookDispatcher {
	if spawn != nil {
		d.spawn = spawn
	}
	return d
}

func RegisterWebhookDispatcher(events *EventDispatcher, dispatcher *WebhookDispatcher) {
	for _, eventType := range panelWebhookEvents {
		events.On(eventType, dispatcher.Handle)
	}
}

func PanelWebhookEventTypes() []string {
	out := make([]string, 0, len(panelWebhookEvents)+1)
	out = append(out, "*")
	for _, eventType := range panelWebhookEvents {
		out = append(out, string(eventType))
	}
	return out
}

func (d *WebhookDispatcher) Handle(ctx context.Context, e Event) {
	if d == nil || d.endpoints == nil || d.deliveries == nil || e.Replay {
		return
	}
	endpoints, err := d.endpoints.ListEnabledForEvent(ctx, string(e.Type), e.AccountID)
	if err != nil {
		d.logger.Warn("webhooks: list endpoints failed", "event", e.Type, "error", err)
		return
	}
	if len(endpoints) == 0 {
		return
	}
	payload, err := webhookPayload(e)
	if err != nil {
		d.logger.Warn("webhooks: build payload failed", "event", e.Type, "error", err)
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		d.logger.Warn("webhooks: marshal payload failed", "event", e.Type, "error", err)
		return
	}
	for _, endpoint := range endpoints {
		accepted := d.scheduler.submit(e.AccountID, func() {
			d.deliver(context.Background(), endpoint, payload, body)
		})
		if !accepted {
			d.recordRefused(ctx, endpoint, payload, body)
		}
	}
}

// recordRefused writes the delivery the scheduler would not queue, so the
// tenant sees why an event never arrived instead of a silent gap.
func (d *WebhookDispatcher) recordRefused(ctx context.Context, endpoint models.WebhookEndpoint, payload map[string]any, body []byte) {
	row := newWebhookDeliveryRow(endpoint, payload, body)
	row.Status = "failed"
	row.Error = webhookReasonQueueFull
	if err := d.deliveries.Insert(ctx, row); err != nil {
		d.logger.Warn("webhooks: record refused delivery failed", "endpoint", endpoint.ID, "error", err)
	}
}

func newWebhookDeliveryRow(endpoint models.WebhookEndpoint, payload map[string]any, body []byte) *models.WebhookDelivery {
	scopeID, _ := payload["account_id"].(string)
	var scope *uuid.UUID
	if id, err := uuid.Parse(scopeID); err == nil && id != uuid.Nil {
		scope = &id
	}
	return &models.WebhookDelivery{
		EndpointID:     endpoint.ID,
		EventType:      fmt.Sprint(payload["event_type"]),
		ScopeAccountID: scope,
		Payload:        json.RawMessage(append([]byte(nil), body...)),
		Status:         "pending",
	}
}

func (d *WebhookDispatcher) deliver(ctx context.Context, endpoint models.WebhookEndpoint, payload map[string]any, body []byte) {
	row := newWebhookDeliveryRow(endpoint, payload, body)
	if err := d.deliveries.Insert(ctx, row); err != nil {
		d.logger.Warn("webhooks: insert delivery failed", "endpoint", endpoint.ID, "error", err)
		return
	}

	status, attempts, httpStatus, errText := d.postWithRetry(ctx, endpoint, row.ID, row.EventType, body)
	if err := d.deliveries.MarkResult(ctx, row.ID, status, attempts, httpStatus, errText); err != nil {
		d.logger.Warn("webhooks: update delivery failed", "delivery", row.ID, "error", err)
	}
}

func (d *WebhookDispatcher) postWithRetry(ctx context.Context, endpoint models.WebhookEndpoint, deliveryID uuid.UUID, eventType string, body []byte) (string, int, *int, string) {
	var (
		lastStatus *int
		lastErr    string
	)
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "dead", attempt - 1, lastStatus, netguard.FailureReason(ctx.Err())
			case <-time.After(time.Duration(attempt-1) * time.Second):
			}
		}
		httpStatus, retry, errText := d.postOnce(ctx, endpoint, deliveryID, eventType, body)
		lastStatus = httpStatus
		lastErr = errText
		if errText == "" {
			return "sent", attempt, httpStatus, ""
		}
		if !retry {
			return "failed", attempt, httpStatus, errText
		}
	}
	return "dead", 3, lastStatus, lastErr
}

func (d *WebhookDispatcher) postOnce(ctx context.Context, endpoint models.WebhookEndpoint, deliveryID uuid.UUID, eventType string, body []byte) (*int, bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.URL, bytes.NewReader(body))
	if err != nil {
		return nil, false, webhookReasonInvalidURL
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "phpanel-webhooks/1")
	req.Header.Set("X-PHPanel-Event", eventType)
	req.Header.Set("X-PHPanel-Delivery", deliveryID.String())
	if endpoint.Secret != "" {
		req.Header.Set("X-PHPanel-Signature", SignWebhookPayload(body, endpoint.Secret))
	}
	resp, err := d.client.Do(req)
	if err != nil {
		// The raw error names the resolved address and can quote the
		// target's reply, so it goes to the operator's debug log only; the
		// tenant gets the fixed reason.
		d.logger.Debug("webhooks: delivery attempt failed", "endpoint", endpoint.ID, "delivery", deliveryID, "error", err)
		// A blocked address or port is the policy's answer, not a transient
		// fault.
		retry := !errors.Is(err, netguard.ErrBlockedAddress) && !errors.Is(err, netguard.ErrBlockedPort)
		return nil, retry, netguard.FailureReason(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	status := resp.StatusCode
	if status >= 200 && status < 300 {
		return &status, false, ""
	}
	retry := status == http.StatusTooManyRequests || status >= 500
	return &status, retry, fmt.Sprintf("HTTP %d", status)
}

func SignWebhookPayload(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func webhookPayload(e Event) (map[string]any, error) {
	resourceType, resourceID := eventResource(e)
	return map[string]any{
		"id":            uuid.NewString(),
		"event_type":    string(e.Type),
		"account_id":    e.AccountID.String(),
		"resource_type": resourceType,
		"resource_id":   resourceID,
		"occurred_at":   time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func eventResource(e Event) (string, string) {
	switch {
	case e.StaticDeploy != nil:
		return "static_deploy", e.StaticDeploy.ID.String()
	case e.Domain != nil:
		return "domain", e.Domain.ID.String()
	case e.Subdomain != nil:
		return "subdomain", e.Subdomain.ID.String()
	case e.Email != nil:
		return "email_account", e.Email.ID.String()
	case e.Forwarder != nil:
		return "email_forwarder", e.Forwarder.ID.String()
	case e.Database != nil:
		return "database", e.Database.ID.String()
	case e.DatabaseUser != nil:
		return "database_user", e.DatabaseUser.ID.String()
	case e.CronJob != nil:
		return "cron_job", e.CronJob.ID.String()
	case e.Account != nil:
		return "account", e.Account.ID.String()
	case e.User != nil:
		return "user", e.User.ID.String()
	default:
		return "account", e.AccountID.String()
	}
}
