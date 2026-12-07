// Package adapter — wire-shape helpers shared between adapters.
//
// The helpers in this file translate between the typed mailclient
// surface (mailclient.Message, mailclient.Folder) and the
// map[string]any JMAP-shape every webmail handler returns. Keeping
// them in one file lets the rest of the adapter code stay focused on
// the IMAP/SMTP plumbing.
package adapter

import (
	"context"
	"fmt"
	"strconv"
	"time"

	maildom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// nowUnix is the time source for Sender.Send. Tests override the
// variable via the unexported symbol; production reads time.Now.
var nowUnix = func() int64 { return time.Now().UTC().Unix() }

// formatEmailID composes the canonical "m:<slug>:<uv>:<uid>" wire id.
// The methods package owns the parse half of the same shape; the
// duplicate here exists because importing methods from this package
// would cycle through the dispatcher wiring.
func formatEmailID(slug string, uidvalidity, uid uint32) string {
	return "m:" + slug + ":" + strconv.FormatUint(uint64(uidvalidity), 10) + ":" + strconv.FormatUint(uint64(uid), 10)
}

// messageToWire renders a mailclient.Message into the JMAP-shape the
// SPA renders. The mailboxID + uidvalidity are stamped onto every
// attachment's download_url so the SPA links to /api/attachment/...
// directly.
// Properties is honoured loosely: when non-empty the result includes
// every recognised field whose name is in the slice, otherwise the
// full payload is returned. Unknown property names are silently
// ignored.
func messageToWire(msg *mailclient.Message, mailboxID string, uidvalidity uint32, properties []string) map[string]any {
	if msg == nil {
		return map[string]any{}
	}
	want := propertySet(properties)
	full := map[string]any{
		"id":             formatEmailID(mailboxID, uidvalidity, msg.UID),
		"mailbox_id":     mailboxID,
		"uid":            msg.UID,
		"uidvalidity":    uidvalidity,
		"message_id":     msg.MessageID,
		"in_reply_to":    msg.InReplyTo,
		"references":     msg.References,
		"subject":        msg.Subject,
		"from":           msg.From,
		"to":             msg.To,
		"cc":             msg.Cc,
		"reply_to":       msg.ReplyTo,
		"date":           msg.Date.UTC().Format(time.RFC3339),
		"body_text":      msg.Body,
		"body_html":      msg.HTML,
		"flags":          msg.Flags,
		"keywords":       keywordsFromFlags(msg.Flags),
		"attachments":    attachmentsToWire(msg.Attachments, mailboxID, uidvalidity, msg.UID),
		"thread_id":      "",
		"size":           len(msg.Body) + len(msg.HTML),
		"preview":        previewFromBody(msg.Body, msg.HTML),
		"has_attachment": len(msg.Attachments) > 0,
	}
	if len(want) == 0 {
		return full
	}
	// Always include id + thread_id so the SPA can pair the response
	// with its outstanding request.
	want["id"] = struct{}{}
	want["thread_id"] = struct{}{}
	out := make(map[string]any, len(want))
	for k := range want {
		if v, ok := full[k]; ok {
			out[k] = v
		}
	}
	return out
}

func propertySet(properties []string) map[string]struct{} {
	if len(properties) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(properties))
	for _, p := range properties {
		out[p] = struct{}{}
	}
	return out
}

// keywordsFromFlags translates the IMAP flag list into the JMAP
// keyword map the SPA renders. The mapping mirrors the
// methods.EmailFlagger reverse: \Seen -> $seen, \Flagged -> $flagged,
// etc. Unknown flags are emitted verbatim so custom dovecot keywords
// still reach the SPA.
func keywordsFromFlags(flags []string) map[string]bool {
	out := map[string]bool{}
	for _, f := range flags {
		switch f {
		case `\Seen`:
			out["$seen"] = true
		case `\Flagged`:
			out["$flagged"] = true
		case `\Answered`:
			out["$answered"] = true
		case `\Draft`:
			out["$draft"] = true
		default:
			out[f] = true
		}
	}
	return out
}

