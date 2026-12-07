package account

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestParseSpamFilterMode(t *testing.T) {
	got, ok := parseSpamFilterMode(" STRICT ")
	assert.True(t, ok)
	assert.Equal(t, models.SpamFilterModeStrict, got)

	got, ok = parseSpamFilterMode("")
	assert.True(t, ok)
	assert.Equal(t, models.SpamFilterModeStandard, got)

	_, ok = parseSpamFilterMode("disabled")
	assert.False(t, ok)
}
