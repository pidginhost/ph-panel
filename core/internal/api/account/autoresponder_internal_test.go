package account

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeAutoresponder(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		subject, body string
		wantSubject   string
		wantBody      string
		wantCode      string
	}{
		{name: "enabled keeps trimmed text", enabled: true, subject: " Away\r\n", body: "Back\r\nMonday ", wantSubject: "Away", wantBody: "Back\nMonday"},
		{name: "enabled needs a subject", enabled: true, body: "Back", wantCode: "autoresponder_subject_required"},
		{name: "enabled needs a body", enabled: true, subject: "Away", wantCode: "autoresponder_body_required"},
		{name: "disabled keeps the text", subject: "Away", body: "Back Monday", wantSubject: "Away", wantBody: "Back Monday"},
		{name: "disabled may be empty"},
		{name: "disabled still limits the subject", subject: strings.Repeat("s", 256), wantCode: "autoresponder_subject_too_long"},
		{name: "disabled still limits the body", body: strings.Repeat("b", 10001), wantCode: "autoresponder_body_too_long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			subject, body, code := normalizeAutoresponder(tt.enabled, tt.subject, tt.body)
			assert.Equal(t, tt.wantCode, code)
			assert.Equal(t, tt.wantSubject, subject)
			assert.Equal(t, tt.wantBody, body)
		})
	}
}
