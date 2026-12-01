package mailclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
)

// ErrAttachmentNotFound reports that (folder, uid, part) does not name a
// user-visible attachment: the UID is gone, the index is past the last
// part, or the part is a body or inline part that Email/get does not
// list as an attachment.
var ErrAttachmentNotFound = errors.New("mailclient: attachment not found")

// AttachmentMeta is what StreamAttachment knows about a part before its
// body is read. Both values come from untrusted mail headers: Filename
// is RFC 2047/2231 decoded but not sanitised, and ContentType is the
// sender's declared media type.
type AttachmentMeta struct {
	Filename    string
	ContentType string
}

// StreamAttachment hands fn the transfer-decoded body of attachment part
// partIndex of message uid in folder. partIndex is the 1-based leaf index
// Email/get reports as the attachment's part id.
//
// The message is fetched with BODY.PEEK[] from a read-only selection, so
// the download never sets \Seen, and the literal is parsed as it streams
// off the wire rather than buffered whole. uidvalidity is checked against
// a fresh SELECT under the same lock that runs the FETCH, so a concurrent
// request on this connection cannot switch folders between the check and
// the read; a mismatch returns ErrUIDValidityMismatch.
//
// fn runs while the connection lock is held and must not call back into
// this MailClient. If fn returns early without reading the whole body,
// the rest of the FETCH response is drained before the lock is released.
// Malformed MIME cancels FETCH and drops the connection for redial.
// fn's error is returned unchanged (possibly joined with a FETCH error).
func (m *MailClient) StreamAttachment(ctx context.Context, folder string, uidvalidity, uid uint32, partIndex int, fn func(AttachmentMeta, io.Reader) error) error {
	if uid == 0 || partIndex < 1 {
		return ErrAttachmentNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAlive(ctx); err != nil {
		return err
	}
	if err := m.selectFreshWithContextLocked(ctx, folder, true); err != nil {
		var imapErr *imap.Error
		if errors.As(err, &imapErr) && imapErr.Code == imap.ResponseCodeNonExistent {
			return fmt.Errorf("%w: %w", ErrAttachmentNotFound, err)
		}
		return err
	}
	if uidvalidity == 0 || m.currentUIDValidity != uidvalidity {
		return ErrUIDValidityMismatch
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var parseErr error
	err := m.withIMAPCancelLocked(fetchCtx, func() error {
		cmd := m.imap.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{{Peek: true}},
		})
		var callbackErr error
		streamErr := streamFetchedAttachment(cmd, partIndex, func(meta AttachmentMeta, body io.Reader) error {
			callbackErr = fn(meta, body)
			return callbackErr
		})
		if streamErr != nil && callbackErr == nil && !errors.Is(streamErr, ErrAttachmentNotFound) {
			// Closing via the cancellation watcher unblocks literal reads
			// while Close drains the command. A direct client.Close here
			// would deadlock waiting for that same drain.
			parseErr = streamErr
			cancel()
		}
		closeErr := cmd.Close()
		switch {
		case closeErr == nil:
			return streamErr
		case streamErr == nil || errors.Is(streamErr, ErrAttachmentNotFound):
			// A failed FETCH also yields no message data, so "not
			// found" would misreport a server or connection error.
			return fmt.Errorf("imap fetch: %w", closeErr)
		default:
			return errors.Join(streamErr, fmt.Errorf("imap fetch: %w", closeErr))
		}
	})
	if parseErr != nil && ctx.Err() == nil {
		// Keep the parser's cause instead of our cleanup cancellation.
		return parseErr
	}
	return err
}

func streamFetchedAttachment(cmd *imapclient.FetchCommand, partIndex int, fn func(AttachmentMeta, io.Reader) error) error {
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		for item := msg.Next(); item != nil; item = msg.Next() {
			section, ok := item.(imapclient.FetchItemDataBodySection)
			if !ok || section.Literal == nil {
				continue
			}
			return streamAttachmentPart(section.Literal, partIndex, fn)
		}
	}
	return ErrAttachmentNotFound
}

// streamAttachmentPart walks the raw message read from r to leaf part
// partIndex and hands its decoded body to fn. Parse failures are errors,
// matching parseDisplayParts: a message Email/get could not parse lists
// no attachments, so it has no part ids to download.
func streamAttachmentPart(r io.Reader, partIndex int, fn func(AttachmentMeta, io.Reader) error) error {
	mr, err := newMIMEStreamReader(r)
	if err != nil {
		return err
	}
	found := false
	err = walkLeafParts(mr, func(index int, part *mimePart) error {
		if index == partIndex {
			found = true
			_, meta, isAttachment := classifyPart(part.Header)
			if !isAttachment {
				return ErrAttachmentNotFound
			}
			if err := fn(meta, part.Body); err != nil {
				return err
			}
		}
		// The listing parses every part. Validate the rest even after the
		// target, so a malformed tail cannot complete a download whose
		// listing fell back to raw source. This also drains a target the
		// callback left unread without buffering it.
		if _, err := io.Copy(io.Discard, part.Body); err != nil {
			return fmt.Errorf("mail part body: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return ErrAttachmentNotFound
	}
	return nil
}

// walkLeafParts visits the leaf (non-multipart) parts of mr in document
// order, numbering them from 1. That number is the attachment part id:
// parseDisplayParts assigns it and StreamAttachment resolves it, and both
// go through this walker so they cannot disagree about which part an id
// names. A body visit leaves unread is skipped by the next NextPart.
//
// A part whose charset mimeReader cannot decode still comes back, with
// its bytes left in the original encoding. That is not fatal: failing
// here would drop the whole message to its raw source and lose every
// attachment on it. An unknown transfer encoding still is, since the
// bytes cannot be recovered.
func walkLeafParts(mr *mimeReader, visit func(index int, part *mimePart) error) error {
	for index := 1; ; index++ {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mail reader: %w", err)
		}
		if err := visit(index, part); err != nil {
			return err
		}
	}
}

// classifyPart parses a leaf part's Content-Type and Content-Disposition
// and reports its media type plus, when the part is a user-visible
// attachment, the metadata Email/get lists and StreamAttachment serves.
func classifyPart(h message.Header) (mediaType string, meta AttachmentMeta, isAttachment bool) {
	mediaType, typeParams := parseMediaHeader(h.Get("Content-Type"))
	disposition, dispositionParams := parseMediaHeader(h.Get("Content-Disposition"))
	if !isUserVisibleAttachmentPart(mediaType, typeParams, disposition, dispositionParams, h.Get("Content-ID")) {
		return mediaType, AttachmentMeta{}, false
	}
	name := dispositionParams["filename"]
	if name == "" {
		name = typeParams["name"]
	}
	return mediaType, AttachmentMeta{Filename: decodeHeader(name), ContentType: mediaType}, true
}

// parseMediaHeader parses a Content-Type or Content-Disposition value
// from untrusted mail. A malformed value is not fatal: the part keeps
// whatever media type mime.ParseMediaType recovered (possibly none) and
// has no parameters, the same as when the header is absent.
func parseMediaHeader(value string) (string, map[string]string) {
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil {
		return mediaType, nil
	}
	return mediaType, params
}
