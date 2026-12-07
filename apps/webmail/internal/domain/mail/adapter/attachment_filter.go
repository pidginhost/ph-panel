// MIME-aware has_attachment post-filter for Phase 2 search.
//
// IMAP exposes no portable attachment predicate. Dovecot 2.4 adds a
// $HasAttachment keyword the MIME plugin can stamp on delivery, but
// older Dovecots and non-Dovecot servers do not, and the
// `HEADER "Content-Type" "multipart/mixed"` heuristic over-matches
// signed mail, related inline HTML, and delivery-status reports.
// applyAttachmentFilter walks each candidate UID's MIME structure
// (via the existing mailclient.Message.Attachments extraction) and
// keeps only the UIDs whose attachment count matches the caller's intent.
//
// The function is intentionally narrow: it takes the post-SEARCH UID
// set, not the original filter, so the caller can apply the
// MaxSearchMatches cap before paying the MIME fetch cost. Errors on
// individual fetches bubble up; silently dropping a candidate would
// quietly turn "show me mail with attachments" into "show me mail my
// IMAP server happened to like today".

package adapter

import (
	"context"
	"fmt"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// attachmentFetcher is the slice of MailClientI applyAttachmentFilter
// actually needs. Narrowing the surface keeps tests focused on the
// behavior under test (attachment-count comparison) instead of
// reimplementing the full mail client.
type attachmentFetcher interface {
	FetchMessage(ctx context.Context, folder string, uid uint32, markSeen bool) (*mailclient.Message, error)
}

var _ attachmentFetcher = (*mailclient.MailClient)(nil)

// applyAttachmentFilter keeps only the UIDs whose attachment presence
// matches want. The order of the input slice is preserved so callers
// can rely on UID-ascending output when SEARCH already returned them
// in ascending order.
//
// folder is the IMAP-name of the selected mailbox; the caller already
// resolved the canonical mailbox id to the IMAP folder and must pass
// the same folder used to produce the UID set.
//
// On any FetchMessage error the function returns immediately. We never
// continue past a fetch failure because a partial result is a worse
// answer than a clear error.
func applyAttachmentFilter(ctx context.Context, mc attachmentFetcher, folder string, uids []uint32, want bool) ([]uint32, error) {
	if mc == nil {
		return nil, fmt.Errorf("applyAttachmentFilter: nil mail client")
	}
	out := make([]uint32, 0, len(uids))
	for _, uid := range uids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// markSeen=false: a search must not flip the \Seen flag on
		// messages that simply happened to be candidates.
		msg, err := mc.FetchMessage(ctx, folder, uid, false)
		if err != nil {
			return nil, fmt.Errorf("applyAttachmentFilter: fetch uid %d: %w", uid, err)
		}
		hasAttachment := messageHasAttachment(msg)
		if hasAttachment == want {
			out = append(out, uid)
		}
	}
	return out, nil
}

// messageHasAttachment is the canonical "does this message carry at
// least one user-visible attachment" check. A nil message is treated
// as no attachment so an upstream fetch that returned no error but a
// nil pointer does not crash the filter loop; the FetchMessage
// contract on the existing mailclient implementations never returns
// (nil, nil), but guarding here keeps the filter robust if a future
// adapter (or test fake) does.
func messageHasAttachment(msg *mailclient.Message) bool {
	if msg == nil {
		return false
	}
	return len(msg.Attachments) > 0
}
