// Package mail wraps mailclient.MailClient with domain-typed
// signatures so other domain packages and the http layer don't see
// the raw IMAP library. Behaviour preservation rule: this wrapper
// must not change IMAP wire behaviour; it only translates types
// between the IMAP-flavoured mailclient.ThreadingHeader and the
// domain mail.Header.
package mail

import (
	"context"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// Client is the narrow surface domain code consumes. It exists so
// callers can be tested against a fake without spinning up an IMAP
// server. The Service type below is the production implementation
// backed by mailclient.MailClient.
type Client interface {
	FetchHeadersForThreading(ctx context.Context, mailbox string, uidFrom, uidTo uint32) ([]Header, error)
	AppendDraft(ctx context.Context, raw []byte) (uid uint32, uidvalidity uint32, err error)
	DeleteDraftUID(ctx context.Context, uid, uidvalidity uint32) error
	CurrentFolder() (name string, uidvalidity uint32, ok bool)
}

type mailClient interface {
	FetchHeadersForThreading(ctx context.Context, mailbox string, uidFrom, uidTo uint32) ([]mailclient.ThreadingHeader, error)
	AppendDraft(ctx context.Context, raw []byte) (uid uint32, uidvalidity uint32, err error)
	DeleteDraftUID(ctx context.Context, uid, expectedUIDValidity uint32) error
	CurrentFolder() (name string, uidvalidity uint32, ok bool)
}

// Service is the production Client implementation. It owns nothing
// of its own -- every call delegates straight to the wrapped
// mailclient. Threading-header translation is the only real work.
type Service struct {
	mc mailClient
}

// New returns a Service wrapping the given mailclient. The
// MailClient lifecycle stays with the caller; Service does not
// close it.
func New(mc *mailclient.MailClient) *Service {
	return &Service{mc: mc}
}

// FetchHeadersForThreading delegates to mailclient and translates
// each ThreadingHeader into a domain Header. The shape is
// identical; the translation keeps the IMAP type from leaking out.
func (s *Service) FetchHeadersForThreading(ctx context.Context, mailbox string, uidFrom, uidTo uint32) ([]Header, error) {
	raws, err := s.mc.FetchHeadersForThreading(ctx, mailbox, uidFrom, uidTo)
	if err != nil {
		return nil, err
	}
	out := make([]Header, 0, len(raws))
	for _, r := range raws {
		out = append(out, headerFromClient(r))
	}
	return out, nil
}

func headerFromClient(r mailclient.ThreadingHeader) Header {
	return Header{
		UID:        r.UID,
		MessageID:  r.MessageID,
		InReplyTo:  r.InReplyTo,
		References: r.References,
		Subject:    r.Subject,
		Date:       r.Date,
		From:       r.From,
	}
}

// AppendDraft delegates straight to mailclient. The returned
// (uid, uidvalidity) pair is what callers persist alongside the
// draft row in Postgres so a subsequent open can find the IMAP
// message again.
func (s *Service) AppendDraft(ctx context.Context, raw []byte) (uint32, uint32, error) {
	return s.mc.AppendDraft(ctx, raw)
}

// DeleteDraftUID delegates straight to mailclient.
func (s *Service) DeleteDraftUID(ctx context.Context, uid, uidvalidity uint32) error {
	return s.mc.DeleteDraftUID(ctx, uid, uidvalidity)
}

// CurrentFolder delegates straight to mailclient.
func (s *Service) CurrentFolder() (string, uint32, bool) {
	return s.mc.CurrentFolder()
}
