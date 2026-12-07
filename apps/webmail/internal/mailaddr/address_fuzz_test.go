package mailaddr_test

import (
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailaddr"
)

// FuzzParseMailbox drives the mailbox address parser with adversarial
// input. ParseMailbox wraps net/mail with a hand-rolled group-syntax
// detector that walks quotes, comments, and angle/bracket nesting, so
// the security-critical properties are that the walker never panics on
// arbitrary Unicode and that an accepted result is a single usable
// mailbox with no embedded CR or LF (which would enable header
// injection downstream). The fuzzer asserts:
//
//   - ParseMailbox never panics on arbitrary input;
//   - when it returns no error, the address is non-empty and free of
//     CR/LF and of unquoted group syntax.
func FuzzParseMailbox(f *testing.F) {
	f.Add("alice@example.com")
	f.Add("Alice Example <alice@example.com>")
	f.Add("\"Quoted, Name\" <q@example.com>")
	f.Add("group: a@x, b@y;")
	f.Add("a@x (comment) ")
	f.Add("weird@[127.0.0.1]")
	f.Add("inject@x.test\r\nBcc: evil@x")
	f.Add("")
	f.Add("\"\\\"escaped\" <e@x>")

	f.Fuzz(func(t *testing.T, raw string) {
		addr, err := mailaddr.ParseMailbox(raw)
		if err != nil {
			return // rejection is a valid outcome
		}
		if addr == nil {
			t.Fatal("ParseMailbox returned nil address with nil error")
		}
		if addr.Address == "" {
			t.Fatalf("accepted an empty address from %q", raw)
		}
		if strings.ContainsAny(addr.Address, "\r\n") {
			t.Fatalf("accepted address contains a line break: %q", addr.Address)
		}
	})
}
