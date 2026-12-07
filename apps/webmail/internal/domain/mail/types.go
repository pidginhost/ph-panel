// Package mail wraps the IMAP+SMTP mailclient with domain-typed
// signatures so other domain packages and the http layer never deal
// with the raw IMAP library. The wrapper translates types only; it
// must not change IMAP wire behaviour.
package mail

import (
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// MaxReferences is the per-message References cap the IMAP parser
// applies; the thread builder holds its input to the same bound.
const MaxReferences = mailclient.MaxThreadReferences

// Header is the JWZ-threading view of one message: identifier,
// reply-chain pointers, and the few envelope fields the UI shows in
// a thread row. Date is the envelope Date when present; the empty
// string + parse error in NewHeader produces a zero time.Time.
type Header struct {
	UID        uint32
	MessageID  string
	InReplyTo  string
	References []string
	Subject    string
	Date       time.Time
	From       string
}

// NewHeader is a small constructor used by tests and by code paths
// that build Headers from string-encoded RFC 1123Z dates. Bad dates
// degrade silently to the zero time so threading still groups the
// message -- date is a tie-breaker, not a join key.
func NewHeader(uid uint32, msgID, inReplyTo string, refs []string, subject, date, from string) Header {
	var t time.Time
	if date != "" {
		parsed, err := time.Parse(time.RFC1123Z, date)
		if err == nil {
			t = parsed
		}
	}
	return Header{
		UID:        uid,
		MessageID:  msgID,
		InReplyTo:  inReplyTo,
		References: refs,
		Subject:    subject,
		Date:       t,
		From:       from,
	}
}
