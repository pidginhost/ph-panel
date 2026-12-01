package control

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Capabilities arrive from an agent and land in a database column, so they
// are bounded and normalised at the edge. The agent is authenticated, but
// authenticated is not the same as trusted with unbounded input.
func TestSanitizeCapabilities(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "nothing reported", in: nil, want: nil},
		{name: "single token", in: []string{"waf"}, want: []string{"waf"}},
		{
			name: "sorted so storage is stable across beats",
			in:   []string{"waf", "abc"},
			want: []string{"abc", "waf"},
		},
		{
			name: "duplicates collapse",
			in:   []string{"waf", "waf"},
			want: []string{"waf"},
		},
		{
			name: "blank and whitespace-only tokens are dropped",
			in:   []string{"waf", "", "   "},
			want: []string{"waf"},
		},
		{
			name: "surrounding whitespace is rejected",
			in:   []string{"  waf  "},
			want: nil,
		},
		{
			name: "tokens outside the contract's alphabet are dropped",
			in:   []string{"safe", "WAF", "waf;drop", "wa f", "waf\n", `waf"quoted`, "waf,other", "waf}"},
			want: []string{"safe"},
		},
		{
			name: "digits, dashes and underscores are allowed",
			in:   []string{"io_throttle", "core-sched", "pg17"},
			want: []string{"core-sched", "io_throttle", "pg17"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sanitizeCapabilities(tt.in))
		})
	}
}

// A buggy or hostile agent must not be able to grow the row without bound.
func TestSanitizeCapabilitiesBoundsCountAndLength(t *testing.T) {
	many := make([]string, 0, maxCapabilities*3)
	for i := range cap(many) {
		many = append(many, string(rune('a'+i%26))+strings.Repeat("x", i%5))
	}
	assert.Len(t, sanitizeCapabilities(many), maxCapabilities)

	tooLong := strings.Repeat("a", maxCapabilityLen+1)
	assert.NotContains(t, sanitizeCapabilities([]string{tooLong, "waf"}), tooLong)
	assert.Equal(t, []string{"waf"}, sanitizeCapabilities([]string{tooLong, "waf"}))

	atLimit := strings.Repeat("a", maxCapabilityLen)
	assert.Contains(t, sanitizeCapabilities([]string{atLimit}), atLimit)
}

func TestSanitizeCapabilitiesBoundsInputWork(t *testing.T) {
	tooMany := make([]string, maxCapabilityInputs+1)
	for i := range maxCapabilityInputs {
		tooMany[i] = "INVALID"
	}
	tooMany[maxCapabilityInputs] = "waf"

	assert.Empty(t, sanitizeCapabilities(tooMany),
		"tokens beyond the bounded candidate window must not be inspected")

	oversized := strings.Repeat("a", maxCapabilityLen+1)
	assert.Empty(t, sanitizeCapabilities([]string{oversized}),
		"oversized values must be rejected")
}
