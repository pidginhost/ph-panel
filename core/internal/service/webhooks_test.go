package service

import "testing"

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
