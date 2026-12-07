package account

import (
	"net/mail"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func singleSieveQuotedString(value string) bool {
	inQuote := false
	quotes := 0
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\':
			if inQuote {
				i++
			}
		case '"':
			quotes++
			if quotes == 1 && i != 0 {
				return false
			}
			if quotes == 2 && i != len(value)-1 {
				return false
			}
			if quotes > 2 {
				return false
			}
			inQuote = !inQuote
		}
	}
	return quotes == 2 && !inQuote
}

func sieveQuotedString(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}

func assertSafeSieveQuotedString(t *testing.T, field, value string) {
	t.Helper()
	quoted := sieveQuotedString(value)
	if strings.ContainsAny(quoted, "\r\n") {
		t.Fatalf("%s quoted string contains a line break: %q", field, quoted)
	}
	if !singleSieveQuotedString(quoted) {
		t.Fatalf("%s escaped its Sieve quoted string: %q", field, quoted)
	}
}

// FuzzNormalizeEmailFilter drives the panel-side mail-filter validator
// with adversarial input. normalizeEmailFilter is the trust boundary
// between tenant-supplied filter rules and the Sieve script the mail
// node later generates and executes, so the security-critical property
// is that an ACCEPTED filter can never carry a value that injects into
// a Sieve quoted string or exceeds the documented caps. The fuzzer
// asserts that whenever a filter is accepted (empty error code):
//
//   - no field that reaches the generator contains a CR or LF;
//   - value and destination remain one Sieve quoted string after escaping;
//   - the name, value, and destination stay within their length caps;
//   - field, operator, and action are within their allowed enums;
//   - keep/discard carry no destination, and redirect destinations
//     parse as an address.
//
// It also asserts the validator never panics on arbitrary input.
func FuzzNormalizeEmailFilter(f *testing.F) {
	seeds := []struct {
		name, field, op, value, action, dest string
	}{
		{"Bills", "from", "contains", "billing@example.com", "fileinto", "Bills"},
		{"", "subject", "is", "hi", "keep", ""},
		{"inject", "from", "contains", "\"; discard; if true {", "discard", ""},
		{"crlf", "to", "contains", "a\r\nb", "redirect", "x@y.test"},
		{"redir", "cc", "is", "v", "redirect", "not-an-email"},
		{"long", "body", "contains", strings.Repeat("a", 300), "keep", ""},
		{strings.Repeat("n", 200), "from", "contains", "v", "fileinto", "Folder/Sub"},
		{"bogus", "BOGUS", "BOGUS", "v", "BOGUS", "d"},
	}
	for _, s := range seeds {
		f.Add(s.name, s.field, s.op, s.value, s.action, s.dest)
	}

	allowedFields := map[string]bool{"from": true, "to": true, "cc": true, "subject": true, "body": true}
	allowedOps := map[string]bool{"contains": true, "is": true}
	allowedActions := map[string]bool{"keep": true, "discard": true, "redirect": true, "fileinto": true}

	f.Fuzz(func(t *testing.T, name, field, op, value, action, dest string) {
		filter := models.EmailFilter{
			Name:        name,
			Enabled:     true,
			Field:       field,
			Operator:    op,
			Value:       value,
			Action:      action,
			Destination: dest,
		}

		got, errCode := normalizeEmailFilter(filter, 1)
		if errCode != "" {
			return // rejected input is a valid outcome
		}

		// Accepted: nothing that reaches the Sieve generator may carry a
		// line break, or it could inject a new Sieve command.
		if containsLineBreak(got.Name) || containsLineBreak(got.Value) || containsLineBreak(got.Destination) {
			t.Fatalf("accepted filter carries a line break: %+v", got)
		}
		assertSafeSieveQuotedString(t, "value", got.Value)
		assertSafeSieveQuotedString(t, "destination", got.Destination)
		if len(got.Name) > 80 {
			t.Fatalf("accepted name exceeds cap: %d", len(got.Name))
		}
		if got.Value == "" || len(got.Value) > 255 {
			t.Fatalf("accepted value out of bounds: %q", got.Value)
		}
		if len(got.Destination) > 255 {
			t.Fatalf("accepted destination exceeds cap: %d", len(got.Destination))
		}
		if !allowedFields[got.Field] {
			t.Fatalf("accepted unknown field %q", got.Field)
		}
		if !allowedOps[got.Operator] {
			t.Fatalf("accepted unknown operator %q", got.Operator)
		}
		if !allowedActions[got.Action] {
			t.Fatalf("accepted unknown action %q", got.Action)
		}
		switch got.Action {
		case "keep", "discard":
			if got.Destination != "" {
				t.Fatalf("%s must not carry a destination, got %q", got.Action, got.Destination)
			}
		case "redirect":
			if _, err := mail.ParseAddress(got.Destination); err != nil {
				t.Fatalf("accepted redirect with unparseable destination %q", got.Destination)
			}
		}
	})
}
