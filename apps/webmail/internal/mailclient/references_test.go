package mailclient

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	messageMail "github.com/emersion/go-message/mail"
	"github.com/stretchr/testify/require"
)

func TestParseReferencesHeaderKeepsOnlyMessageIDs(t *testing.T) {
	raw := "References: <a@x> garbage <b@x>\r\n <nope> <> <c@x><d@x> bare@x <sp ace@x> <e@x\r\n\r\n"
	got := parseReferencesHeader([]byte(raw))
	want := []string{"a@x", "b@x", "c@x", "d@x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("references: got %q, want %q", got, want)
	}
}

func TestParseReferencesHeaderDomainLiterals(t *testing.T) {
	for _, id := range []string{"root@[a>b]", "root@[a<b]", "root@[a@b]", "root@[IPv6:2001:db8::1]", "caf\u00e9@exemple.fr"} {
		t.Run(id, func(t *testing.T) {
			got := parseReferencesHeader([]byte("References: <" + id + "> <reply@x>\r\n"))
			require.Equal(t, []string{id, "reply@x"}, got)
		})
	}
}

func TestParseReferencesHeaderRejectsMalformedIDs(t *testing.T) {
	for _, id := range []string{"a@@x", "a@(comment)x", "a@x,y", "a@[broken", "a@[x\\y]", "a@\xff"} {
		t.Run(id, func(t *testing.T) {
			got := parseReferencesHeader([]byte("References: <" + id + ">\r\n <valid@x>"))
			require.Equal(t, []string{"valid@x"}, got)
		})
	}
}

func FuzzParseReferencesHeader(f *testing.F) {
	for _, seed := range []string{"References: <a@x> <b@x>", "<a@[b<c>d]>", "<a@[broken\r\n <b@x>", "<a@\xff>", "<<a@x>>"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		ids := parseReferencesHeader(raw)
		require.LessOrEqual(t, len(ids), MaxThreadReferences)
		for _, id := range ids {
			require.LessOrEqual(t, len(id), maxMessageIDLen)
			var header messageMail.Header
			header.Set("Message-ID", "<"+id+">")
			parsed, err := header.MessageID()
			require.NoError(t, err, "reference must also be accepted by the envelope parser")
			require.Equal(t, id, parsed)
		}
	})
}

func TestParseReferencesHeaderUnfoldsContinuationLines(t *testing.T) {
	raw := "References: <a@x>\r\n\t<b@x>\r\n <c@x>\r\n"
	got := parseReferencesHeader([]byte(raw))
	if want := []string{"a@x", "b@x", "c@x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("references: got %q, want %q", got, want)
	}
}

// TestParseReferencesHeaderKeepsLastIDs caps a hostile header at the
// most recent MaxThreadReferences IDs: the last entries name the
// closest ancestors, which are the ones threading needs.
func TestParseReferencesHeaderKeepsLastIDs(t *testing.T) {
	const n = 100_000
	var b strings.Builder
	b.WriteString("References:")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, " <r%d@attacker.example>", i)
	}
	b.WriteString("\r\n")

	start := time.Now()
	got := parseReferencesHeader([]byte(b.String()))
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("parsing %d references took %s", n, elapsed)
	}
	if len(got) != MaxThreadReferences {
		t.Fatalf("kept %d references, want %d", len(got), MaxThreadReferences)
	}
	if first, want := got[0], fmt.Sprintf("r%d@attacker.example", n-MaxThreadReferences); first != want {
		t.Fatalf("first kept reference = %q, want %q", first, want)
	}
	if last, want := got[len(got)-1], fmt.Sprintf("r%d@attacker.example", n-1); last != want {
		t.Fatalf("last kept reference = %q, want %q", last, want)
	}
}

// TestParseReferencesHeaderSkipsOversizedIDs rejects IDs longer than a
// header line can carry, so one token cannot pin megabytes per message.
func TestParseReferencesHeaderSkipsOversizedIDs(t *testing.T) {
	huge := "<" + strings.Repeat("a", 4<<20) + "@x>"
	got := parseReferencesHeader([]byte("References: <a@x> " + huge + " <b@x>\r\n"))
	if want := []string{"a@x", "b@x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("references: got %d entries, want %q", len(got), want)
	}
}