// attachmentsToWire renders the Email/get attachment list. The result is
// never nil so a message without attachments encodes as [], not null.
func attachmentsToWire(in []mailclient.Attachment, mailboxID string, uidvalidity, uid uint32) []methods.EmailAttachment {
	out := make([]methods.EmailAttachment, 0, len(in))
	for _, a := range in {
		out = append(out, methods.EmailAttachment{
			PartID:      a.PartPath,
			Name:        a.Filename,
			Type:        a.ContentType,
			Size:        a.Size,
			DownloadURL: wmhttp.AttachmentDownloadPath(mailboxID, uidvalidity, uid, a.PartPath),
		})
	}
	return out
}

// previewFromBody returns the first 120 runes of the plaintext body,
// falling back to the HTML body stripped of tags when no text is
// available. Empty inputs return the empty string.
func previewFromBody(text, html string) string {
	source := text
	if source == "" {
		source = stripHTMLTags(html)
	}
	if source == "" {
		return ""
	}
	const limit = 120
	runes := []rune(source)
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}

// stripHTMLTags returns html with any <...> sequence removed. The
// implementation is naive on purpose: previews are best-effort and a
// fragment of leftover markup is preferable to dragging in a full
// HTML parser dependency.
func stripHTMLTags(html string) string {
	var b []rune
	in := false
	for _, r := range html {
		switch r {
		case '<':
			in = true
		case '>':
			in = false
		default:
			if !in {
				b = append(b, r)
			}
		}
	}
	return string(b)
}

func threadingHeadersForFolder(ctx context.Context, mc MailClientI, folder string) ([]maildom.Header, uint32, error) {
	uids, err := mc.SearchUIDs(ctx, folder, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("mail/adapter: search all uids: %w", err)
	}
	name, uidvalidity, hasFolder := mc.CurrentFolder()
	if !hasFolder || name != folder || uidvalidity == 0 {
		return nil, 0, fmt.Errorf("mail/adapter: uidvalidity unavailable for %q", folder)
	}
	if len(uids) == 0 {
		return []maildom.Header{}, uidvalidity, nil
	}
	lowest, highest := uidRange(uids)
	if lowest == 0 || highest == 0 || lowest > highest {
		return []maildom.Header{}, uidvalidity, nil
	}
	raws, err := mc.FetchHeadersForThreading(ctx, folder, lowest, highest)
	if err != nil {
		return nil, 0, fmt.Errorf("mail/adapter: fetch headers: %w", err)
	}
	return threadingHeadersFromRaw(raws), uidvalidity, nil
}

func uidRange(uids []uint32) (uint32, uint32) {
	lowest, highest := uint32(0), uint32(0)
	for _, uid := range uids {
		if uid == 0 {
			continue
		}
		if lowest == 0 || uid < lowest {
			lowest = uid
		}
		if uid > highest {
			highest = uid
		}
	}
	return lowest, highest
}

func threadingHeadersFromRaw(raws []mailclient.ThreadingHeader) []maildom.Header {
	out := make([]maildom.Header, 0, len(raws))
	for _, r := range raws {
		out = append(out, maildom.Header{
			UID:        r.UID,
			MessageID:  r.MessageID,
			InReplyTo:  r.InReplyTo,
			References: r.References,
			Subject:    r.Subject,
			Date:       r.Date,
			From:       r.From,
		})
	}
	return out
}

// buildThreadsForFolder fetches the headers for one folder, runs the
// JWZ pass, and returns the threads plus the folder's uidvalidity.
// Returns (nil, 0, nil) when the folder is empty (which is not an
// error -- empty inboxes still need a stable response).
func buildThreadsForFolder(ctx context.Context, mc MailClientI, folder string) ([]thread.Thread, uint32, error) {
	headers, uidvalidity, err := threadingHeadersForFolder(ctx, mc, folder)
	if err != nil {
		return nil, 0, err
	}
	if len(headers) == 0 {
		return nil, 0, nil
	}
	threads, err := thread.BuildThreadsContext(ctx, slugFor(folder), uidvalidity, headers)
	if err != nil {
		return nil, 0, err
	}
	return threads, uidvalidity, nil
}
