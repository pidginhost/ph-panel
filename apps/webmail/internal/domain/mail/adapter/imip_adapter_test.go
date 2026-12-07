package adapter

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

func TestInviteSourceReturnsRawEnvelope(t *testing.T) {
	client := &fakeMailClient{
		messageByUID:      map[uint32]*mailclient.Message{7: {UID: 7, Raw: []byte("RAW BYTES")}},
		uidValidityByName: map[string]uint32{"Work": 11},
	}
	slugs := newSlugMap()
	slugs.Set(slugFor("Work"), "Work")
	src := newInviteSourceWithClient(client, slugs)

	raw, err := src.RawMessage(context.Background(), uuid.New(), slugFor("Work"), 7, 11)
	if err != nil {
		t.Fatalf("RawMessage: %v", err)
	}
	if string(raw) != "RAW BYTES" {
		t.Fatalf("raw = %q", raw)
	}
}

func TestInviteSourceUnknownMailbox(t *testing.T) {
	src := newInviteSourceWithClient(&fakeMailClient{}, newSlugMap())
	if _, err := src.RawMessage(context.Background(), uuid.New(), "mbox-nope", 1, 1); err != ErrUnknownMailbox {
		t.Fatalf("want ErrUnknownMailbox, got %v", err)
	}
}

func TestInviteSourceRejectsUIDValidityMismatch(t *testing.T) {
	client := &fakeMailClient{
		messageByUID:      map[uint32]*mailclient.Message{7: {UID: 7, Raw: []byte("RAW BYTES")}},
		uidValidityByName: map[string]uint32{"Work": 11},
	}
	slugs := newSlugMap()
	slugs.Set(slugFor("Work"), "Work")
	src := newInviteSourceWithClient(client, slugs)

	_, err := src.RawMessage(context.Background(), uuid.New(), slugFor("Work"), 7, 99)
	if !errors.Is(err, ErrUIDValidityMismatch) {
		t.Fatalf("want ErrUIDValidityMismatch, got %v", err)
	}
}

func TestCalendarReplierSendsCalendarAttachment(t *testing.T) {
	client := &fakeMailClient{}
	replier := newCalendarReplierWithClient(client, newSlugMap())

	err := replier.SendReply(context.Background(), uuid.New(), "alice@example.org",
		"Accepted: Standup", []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"))
	if err != nil {
		t.Fatalf("SendReply: %v", err)
	}
	if len(client.sentInvocations) != 1 {
		t.Fatalf("want one send, got %d", len(client.sentInvocations))
	}
	opts := client.sentInvocations[0]
	if len(opts.To) != 1 || opts.To[0] != "alice@example.org" {
		t.Fatalf("recipient wrong: %+v", opts.To)
	}
	if len(opts.Attachments) != 1 {
		t.Fatalf("want one attachment, got %d", len(opts.Attachments))
	}
	att := opts.Attachments[0]
	if !strings.Contains(att.ContentType, "text/calendar") ||
		!strings.Contains(att.ContentType, "method=REPLY") {
		t.Fatalf("attachment content-type wrong: %q", att.ContentType)
	}
}

func TestCalendarReplierRejectsEmptyInputs(t *testing.T) {
	replier := newCalendarReplierWithClient(&fakeMailClient{}, newSlugMap())
	if err := replier.SendReply(context.Background(), uuid.New(), "", "s", []byte("x")); err == nil {
		t.Fatal("want error for empty organizer")
	}
	if err := replier.SendReply(context.Background(), uuid.New(), "a@b.c", "s", nil); err == nil {
		t.Fatal("want error for empty ics")
	}
}
