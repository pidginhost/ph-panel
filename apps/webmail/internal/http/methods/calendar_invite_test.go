package methods

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

const inviteEmailID = "m:mbox-inbox:42:7"

func inviteRaw() []byte {
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//T//EN\r\nMETHOD:REQUEST\r\n" +
		"BEGIN:VEVENT\r\nUID:evt-9@x\r\nSUMMARY:Standup\r\n" +
		"DTSTART:20260612T090000Z\r\nDTEND:20260612T091500Z\r\n" +
		"ORGANIZER;CN=Alice:mailto:alice@example.org\r\n" +
		"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:bob@example.net\r\n" +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
	var b []byte
	b = append(b, []byte("From: Alice <alice@example.org>\r\nTo: bob@example.net\r\n"+
		"Subject: Invite\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\n"+
		"Content-Type: text/calendar; method=REQUEST\r\n\r\n")...)
	b = append(b, []byte(ics)...)
	b = append(b, []byte("\r\n--b--\r\n")...)
	return b
}

type fakeInviteSource struct {
	raw []byte
	err error
}

func (f *fakeInviteSource) RawMessage(_ context.Context, _ uuid.UUID, _ string, _, _ uint32) ([]byte, error) {
	return f.raw, f.err
}

type fakeReplySender struct {
	to      string
	subject string
	ics     []byte
	err     error
	calls   int
}

func (f *fakeReplySender) SendReply(_ context.Context, _ uuid.UUID, to, subject string, ics []byte) error {
	f.calls++
	f.to, f.subject, f.ics = to, subject, ics
	return f.err
}

type fakeInviteWriter struct {
	calls   int
	ics     []byte
	removed []string
	err     error
}

func (f *fakeInviteWriter) RemoveEvent(_ context.Context, ics []byte) error {
	f.removed = append(f.removed, string(ics))
	return f.err
}

func (f *fakeInviteWriter) WriteAcceptedEvent(_ context.Context, ics []byte) error {
	f.calls++
	f.ics = ics
	return f.err
}

func inviteSession(t *testing.T) context.Context {
	t.Helper()
	return contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "bob@example.net",
	})
}

func TestCalendarInviteReturnsCard(t *testing.T) {
	h := CalendarInvite(&fakeInviteSource{raw: inviteRaw()})
	res, err := h(inviteSession(t), json.RawMessage(`{"email_id":"`+inviteEmailID+`"}`))
	if err != nil {
		t.Fatalf("CalendarInvite: %v", err)
	}
	out := res.(CalendarInviteOut)
	if !out.Found || out.Summary != "Standup" || out.Organizer != "alice@example.org" {
		t.Fatalf("invite card wrong: %+v", out)
	}
	if out.YourPartStat != "NEEDS-ACTION" {
		t.Errorf("your part stat = %q", out.YourPartStat)
	}
}

func TestCalendarInviteFoundFalseWhenNoInvite(t *testing.T) {
	plain := []byte("From: a@b.c\r\nSubject: hi\r\nContent-Type: text/plain\r\n\r\nno invite\r\n")
	h := CalendarInvite(&fakeInviteSource{raw: plain})
	res, err := h(inviteSession(t), json.RawMessage(`{"email_id":"`+inviteEmailID+`"}`))
	if err != nil {
		t.Fatalf("CalendarInvite: %v", err)
	}
	if res.(CalendarInviteOut).Found {
		t.Fatal("expected Found=false for a non-invite message")
	}
}

func TestCalendarRsvpAcceptSendsReplyAndWritesEvent(t *testing.T) {
	sender := &fakeReplySender{}
	writer := &fakeInviteWriter{}
	h := CalendarRsvp(CalendarRsvpDeps{
		Source: &fakeInviteSource{raw: inviteRaw()},
		Reply:  sender,
		Writer: writer,
	})
	res, err := h(inviteSession(t),
		json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"accepted"}`))
	if err != nil {
		t.Fatalf("CalendarRsvp: %v", err)
	}
	out := res.(CalendarRsvpOut)
	if !out.OK || out.PartStat != "accepted" {
		t.Fatalf("rsvp out wrong: %+v", out)
	}
	if sender.calls != 1 || sender.to != "alice@example.org" {
		t.Fatalf("reply not sent to organizer: %+v", sender)
	}
	if writer.calls != 1 {
		t.Fatalf("event not written on accept: %d", writer.calls)
	}
}

func TestCalendarRsvpDeclineRemovesEarlierAcceptedEvent(t *testing.T) {
	sender := &fakeReplySender{}
	writer := &fakeInviteWriter{}
	h := CalendarRsvp(CalendarRsvpDeps{Source: &fakeInviteSource{raw: inviteRaw()}, Reply: sender, Writer: writer})
	rsvp := func(partStat string) error {
		_, err := h(inviteSession(t), json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"`+partStat+`"}`))
		return err
	}
	if err := rsvp("tentative"); err != nil {
		t.Fatalf("tentative: %v", err)
	}
	if len(writer.removed) != 0 {
		t.Fatalf("tentative removed %v", writer.removed)
	}
	if err := rsvp("declined"); err != nil {
		t.Fatalf("declined: %v", err)
	}
	if len(writer.removed) != 1 || !strings.Contains(writer.removed[0], "UID:evt-9@x\r\n") {
		t.Fatalf("decline removed %v", writer.removed)
	}
	writer.err = errors.New("agent down")
	if err := rsvp("declined"); err == nil {
		t.Fatal("a failed removal must be reported")
	}
}

