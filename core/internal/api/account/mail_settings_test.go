package account

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestNormalizeMailSpamPolicyRequest(t *testing.T) {
	got, errCode := normalizeMailSpamPolicyRequest(updateMailSpamPolicyRequest{
		SpamFilterMode:     " STRICT ",
		SpamSubjectPrefix:  "  [JUNK]  ",
		SpamAllowlist:      []string{" Trusted@Example.com ", "partner.example", "trusted@example.com"},
		SpamBlocklist:      []string{"spammer@bad.example"},
		SpamScoreThreshold: 8.5,
	})

	require.Empty(t, errCode)
	assert.Equal(t, models.SpamFilterModeStrict, got.SpamFilterMode)
	assert.Equal(t, "[JUNK]", got.SpamSubjectPrefix)
	assert.Equal(t, []string{"trusted@example.com", "partner.example"}, got.SpamAllowlist)
	assert.Equal(t, []string{"spammer@bad.example"}, got.SpamBlocklist)
	assert.Equal(t, 8.5, got.SpamScoreThreshold)
}

func TestNormalizeMailSpamPolicyRequestRejectsInvalidDesiredState(t *testing.T) {
	tests := []struct {
		name string
		req  updateMailSpamPolicyRequest
		want string
	}{
		{
			name: "invalid mode",
			req:  updateMailSpamPolicyRequest{SpamFilterMode: "aggressive"},
			want: "invalid_spam_filter_mode",
		},
		{
			name: "invalid allowlist selector",
			req: updateMailSpamPolicyRequest{
				SpamFilterMode: models.SpamFilterModeStandard,
				SpamAllowlist:  []string{"bad;local@example.com"},
			},
			want: "invalid_spam_sender",
		},
		{
			name: "invalid blocklist selector",
			req: updateMailSpamPolicyRequest{
				SpamFilterMode: models.SpamFilterModeStandard,
				SpamBlocklist:  []string{"not a domain"},
			},
			want: "invalid_spam_sender",
		},
		{
			name: "oversize list",
			req: updateMailSpamPolicyRequest{
				SpamFilterMode: models.SpamFilterModeStandard,
				SpamAllowlist:  makeSpamSenderList(service.MaxSpamSenderListEntries + 1),
			},
			want: "spam_list_too_large",
		},
		{
			name: "negative score",
			req: updateMailSpamPolicyRequest{
				SpamFilterMode:     models.SpamFilterModeStandard,
				SpamScoreThreshold: -0.5,
			},
			want: "invalid_spam_score_threshold",
		},
		{
			name: "oversize score",
			req: updateMailSpamPolicyRequest{
				SpamFilterMode:     models.SpamFilterModeStandard,
				SpamScoreThreshold: service.MaxSpamScoreThreshold + 0.5,
			},
			want: "invalid_spam_score_threshold",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := normalizeMailSpamPolicyRequest(tt.req)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDecodeMailSpamPolicyRequestRejectsOversizeBody(t *testing.T) {
	body := `{"spam_filter_mode":"standard","spam_subject_prefix":"` +
		strings.Repeat("x", maxMailSpamPolicyRequestBytes) + `"}`
	req := httptest.NewRequest(http.MethodPut, "/mail/spam-policy", strings.NewReader(body))
	rec := httptest.NewRecorder()

	var got updateMailSpamPolicyRequest
	assert.False(t, decodeMailSpamPolicyRequest(rec, req, &got))
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Contains(t, rec.Body.String(), "request_body_too_large")
}

func TestDecodeMailSpamPolicyRequestRejectsUnknownAndTrailingJSON(t *testing.T) {
	for _, body := range []string{
		`{"spam_filter_mode":"standard","unknown":true}`,
		`{"spam_filter_mode":"standard"} {}`,
	} {
		req := httptest.NewRequest(http.MethodPut, "/mail/spam-policy", strings.NewReader(body))
		rec := httptest.NewRecorder()
		var got updateMailSpamPolicyRequest

		assert.False(t, decodeMailSpamPolicyRequest(rec, req, &got))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid_request_body")
	}
}

func makeSpamSenderList(n int) []string {
	list := make([]string, n)
	for i := range list {
		list[i] = strings.Repeat("a", i/26) + string(rune('a'+i%26)) + "@example.com"
	}
	return list
}
