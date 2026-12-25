package imip

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	ical "github.com/emersion/go-ical"
)

// inviteMessage builds a minimal multipart/mixed RFC 5322 message whose
// second part is the text/calendar REQUEST.
func inviteMessage(t *testing.T, method, ics string) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("From: Alice <alice@example.org>\r\n")
	b.WriteString("To: bob@example.net\r\n")
	b.WriteString("Subject: Invitation\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n")
	b.WriteString("--b1\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString("You are invited.\r\n")
	b.WriteString("--b1\r\n")
	b.WriteString("Content-Type: text/calendar; method=" + method + "; charset=utf-8\r\n\r\n")
	b.WriteString(ics)
	b.WriteString("\r\n--b1--\r\n")
	return b.Bytes()
}

const requestICS = "BEGIN:VCALENDAR\r\n" +
	"VERSION:2.0\r\n" +
	"PRODID:-//Test//EN\r\n" +
	"METHOD:REQUEST\r\n" +
	"BEGIN:VEVENT\r\n" +
	"UID:evt-123@example.org\r\n" +
	"SEQUENCE:2\r\n" +
	"SUMMARY:Sprint review\r\n" +
	"LOCATION:Room 5\r\n" +
	"DESCRIPTION:Quarterly sync\r\n" +
	"DTSTART:20260610T140000Z\r\n" +
	"DTEND:20260610T150000Z\r\n" +
	"ORGANIZER;CN=Alice:mailto:alice@example.org\r\n" +
	"ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION:mailto:bob@example.net\r\n" +
	"ATTENDEE;PARTSTAT=ACCEPTED:mailto:carol@example.net\r\n" +
	"END:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

func TestParseInviteExtractsFields(t *testing.T) {
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", requestICS))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	if inv.UID != "evt-123@example.org" {
		t.Errorf("UID = %q", inv.UID)
	}
	if inv.Summary != "Sprint review" || inv.Location != "Room 5" {
		t.Errorf("summary/location wrong: %+v", inv)
	}
	if inv.Organizer != "alice@example.org" || inv.OrganizerName != "Alice" {
		t.Errorf("organizer wrong: %q %q", inv.Organizer, inv.OrganizerName)
	}
	if inv.Sequence != 2 {
		t.Errorf("sequence = %d", inv.Sequence)
	}
	want := time.Date(2026, 6, 10, 14, 0, 0, 0, time.UTC)
	if !inv.Start.Equal(want) {
		t.Errorf("start = %v, want %v", inv.Start, want)
	}
	if len(inv.Attendees) != 2 || inv.Attendees[0].Email != "bob@example.net" {
		t.Fatalf("attendees wrong: %+v", inv.Attendees)
	}
	if inv.Attendees[0].PartStat != "NEEDS-ACTION" {
		t.Errorf("attendee partstat = %q", inv.Attendees[0].PartStat)
	}
}

func TestParseInviteRejectsNonRequestAndMissing(t *testing.T) {
	replyICS := strings.Replace(requestICS, "METHOD:REQUEST", "METHOD:REPLY", 1)
	if _, err := ParseInvite(inviteMessage(t, "REPLY", replyICS)); !errors.Is(err, ErrNotRequest) {
		t.Fatalf("REPLY method: want ErrNotRequest, got %v", err)
	}

	plain := []byte("From: a@b.c\r\nSubject: hi\r\nContent-Type: text/plain\r\n\r\nno calendar here\r\n")
	if _, err := ParseInvite(plain); !errors.Is(err, ErrNoInvite) {
		t.Fatalf("plain message: want ErrNoInvite, got %v", err)
	}

	badOrganizer := strings.Replace(requestICS, "ORGANIZER;CN=Alice:mailto:alice@example.org", "ORGANIZER;CN=Alice:mailto:", 1)
	if _, err := ParseInvite(inviteMessage(t, "REQUEST", badOrganizer)); !errors.Is(err, ErrMalformedInvite) {
		t.Fatalf("empty organizer: want ErrMalformedInvite, got %v", err)
	}
}

