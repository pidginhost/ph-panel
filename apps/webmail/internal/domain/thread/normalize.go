// Package thread implements the JWZ conversation-grouping algorithm
// (jwz.org/doc/threading.html, also referenced by RFC 5256) over a
// slice of mail.Header values. The package is pure: no I/O, no IMAP
// dependency. The HTTP layer feeds in headers from
// mailclient.FetchHeadersForThreading and the result is keyed by
// (mailboxID, uidvalidity) before being returned to the UI.
//
// Cross-folder threading is out of scope for Phase 1.
package thread

import (
	"regexp"
	"strings"
)

// subjectPrefixRe matches the reply / forward prefix at the start of
// a subject. The alternation covers the language variants we see in
// the field:
//
//	re      English reply
//	r       English reply, single-letter
//	fw, fwd English forward
//	aw      German "Antwort"
//	wg      German "weitergeleitet"
//	sv      Swedish "svar"
//	ynt     Turkish "yanıt"
//	rif     Italian "risposta"
//	tr      Italian "trasmesso" (forward)
//
// The optional [N] or (N) counter (e.g. "Re[2]:") is consumed in the
// same match. Matching is case-insensitive.
//
// listTagRe strips a single leading "[list-name]" mailing-list tag.
var (
	subjectPrefixRe = regexp.MustCompile(`(?i)^\s*(re|fwd?|aw|wg|sv|ynt|rif|tr|r)\s*(\[\s*\d+\s*\]|\(\s*\d+\s*\))?\s*:\s*`)
	listTagRe       = regexp.MustCompile(`(?i)^\s*\[[^\]]+\]\s*`)
)

// NormalizeSubject strips reply / forward prefixes and list tags
// from a subject so the JWZ subject-grouping step can fold orphan
// messages into the right conversation. Stripping repeats until
// neither pattern matches, so chains like "Re: [list] Fw: Re: actual"
// collapse to "actual".
//
// The return value is trimmed, lower-cased, and has interior
// whitespace runs collapsed to a single space. It is safe to use as
// a map key, and the function is idempotent: feeding the output
// back through NormalizeSubject yields the same string.
//
// Unicode whitespace is folded before the regexes run because RE2 \s
// does not match every unicode.IsSpace rune. The subject is folded and
// lower-cased once; each strip then only advances past the matched
// prefix, so a subject of any length costs linear time. Subjects come
// from inbound mail, and re-scanning the whole string per stripped
// prefix let one message with a long prefix chain stall thread builds.
func NormalizeSubject(s string) string {
	key, _ := normalizeSubject(s, nil)
	return key
}

// normalizeSubject derives both grouping attributes in one pass. The
// builder supplies step to stop inside sender-controlled prefix chains.
func normalizeSubject(s string, step func() bool) (key string, isReply bool) {
	s = strings.ToLower(collapseWhitespace(s))
	for {
		if step != nil && !step() {
			return "", false
		}
		if loc := subjectPrefixRe.FindStringIndex(s); loc != nil {
			isReply = true
			s = s[loc[1]:]
			continue
		}
		if loc := listTagRe.FindStringIndex(s); loc != nil {
			s = s[loc[1]:]
			continue
		}
		return strings.TrimSpace(s), isReply
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
