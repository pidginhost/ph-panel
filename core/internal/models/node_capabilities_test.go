package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// The panel gates tenant-facing controls on what the agent reported, so
// "not reported" must read as "not available" — never as "unknown, assume
// yes". An agent too old to send the field reports nothing at all.
func TestNodeHealthHasCapability(t *testing.T) {
	tests := []struct {
		name   string
		health *models.NodeHealth
		token  string
		want   bool
	}{
		{name: "reported", health: &models.NodeHealth{Capabilities: []string{"waf"}}, token: "waf", want: true},
		{name: "not reported", health: &models.NodeHealth{Capabilities: []string{"other"}}, token: "waf", want: false},
		{name: "none reported", health: &models.NodeHealth{}, token: "waf", want: false},
		{name: "no health row at all", health: nil, token: "waf", want: false},
		{name: "empty token is never a capability", health: &models.NodeHealth{Capabilities: []string{""}}, token: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.health.HasCapability(tt.token))
		})
	}
}

// Tokens are compared exactly: the agent sends stable lowercase tokens, and
// accepting near-misses would be the panel guessing.
func TestNodeHealthHasCapabilityIsExact(t *testing.T) {
	h := &models.NodeHealth{Capabilities: []string{"waf"}}
	assert.False(t, h.HasCapability("WAF"))
	assert.False(t, h.HasCapability("wa"))
	assert.False(t, h.HasCapability("waf2"))
}
