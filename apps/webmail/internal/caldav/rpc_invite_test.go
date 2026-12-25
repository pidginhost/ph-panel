package caldav

import (
	"context"
	"testing"

	goical "github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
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

func inviteICS(uid, organizer, sequence string) string {
	body := "BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260612T090000Z\r\n"
	if organizer != "" {
		body += "ORGANIZER;CN=X:" + organizer + "\r\n"
	}
	if sequence != "" {
		body += "SEQUENCE:" + sequence + "\r\n"
	}
	return ics(body + "END:VEVENT\r\n")
}

// Anyone who knows a UID can mail an invitation that carries it, so only the
// organizer of the stored event may replace or remove it.
func TestInviteWriterTouchesOnlyTheOrganizersEvent(t *testing.T) {
	const uid = "evt-42@example.org"
	const alice = "mailto:alice@example.org"
	for _, tc := range []struct {
		name, stored, invite string
		want                 bool
	}{
		{"same organizer", inviteICS(uid, "MAILTO:Alice@Example.org", "1"), inviteICS(uid, alice, "1"), true},
		{"newer sequence", inviteICS(uid, alice, ""), inviteICS(uid, alice, "2"), true},
		{"older sequence", inviteICS(uid, alice, "2"), inviteICS(uid, alice, "1"), false},
		{"other organizer", inviteICS(uid, alice, "1"), inviteICS(uid, "mailto:mallory@example.net", "9"), false},
		{"own event without organizer", inviteICS(uid, "", ""), inviteICS(uid, alice, "9"), false},
		{"both without organizer", inviteICS(uid, "", ""), inviteICS(uid, "", ""), false},
		{"own event as organizer", inviteICS(uid, "mailto:owner@example.net", ""), inviteICS(uid, "mailto:owner@example.net", "9"), false},
		{"other UID", inviteICS("evt-43@example.org", alice, ""), inviteICS(uid, alice, "9"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := eventSession()
			be := &fakeEventBackend{getObj: &wcaldav.CalendarObject{ETag: "v7", Data: decodeICS(t, tc.stored)}}
			w := NewInviteWriter(be, revealWith(sess, "pw"), staticSession(sess))

			removeErr := w.RemoveEvent(t.Context(), []byte(tc.invite))
			writeErr := w.WriteAcceptedEvent(t.Context(), []byte(tc.invite))

			if !tc.want {
				require.ErrorIs(t, removeErr, methods.ErrCalendarUnchanged)
				require.ErrorIs(t, writeErr, methods.ErrCalendarUnchanged)
				assert.Empty(t, be.deleted)
				assert.Empty(t, be.putCals)
				return
			}
			require.NoError(t, removeErr)
			require.NoError(t, writeErr)
			path := be.panelResourcePath(sess.EmailAccountID, DefaultCalendarSlug, inviteResourceID(uid)+".ics")
			assert.Equal(t, []string{path}, be.deleted)
			assert.Equal(t, []webdav.ConditionalMatch{`"v7"`}, be.delMatch)
			require.Len(t, be.putOpts, 1)
			assert.Equal(t, webdav.ConditionalMatch(`"v7"`), be.putOpts[0].IfMatch)
		})
	}
}

func TestInviteWriterWithoutStoredEvent(t *testing.T) {
	sess := eventSession()
	invite := []byte(inviteICS("evt-42@example.org", "mailto:alice@example.org", ""))
	be := &fakeEventBackend{getErr: davNotFound("event")}
	w := NewInviteWriter(be, revealWith(sess, "pw"), staticSession(sess))

	require.NoError(t, w.RemoveEvent(t.Context(), invite))
	assert.Empty(t, be.deleted)
	require.NoError(t, w.WriteAcceptedEvent(t.Context(), invite))
	require.Len(t, be.putOpts, 1)
	assert.Equal(t, webdav.ConditionalMatch("*"), be.putOpts[0].IfNoneMatch)

	be.getErr = davBadRequest("no")
	require.Error(t, w.RemoveEvent(t.Context(), invite))
	require.Error(t, w.WriteAcceptedEvent(t.Context(), invite))
	assert.Len(t, be.putOpts, 1)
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