func TestBuildReplyRoundTrips(t *testing.T) {
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", requestICS))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	ics, err := BuildReply(inv, "bob@example.net", "Bob", PartStatAccepted)
	if err != nil {
		t.Fatalf("BuildReply: %v", err)
	}

	cal, err := ical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if m, _ := cal.Props.Text(ical.PropMethod); m != "REPLY" {
		t.Errorf("reply METHOD = %q", m)
	}
	events := cal.Events()
	if len(events) != 1 {
		t.Fatalf("want one VEVENT, got %d", len(events))
	}
	ev := events[0]
	if uid, _ := ev.Props.Text(ical.PropUID); uid != inv.UID {
		t.Errorf("reply UID = %q, want %q", uid, inv.UID)
	}
	atts := ev.Props.Values(ical.PropAttendee)
	if len(atts) != 1 {
		t.Fatalf("reply must carry exactly one ATTENDEE, got %d", len(atts))
	}
	if got := addressFromCalAddress(atts[0].Value); got != "bob@example.net" {
		t.Errorf("reply attendee = %q", got)
	}
	if ps := atts[0].Params.Get(ical.ParamParticipationStatus); ps != "ACCEPTED" {
		t.Errorf("reply PARTSTAT = %q", ps)
	}
	if org := ev.Props.Get(ical.PropOrganizer); org == nil ||
		addressFromCalAddress(org.Value) != "alice@example.org" {
		t.Errorf("reply organizer wrong: %+v", org)
	}
}

func TestBuildCalendarObjectStoresEventWithoutMethod(t *testing.T) {
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", requestICS))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	ics, err := BuildCalendarObject(inv, "bob@example.net", PartStatAccepted)
	if err != nil {
		t.Fatalf("BuildCalendarObject: %v", err)
	}
	cal, err := ical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m, _ := cal.Props.Text(ical.PropMethod); m != "" {
		t.Errorf("stored event must not carry a METHOD, got %q", m)
	}
	ev := cal.Events()[0]
	if uid, _ := ev.Props.Text(ical.PropUID); uid != inv.UID {
		t.Errorf("stored UID = %q", uid)
	}
	if s, _ := ev.Props.Text(ical.PropSummary); s != "Sprint review" {
		t.Errorf("stored summary = %q", s)
	}
	att := ev.Props.Get(ical.PropAttendee)
	if att == nil || att.Params.Get(ical.ParamParticipationStatus) != "ACCEPTED" {
		t.Errorf("stored attendee partstat wrong: %+v", att)
	}
	if atts := ev.Props.Values(ical.PropAttendee); len(atts) != 2 {
		t.Fatalf("stored event should preserve invite attendees, got %d", len(atts))
	}
}