func TestCalendarRsvpDeclineSkipsCalendarWrite(t *testing.T) {
	sender := &fakeReplySender{}
	writer := &fakeInviteWriter{}
	h := CalendarRsvp(CalendarRsvpDeps{
		Source: &fakeInviteSource{raw: inviteRaw()},
		Reply:  sender,
		Writer: writer,
	})
	if _, err := h(inviteSession(t),
		json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"declined"}`)); err != nil {
		t.Fatalf("CalendarRsvp: %v", err)
	}
	if sender.calls != 1 {
		t.Fatalf("decline must still email the organizer: %d", sender.calls)
	}
	if writer.calls != 0 {
		t.Fatalf("decline must not write to the calendar: %d", writer.calls)
	}
}

func TestCalendarRsvpRejectsBadPartStat(t *testing.T) {
	h := CalendarRsvp(CalendarRsvpDeps{
		Source: &fakeInviteSource{raw: inviteRaw()},
		Reply:  &fakeReplySender{},
		Writer: &fakeInviteWriter{},
	})
	_, err := h(inviteSession(t),
		json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"maybe"}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("want 400 problem, got %v", err)
	}
}

func TestCalendarRsvpReplyFailureIsAnError(t *testing.T) {
	sender := &fakeReplySender{err: errors.New("smtp down")}
	writer := &fakeInviteWriter{}
	h := CalendarRsvp(CalendarRsvpDeps{
		Source: &fakeInviteSource{raw: inviteRaw()},
		Reply:  sender,
		Writer: writer,
	})
	_, err := h(inviteSession(t),
		json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"accepted"}`))
	if err == nil {
		t.Fatal("reply send failure must surface as an error")
	}
	if writer.calls != 0 {
		t.Fatalf("must not write calendar when reply failed: %d", writer.calls)
	}
}

func TestCalendarRsvpCalendarWriteFailureIsAnError(t *testing.T) {
	sender := &fakeReplySender{}
	writer := &fakeInviteWriter{err: errors.New("caldav down")}
	h := CalendarRsvp(CalendarRsvpDeps{
		Source: &fakeInviteSource{raw: inviteRaw()},
		Reply:  sender,
		Writer: writer,
	})
	_, err := h(inviteSession(t),
		json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"accepted"}`))
	if err == nil {
		t.Fatal("calendar write failure must surface as an error")
	}
	if writer.calls != 1 {
		t.Fatalf("calendar write calls=%d, want 1", writer.calls)
	}
	if sender.calls != 1 {
		t.Fatalf("reply must be sent before calendar write: %d", sender.calls)
	}
}

// The reply is out, so a calendar the invitation may not change is no error.
func TestCalendarRsvpReportsUnchangedCalendar(t *testing.T) {
	for _, partStat := range []string{"accepted", "declined"} {
		for _, writeErr := range []error{nil, ErrCalendarUnchanged} {
			sender := &fakeReplySender{}
			h := CalendarRsvp(CalendarRsvpDeps{
				Source: &fakeInviteSource{raw: inviteRaw()}, Reply: sender, Writer: &fakeInviteWriter{err: writeErr},
			})
			res, err := h(inviteSession(t), json.RawMessage(`{"email_id":"`+inviteEmailID+`","part_stat":"`+partStat+`"}`))
			if err != nil {
				t.Fatalf("%s: %v", partStat, err)
			}
			want := CalendarRsvpOut{OK: true, PartStat: partStat, CalendarUnchanged: writeErr != nil}
			if res != want || sender.calls != 1 {
				t.Fatalf("got %+v after %d replies, want %+v", res, sender.calls, want)
			}
		}
	}
}
