package thread

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNormalizeSubject(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  Re: Hello  ", "hello"},
		{"Fw: [list-name] Re: nested", "nested"},
		{"FWD: Aw: Sv: thing", "thing"},
		{"[OPS] Re[2]: incident", "incident"},
		{"plain subject", "plain subject"},
		// German forward variant.
		{"Wg: status update", "status update"},
		// Italian forward variant.
		{"Tr: status update", "status update"},
		// Turkish and Italian reply variants.
		{"Ynt: Rif: question", "question"},
		// Single-letter "R:" reply.
		{"R: short prefix", "short prefix"},
		// Repeated whitespace inside a subject must collapse.
		{"Re:   spaced   subject  ", "spaced subject"},
		{"Re:\u00a0space\u2003variants", "space variants"},
	}
	for _, c := range cases {
		if got := NormalizeSubject(c.in); got != c.want {
			t.Errorf("NormalizeSubject(%q) = %q want %q", c.in, got, c.want)
		}
	}
}

// FuzzNormalizeSubject provides a smoke target for go test -fuzz.
// The function must never panic, the output must always be valid
// UTF-8 and lower-case, and the function must be idempotent. Output
// length is not asserted: invalid UTF-8 bytes are expanded to U+FFFD
// by both regexp.ReplaceAllString and strings.ToLower, which is the
// correct UTF-8-safe behaviour for a string used as a map key.
func FuzzNormalizeSubject(f *testing.F) {
	seeds := []string{
		"",
		"Re: hello",
		"Fw: [list] Re: nested",
		"[ops] Re[2]: incident",
		"plain",
		"  ",
		"Re:Re:Re:Re: deep",
		"\x00null byte",
		" nbsp",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := NormalizeSubject(in)
		if !utf8.ValidString(out) {
			t.Fatalf("non-utf8 output for %q: %q", in, out)
		}
		if out != strings.ToLower(out) {
			t.Fatalf("output not lower-cased: %q", out)
		}
		// Idempotent: normalising the output again yields the same
		// value. If this ever fails, the repeat-until-stable loop
		// has missed a case.
		if again := NormalizeSubject(out); again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q", in, out, again)
		}
	})
}

// TestNormalizeSubjectHostilePrefixChainIsLinear feeds subjects made of
// thousands of reply prefixes and list tags. Re-scanning the
// whole subject once per stripped prefix makes this quadratic, and the
// thread build normalises every subject in the mailbox.
func TestNormalizeSubjectHostilePrefixChainIsLinear(t *testing.T) {
	prefixes := strings.Repeat("Re: [list] Fwd: ", 5_000) + "Actual Topic"
	tags := strings.Repeat("[tag]", 10_000) + " Re: actual topic"
	done := make(chan [3]any, 1)
	go func() {
		key, isReply := normalizeSubject(tags, nil)
		done <- [3]any{NormalizeSubject(prefixes), key, isReply}
	}()
	select {
	case got := <-done:
		if got[0] != "actual topic" || got[1] != "actual topic" {
			t.Fatalf("normalised subjects: %q, %q", got[0], got[1])
		}
		if got[2] != true {
			t.Fatal("reply prefix behind list tags not detected")
		}
	case <-time.After(timeLimit(2 * time.Second)):
		t.Fatal("subject normalisation did not finish in time")
	}
}