func TestBuildCalendarObjectPreservesAllDayAndRecurrence(t *testing.T) {
	allDayICS := "BEGIN:VCALENDAR\r\n" +
		"VERSION:2.0\r\n" +
		"PRODID:-//Test//EN\r\n" +
		"METHOD:REQUEST\r\n" +
		"BEGIN:VTIMEZONE\r\nTZID:Europe/Bucharest\r\n" +
		"BEGIN:STANDARD\r\nDTSTART:20251026T040000\r\n" +
		"TZOFFSETFROM:+0300\r\nTZOFFSETTO:+0200\r\nTZNAME:EET\r\n" +
		"END:STANDARD\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\n" +
		"UID:all-day@example.org\r\n" +
		"SUMMARY:Holiday\r\n" +
		"DTSTART;VALUE=DATE:20260612\r\n" +
		"DTEND;VALUE=DATE:20260613\r\n" +
		"RRULE:FREQ=YEARLY;COUNT=2\r\n" +
		"ORGANIZER;CN=Alice:mailto:alice@example.org\r\n" +
		"ATTENDEE;CN=Bob;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:bob@example.net\r\n" +
		"ATTENDEE;CN=Carol;PARTSTAT=ACCEPTED:mailto:carol@example.net\r\n" +
		"END:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", allDayICS))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	ics, err := BuildCalendarObject(inv, "bob@example.net", PartStatAccepted)
	if err != nil {
		t.Fatalf("BuildCalendarObject: %v", err)
	}
	cal, err := ical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m, _ := cal.Props.Text(ical.PropMethod); m != "" {
		t.Errorf("stored event must not carry a METHOD, got %q", m)
	}
	timezones := 0
	for _, child := range cal.Children {
		if child.Name == ical.CompTimezone {
			timezones++
		}
	}
	if timezones != 1 {
		t.Fatalf("stored event should preserve VTIMEZONE, got %d", timezones)
	}
	ev := cal.Events()[0]
	start := ev.Props.Get(ical.PropDateTimeStart)
	if start == nil || start.Params.Get(ical.ParamValue) != string(ical.ValueDate) || start.Value != "20260612" {
		t.Fatalf("all-day DTSTART not preserved: %+v", start)
	}
	if rrule := ev.Props.Get(ical.PropRecurrenceRule); rrule == nil || rrule.Value != "FREQ=YEARLY;COUNT=2" {
		t.Fatalf("RRULE not preserved: %+v", rrule)
	}
	atts := ev.Props.Values(ical.PropAttendee)
	if len(atts) != 2 {
		t.Fatalf("attendees not preserved: %+v", atts)
	}
	for _, att := range atts {
		switch addressFromCalAddress(att.Value) {
		case "bob@example.net":
			if ps := att.Params.Get(ical.ParamParticipationStatus); ps != PartStatAccepted {
				t.Fatalf("bob PARTSTAT = %q", ps)
			}
			if rsvp := att.Params.Get(ical.ParamRSVP); rsvp != "FALSE" {
				t.Fatalf("bob RSVP = %q", rsvp)
			}
		case "carol@example.net":
			if ps := att.Params.Get(ical.ParamParticipationStatus); ps != PartStatAccepted {
				t.Fatalf("carol PARTSTAT = %q", ps)
			}
		default:
			t.Fatalf("unexpected attendee: %+v", att)
		}
	}
}

func TestBuildReplyPreservesAllDayDateValues(t *testing.T) {
	allDayICS := strings.Replace(requestICS,
		"DTSTART:20260610T140000Z\r\nDTEND:20260610T150000Z",
		"DTSTART;VALUE=DATE:20260610\r\nDTEND;VALUE=DATE:20260611",
		1,
	)
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", allDayICS))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	ics, err := BuildReply(inv, "bob@example.net", "Bob", PartStatAccepted)
	if err != nil {
		t.Fatalf("BuildReply: %v", err)
	}
	cal, err := ical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	start := cal.Events()[0].Props.Get(ical.PropDateTimeStart)
	if start == nil || start.Params.Get(ical.ParamValue) != string(ical.ValueDate) || start.Value != "20260610" {
		t.Fatalf("reply all-day DTSTART not preserved: %+v", start)
	}
}

func TestBuildReplyRejectsBadPartStat(t *testing.T) {
	inv := Invite{UID: "u", Organizer: "a@b.c", Start: time.Unix(1, 0).UTC()}
	if _, err := BuildReply(inv, "x@y.z", "", "MAYBE"); err == nil {
		t.Fatal("want error for unsupported PARTSTAT")
	}
	if _, err := BuildReply(inv, "", "", PartStatAccepted); err == nil {
		t.Fatal("want error for empty attendee")
	}
}

func TestParseInviteReadsOutlookTimezone(t *testing.T) {
	ics := strings.NewReplacer(
		"DTSTART:20260610T140000Z", "DTSTART;TZID=GTB Standard Time:20260610T170000",
		"DTEND:20260610T150000Z", `DTEND;TZID="GTB Standard Time":20260610T180000`,
	).Replace(requestICS)
	inv, err := ParseInvite(inviteMessage(t, "REQUEST", ics))
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	if got := inv.Start.UTC().Format(time.RFC3339); got != "2026-06-10T14:00:00Z" {
		t.Errorf("start = %s", got)
	}
	if got := inv.End.UTC().Format(time.RFC3339); got != "2026-06-10T15:00:00Z" {
		t.Errorf("end = %s", got)
	}
}
