package admin

import (
	"encoding/json"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// A node created through the admin API with only an ip_address used to
// land with an empty agent_url, and bootstrap then refused it with
// "agent_url is empty" — after the operator had already run the
// installer on the target host. The cloud provisioner derives the same
// value from the IP it just allocated, so the manual path should too.
func TestDefaultAgentURL(t *testing.T) {
	tests := []struct {
		name     string
		explicit string
		ip       string
		want     string
	}{
		{"derived from ipv4", "", "192.0.2.10", "https://192.0.2.10:9090"},
		{"explicit value wins", "https://node.example.net:9443", "192.0.2.10", "https://node.example.net:9443"},
		{"explicit value wins with no ip", "https://node.example.net:9443", "", "https://node.example.net:9443"},
		{"surrounding space is trimmed", "  ", "192.0.2.10", "https://192.0.2.10:9090"},
		{"blank explicit value cannot clear reachable node", "", "192.0.2.10", "https://192.0.2.10:9090"},

		// Nothing to derive from: leave it empty rather than invent a
		// URL that would fail later in a more confusing place.
		{"no ip and no explicit value", "", "", ""},
		{"blank ip", "", "   ", ""},

		// IPv6 needs brackets or the port parse breaks.
		{"ipv6 is bracketed", "", "2001:db8::1", "https://[2001:db8::1]:9090"},
		{"ipv6 already bracketed", "", "[2001:db8::1]", "https://[2001:db8::1]:9090"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultAgentURL(tc.explicit, tc.ip); got != tc.want {
				t.Fatalf("defaultAgentURL(%q, %q) = %q, want %q",
					tc.explicit, tc.ip, got, tc.want)
			}
		})
	}
}

func TestUpdatedAgentURLPreservesExplicitClear(t *testing.T) {
	blank := ""
	explicit := "  https://node.example.net:9443  "
	tests := []struct {
		name      string
		node      models.Node
		requested *string
		want      string
	}{
		{"omitted value derives from stored ip for legacy empty node", models.Node{IPAddress: "192.0.2.10"}, nil, "https://192.0.2.10:9090"},
		{"omitted value preserves current override", models.Node{IPAddress: "192.0.2.10", AgentURL: "https://override.example:9443"}, nil, "https://override.example:9443"},
		{"explicit blank clears reachable node", models.Node{IPAddress: "192.0.2.10", AgentURL: "https://192.0.2.10:9090"}, &blank, ""},
		{"explicit override wins", models.Node{IPAddress: "192.0.2.10", AgentURL: "https://192.0.2.10:9090"}, &explicit, "https://node.example.net:9443"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := updatedAgentURL(&tc.node, tc.requested); got != tc.want {
				t.Fatalf("updatedAgentURL(%+v, %v) = %q, want %q",
					tc.node, tc.requested, got, tc.want)
			}
		})
	}
}

func TestNodeRequestDistinguishesOmittedAndEmptyAgentURL(t *testing.T) {
	var omitted createNodeRequest
	if err := json.Unmarshal([]byte(`{"ip_address":"192.0.2.10"}`), &omitted); err != nil {
		t.Fatalf("decode omitted agent_url: %v", err)
	}
	if omitted.AgentURL != nil {
		t.Fatalf("omitted agent_url decoded as %q", *omitted.AgentURL)
	}

	var empty createNodeRequest
	if err := json.Unmarshal([]byte(`{"agent_url":""}`), &empty); err != nil {
		t.Fatalf("decode empty agent_url: %v", err)
	}
	if empty.AgentURL == nil || *empty.AgentURL != "" {
		t.Fatalf("explicit empty agent_url decoded as %v", empty.AgentURL)
	}
}
