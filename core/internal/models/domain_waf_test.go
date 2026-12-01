package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeWAFMode(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", WAFModeOff},
		{"off", WAFModeOff},
		{"on", WAFModeOn},
		{"detect", WAFModeDetect},
		{" On ", WAFModeOn},
		{"DETECT", WAFModeDetect},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, NormalizeWAFMode(tt.in), "input %q", tt.in)
	}
}

func TestValidWAFMode(t *testing.T) {
	for _, ok := range []string{"off", "on", "detect", " On "} {
		assert.True(t, ValidWAFMode(ok), "input %q", ok)
	}
	for _, bad := range []string{"", "   ", "block", "on;evil", "enabled", "yes"} {
		assert.False(t, ValidWAFMode(bad), "input %q", bad)
	}
}
