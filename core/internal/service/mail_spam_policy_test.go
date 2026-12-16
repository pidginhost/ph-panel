package service_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestBuildMailSpamPolicyOmitsNodeDefault(t *testing.T) {
	got := service.BuildMailSpamPolicy(&models.Account{
		SpamFilterMode:    models.SpamFilterModeStandard,
		SpamSubjectPrefix: models.DefaultSpamSubjectPrefix,
	})

	assert.Nil(t, got)
}

func TestBuildMailSpamPolicyMapsStrictMode(t *testing.T) {
	got := service.BuildMailSpamPolicy(&models.Account{
		SpamFilterMode:    models.SpamFilterModeStrict,
		SpamSubjectPrefix: "JUNK",
	})

	require.NotNil(t, got)
	assert.Equal(t, agentv1.MailSpamFilterMode_MAIL_SPAM_FILTER_MODE_STRICT, got.GetMode())
	assert.Equal(t, "JUNK", got.GetSubjectPrefix())
}

func TestNormalizeSpamPolicyDefaultsAndBoundsPrefix(t *testing.T) {
	assert.Equal(t, models.SpamFilterModeStandard, service.NormalizeSpamFilterMode("unknown"))
	assert.Equal(t, models.DefaultSpamSubjectPrefix, service.NormalizeSpamSubjectPrefix(""))
	assert.Len(t, []rune(service.NormalizeSpamSubjectPrefix(strings.Repeat("x", 40))), 32)
}

// The prefix lands in the node's shared rspamd config, which refuses to
// load with a raw control character in a string.
func TestNormalizeSpamSubjectPrefixDropsControlCharacters(t *testing.T) {
	assert.Equal(t, "a b c", service.NormalizeSpamSubjectPrefix("a\tb\x01c\x7f"))
	assert.Equal(t, "[SPAM] x", service.NormalizeSpamSubjectPrefix("[SPAM]\u0085x\r\n"))
	assert.Equal(t, models.DefaultSpamSubjectPrefix, service.NormalizeSpamSubjectPrefix("\x00\x1b"))
	// Saving and rebuilding desired state must produce the same prefix.
	want := strings.Repeat("x", 31)
	got := service.NormalizeSpamSubjectPrefix(want + "\x01y")
	assert.Equal(t, want, got)
	assert.Equal(t, got, service.NormalizeSpamSubjectPrefix(got))
}

func TestBuildMailSpamPolicyMapsListsAndScore(t *testing.T) {
	got := service.BuildMailSpamPolicy(&models.Account{
		SpamFilterMode:     models.SpamFilterModeStandard,
		SpamSubjectPrefix:  models.DefaultSpamSubjectPrefix,
		SpamAllowlist:      []string{"Trusted@Partner.com", "  ", "newsletter.example"},
		SpamBlocklist:      []string{"spammer@bad.example"},
		SpamScoreThreshold: 8.5,
	})

	// Even at standard mode + default prefix, non-empty lists / a score
	// override must produce a policy (the old short-circuit returned nil).
	require.NotNil(t, got)
	assert.Equal(t, []string{"trusted@partner.com", "newsletter.example"}, got.GetAllowlist())
	assert.Equal(t, []string{"spammer@bad.example"}, got.GetBlocklist())
	assert.Equal(t, 8.5, got.GetScoreThreshold())
}

func TestBuildMailSpamPolicyStillOmitsWhenAllDefault(t *testing.T) {
	got := service.BuildMailSpamPolicy(&models.Account{
		SpamFilterMode:    models.SpamFilterModeStandard,
		SpamSubjectPrefix: models.DefaultSpamSubjectPrefix,
		SpamAllowlist:     []string{},
		SpamBlocklist:     []string{},
	})
	assert.Nil(t, got, "no lists, default mode/prefix, no score -> no policy pushed")
}

func TestBuildMailSpamPolicyDropsInvalidStoredValues(t *testing.T) {
	allowlist := make([]string, 0, service.MaxSpamSenderListEntries+2)
	allowlist = append(allowlist, "not a selector")
	for i := 0; i < service.MaxSpamSenderListEntries+1; i++ {
		allowlist = append(allowlist, fmt.Sprintf("sender%d@example.com", i))
	}
	got := service.BuildMailSpamPolicy(&models.Account{
		SpamFilterMode:     models.SpamFilterModeStandard,
		SpamSubjectPrefix:  models.DefaultSpamSubjectPrefix,
		SpamAllowlist:      allowlist,
		SpamBlocklist:      []string{"good@x.com"},
		SpamScoreThreshold: -3, // negative is not a valid override; drop it
	})
	require.NotNil(t, got)
	assert.Len(t, got.GetAllowlist(), service.MaxSpamSenderListEntries)
	assert.NotContains(t, got.GetAllowlist(), "not a selector")
	assert.Equal(t, float64(0), got.GetScoreThreshold(), "negative score override must be dropped")
}

func TestNormalizeSpamSenderListTrimsLowercasesAndDeduplicates(t *testing.T) {
	got := service.NormalizeSpamSenderList([]string{
		" Trusted@Example.COM ",
		"partner.example",
		"trusted@example.com",
		"",
	})

	assert.Equal(t, []string{"trusted@example.com", "partner.example"}, got)
}

func TestValidSpamSenderSelector(t *testing.T) {
	tests := []struct {
		name     string
		selector string
		want     bool
	}{
		{name: "address", selector: "alerts+prod@example.com", want: true},
		{name: "quoted local part", selector: `"alerts,prod"@example.com`},
		{name: "domain", selector: "mail.partner.example", want: true},
		{name: "at domain", selector: "@partner.example", want: true},
		{name: "single-label domain", selector: "localhost", want: true},
		{name: "punycode domain", selector: "xn--bcher-kva.example", want: true},
		{name: "display name", selector: "Trusted Sender <trusted@example.com>"},
		{name: "malformed local part", selector: "bad;local@example.com"},
		{name: "underscore domain", selector: "bad_domain.example"},
		{name: "leading dot", selector: ".example.com"},
		{name: "domain label too long", selector: strings.Repeat("a", 64) + ".example"},
		{name: "multiple addresses", selector: "one@example.com,two@example.com"},
		{name: "newline", selector: "one@example.com\ntwo@example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, service.ValidSpamSenderSelector(tt.selector))
		})
	}
}

func TestNormalizeSpamScoreThresholdRejectsNonFiniteAndOutOfRange(t *testing.T) {
	for _, score := range []float64{-1, service.MaxSpamScoreThreshold + 1, math.NaN(), math.Inf(1)} {
		assert.Zero(t, service.NormalizeSpamScoreThreshold(score))
	}
	assert.Equal(t, 8.5, service.NormalizeSpamScoreThreshold(8.5))
}
