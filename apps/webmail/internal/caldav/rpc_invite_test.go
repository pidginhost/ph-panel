package caldav

import (
	"context"
	"testing"

	goical "github.com/emersion/go-ical"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

const acceptedEventICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//T//EN\r\n" +
	"BEGIN:VEVENT\r\nUID:evt-42@example.org\r\nDTSTAMP:20260101T000000Z\r\n" +
	"DTSTART:20260612T090000Z\r\nDTEND:20260612T091500Z\r\nSUMMARY:Standup\r\n" +
	"END:VEVENT\r\nEND:VCALENDAR\r\n"

func TestInviteWriterPutsEventIntoDefaultCalendar(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{}
	w := NewInviteWriter(be, revealWith(sess, "pw"), staticSession(sess))

	if err := w.WriteAcceptedEvent(context.Background(), []byte(acceptedEventICS)); err != nil {
		t.Fatalf("WriteAcceptedEvent: %v", err)
	}
	if len(be.putCals) != 1 {
		t.Fatalf("want one PUT, got %d", len(be.putCals))
	}
	events := be.putCals[0].Events()
	if len(events) != 1 {
		t.Fatalf("stored calendar has %d events", len(events))
	}
	if uid, _ := events[0].Props.Text(goical.PropUID); uid != "evt-42@example.org" {
		t.Errorf("stored UID = %q", uid)
	}
}

func TestInviteWriterRemovesAcceptedEvent(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{}
	w := NewInviteWriter(be, revealWith(sess, "pw"), staticSession(sess))
	if err := w.RemoveEvent(context.Background(), " evt-42@example.org "); err != nil {
		t.Fatalf("RemoveEvent: %v", err)
	}
	want := be.panelResourcePath(sess.EmailAccountID, DefaultCalendarSlug, inviteResourceID("evt-42@example.org")+".ics")
	if len(be.deleted) != 1 || be.deleted[0] != want {
		t.Fatalf("deleted %v, want %s", be.deleted, want)
	}

	be.delErr = davNotFound("event")
	if err := w.RemoveEvent(context.Background(), "never-accepted"); err != nil {
		t.Fatalf("an event that is not stored is no error: %v", err)
	}
	be.delErr = davBadRequest("no")
	if err := w.RemoveEvent(context.Background(), "evt"); err == nil {
		t.Fatal("other failures must be reported")
	}
}

func TestInviteWriterDeterministicResourceID(t *testing.T) {
	const uid = "evt-42@example.org"
	first := inviteResourceID(uid)
	second := inviteResourceID(uid)
	if first != second {
		t.Fatal("resource id must be stable for a UID")
	}
	if inviteResourceID("a") == inviteResourceID("b") {
		t.Fatal("distinct UIDs must not collide")
	}
}

func TestInviteWriterRejectsCalendarWithoutEvent(t *testing.T) {
	sess := eventSession()
	w := NewInviteWriter(&fakeEventBackend{}, revealWith(sess, "pw"), staticSession(sess))
	empty := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//T//EN\r\nEND:VCALENDAR\r\n"
	if err := w.WriteAcceptedEvent(context.Background(), []byte(empty)); err == nil {
		t.Fatal("want error for calendar with no VEVENT")
	}
}

func TestInviteWriterUnauthenticated(t *testing.T) {
	w := NewInviteWriter(
		&fakeEventBackend{},
		revealWith(eventSession(), "pw"),
		func(context.Context) (session.Session, bool) { return session.Session{}, false },
	)
	if err := w.WriteAcceptedEvent(context.Background(), []byte(acceptedEventICS)); err == nil {
		t.Fatal("want unauthenticated error without a session")
	}
}
