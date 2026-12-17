package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestSignWebhookPayload(t *testing.T) {
	got := SignWebhookPayload([]byte(`{"event_type":"domain.created"}`), "secret")
	want := "sha256=3b5b6aabae7b9e70e9203ab31b5bf361aa47aa36299739dea71b4ac94b5a9d99"
	if got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}

func TestPanelWebhookEventTypesIncludesWildcardAndSecurity(t *testing.T) {
	events := PanelWebhookEventTypes()
	seen := map[string]bool{}
	for _, eventType := range events {
		seen[eventType] = true
	}
	for _, want := range []string{"*", "backup.completed", "domain.mail_policy_changed", "security.finding_received"} {
		if !seen[want] {
			t.Fatalf("event %q not advertised in %v", want, events)
		}
	}
}

// The end of a static deploy reaches customer webhooks and names the
// deploy; it changes nothing on a node.
func TestStaticDeployWebhookEvents(t *testing.T) {
	advertised := map[string]bool{}
	for _, eventType := range PanelWebhookEventTypes() {
		advertised[eventType] = true
	}
	for eventType, name := range map[EventType]string{
		EventStaticSiteDeployed:     "static_site.deployed",
		EventStaticSiteDeployFailed: "static_site.deploy_failed",
	} {
		if string(eventType) != name || !advertised[name] {
			t.Errorf("event %q: named %q, advertised %v", name, eventType, advertised[name])
		}
		deploy := &models.StaticDeploy{
			ID: uuid.New(), TicketHash: []byte("secret-hash"), StagingID: "secret-slot", ClaimedBy: "secret-host",
			ErrorMessage: "secret-text", Note: "secret-note",
		}
		payload, err := webhookPayload(Event{
			Type: eventType, AccountID: uuid.New(), Domain: &models.Domain{ID: uuid.New()}, StaticDeploy: deploy,
		})
		if err != nil {
			t.Fatal(err)
		}
		if payload["resource_type"] != "static_deploy" || payload["resource_id"] != deploy.ID.String() {
			t.Errorf("%s names %v %v", name, payload["resource_type"], payload["resource_id"])
		}

		// The payload names the deploy; its state is read with a credential.
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(payload) != 6 || strings.Contains(string(body), "secret") {
			t.Errorf("%s payload carries more than the deploy's id: %s", name, body)
		}

		events := NewEventDispatcher()
		RegisterAgentPushHooks(events, &AgentPushHooks{})
		if n := len(events.handlers[eventType]); n != 0 {
			t.Errorf("%s has %d push hooks", name, n)
		}
		delivered := make(chan struct{}, 1)
		RegisterWebhookDispatcher(events, NewWebhookDispatcher(endpointSourceFunc(func() { delivered <- struct{}{} }), refusingDeliveries{}, nil, nil))
		events.Emit(t.Context(), Event{Type: eventType, StaticDeploy: deploy})
		select {
		case <-delivered:
		case <-time.After(5 * time.Second):
			t.Errorf("%s does not reach the webhook dispatcher", name)
		}
	}
}

// endpointSourceFunc reports that it was asked and has no endpoints.
type endpointSourceFunc func()

func (f endpointSourceFunc) ListEnabledForEvent(context.Context, string, uuid.UUID) ([]models.WebhookEndpoint, error) {
	f()
	return nil, nil
}

// refusingDeliveries is never reached: there is no endpoint to deliver to.
type refusingDeliveries struct{ WebhookDeliveryStore }
