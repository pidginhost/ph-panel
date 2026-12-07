// Package adapter — iMIP RSVP collaborators.
//
// InviteSource fetches the raw RFC 5322 bytes the methods.CalendarInvite
// / CalendarRsvp handlers parse for a VEVENT invitation. CalendarReplier
// emails the iCalendar REPLY (METHOD:REPLY) back to the organizer as a
// text/calendar attachment, using the session mailbox as the sender.

package adapter

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// InviteSource implements methods.InviteSource over the per-session
// MailClient and its slug map.
type InviteSource struct {
	get clientGetter
}

// NewInviteSource builds the production adapter.
func NewInviteSource(mc MailclientProvider) *InviteSource {
	return &InviteSource{get: providerGetter(mc)}
}

func newInviteSourceWithClient(client MailClientI, slugs *slugMap) *InviteSource {
	return &InviteSource{get: staticGetter(client, slugs)}
}

// RawMessage resolves the mailbox slug, fetches the message without
// marking it seen, validates the mailbox generation stamped into the
// Email id, and returns its raw envelope bytes.
func (s *InviteSource) RawMessage(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32) ([]byte, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	mc, slugs, err := s.get(ctx)
	if err != nil {
		return nil, err
	}
	folder, ok := slugs.Resolve(mailboxID)
	if !ok {
		return nil, ErrUnknownMailbox
	}
	msg, err := mc.FetchMessage(ctx, folder, uid, false)
	if err != nil {
		return nil, fmt.Errorf("mail/adapter: fetch message: %w", err)
	}
	name, currentUV, hasFolder := mc.CurrentFolder()
	if !hasFolder || name != folder {
		return nil, fmt.Errorf("mail/adapter: folder %q not selected after fetch", folder)
	}
	if currentUV != uidvalidity {
		return nil, ErrUIDValidityMismatch
	}
	if msg == nil || len(msg.Raw) == 0 {
		return nil, errors.New("mail/adapter: message has no raw envelope")
	}
	return msg.Raw, nil
}

// CalendarReplier implements methods.CalendarReplySender. It sends the
// iCalendar REPLY as a text/calendar attachment with a short text body
// so non-calendaring clients still see a readable message.
type CalendarReplier struct {
	get clientGetter
}

// NewCalendarReplier builds the production adapter.
func NewCalendarReplier(mc MailclientProvider) *CalendarReplier {
	return &CalendarReplier{get: providerGetter(mc)}
}

func newCalendarReplierWithClient(client MailClientI, slugs *slugMap) *CalendarReplier {
	return &CalendarReplier{get: staticGetter(client, slugs)}
}

// SendReply emails ics (METHOD:REPLY) to the organizer.
func (r *CalendarReplier) SendReply(ctx context.Context, accountID uuid.UUID, to, subject string, ics []byte) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	if to == "" {
		return errors.New("mail/adapter: reply has no organizer address")
	}
	if len(ics) == 0 {
		return errors.New("mail/adapter: reply has no calendar payload")
	}
	mc, _, err := r.get(ctx)
	if err != nil {
		return err
	}
	// The RSVP reply needs no Sent-folder id back, so the SentCopy is ignored.
	_, err = mc.Send(ctx, mailclient.SendOptions{
		To:      []string{to},
		Subject: subject,
		Body:    "This message contains a calendar invitation response.",
		Attachments: []mailclient.SendAttachment{{
			Filename:    "invite.ics",
			ContentType: "text/calendar; method=REPLY; charset=utf-8",
			Body:        ics,
		}},
	})
	return err
}
