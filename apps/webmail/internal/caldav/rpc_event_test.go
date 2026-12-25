package caldav

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	goical "github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

func decodeICS(t *testing.T, ics string) *goical.Calendar {
	t.Helper()
	cal, err := goical.NewDecoder(strings.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode ics: %v", err)
	}
	return cal
}

func encodeICSCalendar(t *testing.T, cal *goical.Calendar) string {
	t.Helper()
	var b strings.Builder
	if err := goical.NewEncoder(&b).Encode(cal); err != nil {
		t.Fatalf("encode ics: %v", err)
	}
	return b.String()
}

func ics(body string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n" + body + "END:VCALENDAR\r\n"
}

func objWith(ics string) *wcaldav.CalendarObject {
	return &wcaldav.CalendarObject{
		Path: "/dav/calendar/a_" + uuid.NewString() + "/calendars/default/e1.ics",
		ETag: `"v1"`,
	}
}

func expandObject(obj *wcaldav.CalendarObject, calendarID string, winStart, winEnd time.Time) []EventInstanceWire {
	list, _ := expandEvent(context.Background(), obj, calendarID, winStart, winEnd)
	return list
}

func win(t *testing.T, start, end string) (time.Time, time.Time) {
	t.Helper()
	s, err := time.Parse(time.RFC3339, start)
	if err != nil {
		t.Fatal(err)
	}
	e, err := time.Parse(time.RFC3339, end)
	if err != nil {
		t.Fatal(err)
	}
	return s, e
}

func TestExpandSingleEvent(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 1 {
		t.Fatalf("want 1 instance, got %d", len(got))
	}
	in := got[0]
	if in.RecurrenceKey != "master" || in.Summary != "Standup" || in.AllDay {
		t.Errorf("bad master instance: %+v", in)
	}
	if in.StartsAt != "2026-01-15T09:00:00Z" || in.EndsAt != "2026-01-15T10:00:00Z" {
		t.Errorf("bad times: %+v", in)
	}
	if in.EventID != "e1" || in.ETag != `"v1"` {
		t.Errorf("bad id/etag: %+v", in)
	}
}

func TestExpandRecurringDaily(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=3\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 3 {
		t.Fatalf("want 3 occurrences, got %d: %+v", len(got), got)
	}
	if got[0].RecurrenceKey != "master" {
		t.Errorf("first occurrence should be master: %+v", got[0])
	}
	for i, want := range []string{"2026-01-15T09:00:00Z", "2026-01-16T09:00:00Z", "2026-01-17T09:00:00Z"} {
		if got[i].StartsAt != want {
			t.Errorf("occurrence %d start = %q, want %q", i, got[i].StartsAt, want)
		}
		if got[i].RRule != "FREQ=DAILY;COUNT=3" {
			t.Errorf("occurrence %d missing rrule", i)
		}
	}
	if got[1].RecurrenceKey == "master" || got[2].RecurrenceKey == "master" {
		t.Errorf("only the first occurrence may be master")
	}
}

func TestExpandRecurringWithExdate(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=3\r\nEXDATE:20260116T090000Z\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 2 {
		t.Fatalf("EXDATE should drop one occurrence; got %d: %+v", len(got), got)
	}
	for _, in := range got {
		if in.StartsAt == "2026-01-16T09:00:00Z" {
			t.Errorf("excluded occurrence still present: %+v", in)
		}
	}
}

func TestExpandRecurringWithDateOnlyExdateForTimedEvent(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=3\r\nEXDATE;VALUE=DATE:20260116\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 2 {
		t.Fatalf("date-only EXDATE should drop one timed occurrence; got %d: %+v", len(got), got)
	}
	for _, in := range got {
		if in.StartsAt == "2026-01-16T09:00:00Z" {
			t.Errorf("date-only excluded occurrence still present: %+v", in)
		}
	}
}

func TestExpandRecurringWithOverride(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=3\r\nEND:VEVENT\r\n"+
			"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260116T090000Z\r\n"+
			"DTSTART:20260116T140000Z\r\nDTEND:20260116T150000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 3 {
		t.Fatalf("want 3 (incl. override), got %d: %+v", len(got), got)
	}
	var override *EventInstanceWire
	for i := range got {
		if got[i].IsException {
			override = &got[i]
		}
	}
	if override == nil {
		t.Fatal("override instance missing")
	}
	if override.Summary != "Moved" || override.StartsAt != "2026-01-16T14:00:00Z" {
		t.Errorf("override not applied: %+v", override)
	}
	// The generated 16th-09:00 occurrence must NOT also appear.
	for _, in := range got {
		if !in.IsException && in.StartsAt == "2026-01-16T09:00:00Z" {
			t.Errorf("generated occurrence not replaced by override: %+v", in)
		}
	}
}

func TestExpandRecurringOverrideFloatingIDUsesMasterTimezone(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART;TZID=Europe/Bucharest:20260115T090000\r\nDTEND;TZID=Europe/Bucharest:20260115T100000\r\n"+
			"SUMMARY:Standup\r\nRRULE:FREQ=DAILY;COUNT=2\r\nEND:VEVENT\r\n"+
			"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260116T090000\r\n"+
			"DTSTART;TZID=Europe/Bucharest:20260116T140000\r\nDTEND;TZID=Europe/Bucharest:20260116T150000\r\n"+
			"SUMMARY:Moved\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 2 {
		t.Fatalf("floating RECURRENCE-ID should replace the generated occurrence, got %d: %+v", len(got), got)
	}
	var moved EventInstanceWire
	for _, in := range got {
		if in.IsException {
			moved = in
		}
		if !in.IsException && in.StartsAt == "2026-01-16T07:00:00Z" {
			t.Fatalf("generated timezone occurrence was not replaced: %+v", got)
		}
	}
	if moved.Summary != "Moved" || moved.StartsAt != "2026-01-16T12:00:00Z" {
		t.Fatalf("timezone override not applied: %+v", moved)
	}
}

func TestExpandRecurringOverrideAtDtstartKeepsMasterKey(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=2\r\nEND:VEVENT\r\n"+
			"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260115T090000Z\r\n"+
			"DTSTART:20260115T120000Z\r\nDTEND:20260115T130000Z\r\nSUMMARY:Moved first\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-14T00:00:00Z", "2026-01-19T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 2 {
		t.Fatalf("want 2 occurrences, got %d: %+v", len(got), got)
	}
	masters := 0
	for _, in := range got {
		if in.RecurrenceKey == recurrenceKeyMaster {
			masters++
			if !in.IsException || in.Summary != "Moved first" {
				t.Fatalf("DTSTART override should be the single master instance: %+v", in)
			}
		}
	}
	if masters != 1 {
		t.Fatalf("DTSTART occurrence must be keyed master exactly once, got %d in %+v", masters, got)
	}
}

func TestExpandAllDay(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART;VALUE=DATE:20260115\r\nDTEND;VALUE=DATE:20260116\r\nSUMMARY:Holiday\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 1 {
		t.Fatalf("want 1 instance, got %d", len(got))
	}
	if !got[0].AllDay || got[0].StartsAt != "2026-01-15" {
		t.Errorf("all-day not detected/formatted: %+v", got[0])
	}
}

func TestBuildAllDayEventRoundTripsThroughExpand(t *testing.T) {
	sum := "Holiday"
	cal, err := buildEventCalendar("u1", eventPatch{
		Summary: &sum,
		Dtstart: "2026-01-15",
		Dtend:   "2026-01-16",
		AllDay:  true,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	obj := &wcaldav.CalendarObject{
		Path: "/dav/calendar/a_" + uuid.NewString() + "/calendars/default/u1.ics",
		ETag: `"v1"`,
		Data: cal,
	}
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 1 {
		t.Fatalf("want 1 all-day instance, got %d: %+v", len(got), got)
	}
	if !got[0].AllDay || got[0].StartsAt != "2026-01-15" || got[0].EndsAt != "2026-01-16" {
		t.Fatalf("all-day build/expand round-trip failed: %+v", got[0])
	}
}

func TestBuildRecurringEventEncodesRawRRuleAndExpandsAfterDecode(t *testing.T) {
	rule := "FREQ=WEEKLY;BYDAY=MO,WE;COUNT=2"
	cal, err := buildEventCalendar("u1", eventPatch{
		Dtstart: "2026-01-05T09:00:00Z",
		Dtend:   "2026-01-05T10:00:00Z",
		RRule:   &rule,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	encoded := encodeICSCalendar(t, cal)
	if !strings.Contains(encoded, "RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=2\r\n") {
		t.Fatalf("RRULE was not encoded as raw RECUR: %q", encoded)
	}
	if strings.Contains(encoded, "RRULE;VALUE=TEXT") || strings.Contains(encoded, `FREQ=WEEKLY\;`) {
		t.Fatalf("RRULE was encoded as escaped text: %q", encoded)
	}
	decoded := decodeICS(t, encoded)
	obj := &wcaldav.CalendarObject{
		Path: "/dav/calendar/a_" + uuid.NewString() + "/calendars/default/u1.ics",
		ETag: `"v1"`,
		Data: decoded,
	}
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-01-20T00:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 2 {
		t.Fatalf("encoded RRULE should expand after decode, got %d: %+v", len(got), got)
	}
	for _, in := range got {
		if in.RRule != rule {
			t.Fatalf("expanded instance lost RRULE: %+v", in)
		}
	}
}

func TestExpandReadsOutlookTimezone(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART;TZID=W. Europe Standard Time:20260327T100000\r\n"+
			"DTEND;TZID=W. Europe Standard Time:20260327T110000\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=4\r\n"+
			"EXDATE;TZID=W. Europe Standard Time:20260328T100000\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z")
	var starts []string
	for _, inst := range expandObject(obj, "default", ws, we) {
		starts = append(starts, inst.StartsAt)
	}
	// Summer time starts on March 29.
	want := "2026-03-27T09:00:00Z 2026-03-29T08:00:00Z 2026-03-30T08:00:00Z"
	if got := strings.Join(starts, " "); got != want {
		t.Fatalf("starts = %s, want %s", got, want)
	}
}

func TestExpandDropsOutsideWindow(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Old\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z")
	if got := expandObject(obj, "default", ws, we); len(got) != 0 {
		t.Fatalf("event outside window should not surface: %+v", got)
	}
}

func TestExpandRecurringFiltersWindowBoundaries(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=3\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-15T10:00:00Z", "2026-01-16T09:00:00Z")
	if got := expandObject(obj, "default", ws, we); len(got) != 0 {
		t.Fatalf("boundary-touching occurrences should not surface: %+v", got)
	}
}

func TestExpandRecurringIncludesOverlapFromBeforeWindow(t *testing.T) {
	obj := objWith("")
	obj.Data = decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T110000Z\r\nSUMMARY:Standup\r\n"+
			"RRULE:FREQ=DAILY;COUNT=2\r\nEND:VEVENT\r\n"))
	ws, we := win(t, "2026-01-15T10:00:00Z", "2026-01-15T12:00:00Z")
	got := expandObject(obj, "default", ws, we)
	if len(got) != 1 || got[0].StartsAt != "2026-01-15T09:00:00Z" {
		t.Fatalf("overlapping occurrence starting before window missing: %+v", got)
	}
}

func TestBuildEventCalendarTimed(t *testing.T) {
	sum := "Lunch"
	loc := "Cafe"
	cal, err := buildEventCalendar("u1", eventPatch{
		Summary:  &sum,
		Location: &loc,
		Dtstart:  "2026-01-15T12:00:00Z",
		Dtend:    "2026-01-15T13:00:00Z",
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	comp := masterEventComponent(cal)
	if comp == nil {
		t.Fatal("no event component")
	}
	if v, _ := comp.Props.Text(goical.PropUID); v != "u1" {
		t.Errorf("uid = %q", v)
	}
	if v, _ := comp.Props.Text(goical.PropSummary); v != "Lunch" {
		t.Errorf("summary = %q", v)
	}
	start, err := propDateTime(comp, goical.PropDateTimeStart)
	if err != nil || !start.Equal(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("start = %v err=%v", start, err)
	}
}

func TestBuildEventCalendarAllDaySetsDateValue(t *testing.T) {
	sum := "Holiday"
	cal, err := buildEventCalendar("u1", eventPatch{Summary: &sum, Dtstart: "2026-01-15", Dtend: "2026-01-16", AllDay: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	comp := masterEventComponent(cal)
	prop := comp.Props.Get(goical.PropDateTimeStart)
	if prop == nil || prop.Params.Get(goical.ParamValue) != string(goical.ValueDate) {
		t.Errorf("all-day DTSTART should carry VALUE=DATE: %+v", prop)
	}
	if prop.Value != "20260115" {
		t.Errorf("all-day DTSTART value = %q", prop.Value)
	}
}

func TestPatchMasterEventPreservesRRule(t *testing.T) {
	cal := decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Old\r\n"+
			"RRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n"))
	newSum := "New title"
	if err := patchMasterEvent(cal, eventPatch{Summary: &newSum, Dtstart: "2026-01-15T11:00:00Z", Dtend: "2026-01-15T12:00:00Z"}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	comp := masterEventComponent(cal)
	if v, _ := comp.Props.Text(goical.PropSummary); v != "New title" {
		t.Errorf("summary not patched: %q", v)
	}
	if comp.Props.Get(goical.PropRecurrenceRule) == nil {
		t.Error("RRULE must be preserved across a patch")
	}
	start, _ := propDateTime(comp, goical.PropDateTimeStart)
	if !start.Equal(time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("start not patched: %v", start)
	}
}

func TestPatchMasterEventSetsRRuleWhenProvided(t *testing.T) {
	cal := decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:One-off\r\nEND:VEVENT\r\n"))
	rule := "FREQ=WEEKLY;BYDAY=MO"
	if err := patchMasterEvent(cal, eventPatch{RRule: &rule}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	comp := masterEventComponent(cal)
	if p := comp.Props.Get(goical.PropRecurrenceRule); p == nil || p.Value != rule {
		t.Fatalf("RRULE not set: %+v", comp.Props.Get(goical.PropRecurrenceRule))
	}
}

func TestPatchMasterEventClearsRRuleWhenEmpty(t *testing.T) {
	cal := decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Recurring\r\n"+
			"RRULE:FREQ=DAILY\r\nEXDATE:20260116T090000Z\r\nEND:VEVENT\r\n"+
			"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260117T090000Z\r\n"+
			"DTSTART:20260117T110000Z\r\nDTEND:20260117T120000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\n"))
	empty := ""
	if err := patchMasterEvent(cal, eventPatch{RRule: &empty}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	comp := masterEventComponent(cal)
	if comp.Props.Get(goical.PropRecurrenceRule) != nil {
		t.Fatal("RRULE should be cleared when rrule is an empty string")
	}
	if comp.Props.Get(goical.PropExceptionDates) != nil {
		t.Fatal("EXDATE should be cleared with the recurrence rule")
	}
	for _, child := range cal.Children {
		if child != comp && child.Name == goical.CompEvent && child.Props.Get(goical.PropRecurrenceID) != nil {
			t.Fatalf("RECURRENCE-ID override should be removed: %+v", child)
		}
	}
}

func TestBuildEventCalendarWithRRule(t *testing.T) {
	rule := "FREQ=MONTHLY"
	cal, err := buildEventCalendar("u1", eventPatch{
		Dtstart: "2026-01-15T09:00:00Z",
		Dtend:   "2026-01-15T10:00:00Z",
		RRule:   &rule,
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	comp := masterEventComponent(cal)
	if p := comp.Props.Get(goical.PropRecurrenceRule); p == nil || p.Value != rule {
		t.Fatalf("RRULE not set on create: %+v", comp.Props.Get(goical.PropRecurrenceRule))
	}
}

func TestPatchMasterEventPreservesExceptionsWhenRRuleUnchanged(t *testing.T) {
	cal := decodeICS(t, ics(
		"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\n"+
			"DTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Recurring\r\n"+
			"RRULE:FREQ=DAILY\r\nEXDATE:20260116T090000Z\r\nEND:VEVENT\r\n"+
			"BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260117T090000Z\r\n"+
			"DTSTART:20260117T110000Z\r\nDTEND:20260117T120000Z\r\nSUMMARY:Moved\r\nEND:VEVENT\r\n"))
	rule := "FREQ=DAILY"
	newSum := "Renamed"
	if err := patchMasterEvent(cal, eventPatch{Summary: &newSum, RRule: &rule}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	comp := masterEventComponent(cal)
	if comp.Props.Get(goical.PropExceptionDates) == nil {
		t.Fatal("EXDATE should survive an edit that keeps the rule unchanged")
	}
	foundOverride := false
	for _, child := range cal.Children {
		if child != comp && child.Name == goical.CompEvent && child.Props.Get(goical.PropRecurrenceID) != nil {
			foundOverride = true
		}
	}
	if !foundOverride {
		t.Fatal("RECURRENCE-ID override should survive an edit that keeps the rule unchanged")
	}
}

func TestEventPatchRRuleJSONPresence(t *testing.T) {
	var missing eventPatch
	if err := json.Unmarshal([]byte(`{"summary":"Keep"}`), &missing); err != nil {
		t.Fatalf("unmarshal missing rrule: %v", err)
	}
	if missing.RRule != nil {
		t.Fatalf("missing rrule key should decode to nil, got %q", *missing.RRule)
	}

	var clear eventPatch
	if err := json.Unmarshal([]byte(`{"rrule":""}`), &clear); err != nil {
		t.Fatalf("unmarshal empty rrule: %v", err)
	}
	if clear.RRule == nil || *clear.RRule != "" {
		t.Fatalf("empty rrule key should decode to non-nil empty string, got %#v", clear.RRule)
	}
}

// ----- handler tests -----

type fakeEventBackend struct {
	objs      []wcaldav.CalendarObject
	getObj    *wcaldav.CalendarObject
	getErr    error
	putErr    error
	delErr    error
	putOpts   []*wcaldav.PutCalendarObjectOptions
	putCals   []*goical.Calendar
	deleted   []string
	delMatch  []webdav.ConditionalMatch
	queried   []string
	queryFunc func(context.Context, string, *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error)
}

func (f *fakeEventBackend) panelCalendarPath(acct uuid.UUID, slug string) string {
	return "/dav/calendar/a_" + acct.String() + "/calendars/" + slug
}

func (f *fakeEventBackend) panelResourcePath(acct uuid.UUID, slug, resource string) string {
	return f.panelCalendarPath(acct, slug) + "/" + resource
}

func (f *fakeEventBackend) QueryCalendarObjects(ctx context.Context, urlPath string, q *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
	f.queried = append(f.queried, urlPath)
	if f.queryFunc != nil {
		return f.queryFunc(ctx, urlPath, q)
	}
	return f.objs, nil
}

func (f *fakeEventBackend) GetCalendarObject(_ context.Context, _ string, _ *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error) {
	return f.getObj, f.getErr
}

func (f *fakeEventBackend) PutCalendarObject(_ context.Context, _ string, cal *goical.Calendar, opts *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error) {
	f.putOpts = append(f.putOpts, opts)
	f.putCals = append(f.putCals, cal)
	if f.putErr != nil {
		return nil, f.putErr
	}
	return &wcaldav.CalendarObject{ETag: `"new"`}, nil
}

func (f *fakeEventBackend) DeleteCalendarObject(ctx context.Context, urlPath string) error {
	f.delMatch = append(f.delMatch, davConditionalsFromContext(ctx).IfMatch)
	if f.delErr != nil {
		return f.delErr
	}
	f.deleted = append(f.deleted, urlPath)
	return nil
}

func eventSession() session.Session {
	return session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "owner@example.net"}
}

func TestEventQueryMapsAndValidates(t *testing.T) {
	sess := eventSession()
	obj := wcaldav.CalendarObject{
		Path: "/dav/calendar/a_x/calendars/default/e1.ics",
		ETag: `"v1"`,
		Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Standup\r\nEND:VEVENT\r\n")),
	}
	be := &fakeEventBackend{objs: []wcaldav.CalendarObject{obj}}
	h := EventQuery(be, revealWith(sess, "pw"), staticSession(sess))

	res, err := h(context.Background(), json.RawMessage(`{"calendar_ids":["default"],"start":"2026-01-01T00:00:00Z","end":"2026-02-01T00:00:00Z"}`))
	if err != nil {
		t.Fatalf("EventQuery: %v", err)
	}
	out := res.(EventQueryOut)
	if len(out.List) != 1 || out.List[0].Summary != "Standup" {
		t.Fatalf("bad query result: %+v", out.List)
	}

	// Bad time window rejected.
	if _, err := h(context.Background(), json.RawMessage(`{"calendar_ids":["default"],"start":"nope","end":"x"}`)); err == nil {
		t.Error("malformed start should be rejected")
	}
}

func TestEventQueryClearsCredentialContextAfterQuery(t *testing.T) {
	sess := eventSession()
	var captured context.Context
	be := &fakeEventBackend{
		queryFunc: func(ctx context.Context, _ string, _ *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
			captured = ctx
			if pw, ok := CredentialFromContext(ctx); !ok || string(pw) != "pw" {
				t.Fatalf("credential not active during query: %q ok=%v", pw, ok)
			}
			return nil, nil
		},
	}
	h := EventQuery(be, revealWith(sess, "pw"), staticSession(sess))
	if _, err := h(context.Background(), json.RawMessage(`{"calendar_ids":["default"],"start":"2026-01-01T00:00:00Z","end":"2026-02-01T00:00:00Z"}`)); err != nil {
		t.Fatalf("EventQuery: %v", err)
	}
	if captured == nil {
		t.Fatal("query did not capture context")
	}
	if pw, ok := CredentialFromContext(captured); ok {
		t.Fatalf("credential still active after query returned: %q", pw)
	}
}

func TestEventQueryNoSession(t *testing.T) {
	h := EventQuery(&fakeEventBackend{}, revealWith(session.Session{}, "x"),
		func(context.Context) (session.Session, bool) { return session.Session{}, false })
	_, err := h(context.Background(), json.RawMessage(`{"calendar_ids":["default"],"start":"2026-01-01T00:00:00Z","end":"2026-02-01T00:00:00Z"}`))
	assertUnauthenticatedProblem(t, err)
}

func TestEventSetCreate(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{}
	h := EventSet(be, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{"calendar_id":"default","create":{"tmp1":{"summary":"New","dtstart":"2026-01-15T09:00:00Z","dtend":"2026-01-15T10:00:00Z","all_day":false}}}`))
	if err != nil {
		t.Fatalf("EventSet create: %v", err)
	}
	out := res.(EventSetOut)
	created, ok := out.Created["tmp1"].(map[string]string)
	if !ok || created["event_id"] == "" || created["etag"] != `"new"` {
		t.Fatalf("create result wrong: %+v", out)
	}
	if len(be.putOpts) != 1 || !be.putOpts[0].IfNoneMatch.IsSet() {
		t.Errorf("create must use If-None-Match for create-only PUT: %+v", be.putOpts)
	}
}

func TestEventSetUpdateFetchesAndPatches(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{
		getObj: &wcaldav.CalendarObject{
			ETag: `"v1"`,
			Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Old\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n")),
		},
	}
	h := EventSet(be, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{"calendar_id":"default","update":{"e1":{"mode":"series","if_match":"\"v1\"","summary":"Renamed","dtstart":"2026-01-15T09:00:00Z","dtend":"2026-01-15T10:30:00Z","all_day":false}}}`))
	if err != nil {
		t.Fatalf("EventSet update: %v", err)
	}
	out := res.(EventSetOut)
	if _, ok := out.Updated["e1"]; !ok {
		t.Fatalf("update not recorded: %+v", out)
	}
	if len(be.putOpts) != 1 || string(be.putOpts[0].IfMatch) != `"v1"` {
		t.Errorf("update must send If-Match with the etag: %+v", be.putOpts)
	}
	comp := masterEventComponent(be.putCals[0])
	if v, _ := comp.Props.Text(goical.PropSummary); v != "Renamed" {
		t.Errorf("summary not patched on put: %q", v)
	}
	if comp.Props.Get(goical.PropRecurrenceRule) == nil {
		t.Error("RRULE dropped on update")
	}
}

func TestEventSetUpdatePreconditionFailureRecordsNotUpdated(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{
		getObj: &wcaldav.CalendarObject{
			ETag: `"v1"`,
			Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Old\r\nEND:VEVENT\r\n")),
		},
		putErr: webdav.NewHTTPError(http.StatusPreconditionFailed, errors.New("precondition failed")),
	}
	h := EventSet(be, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{"calendar_id":"default","update":{"e1":{"mode":"series","if_match":"\"v1\"","summary":"Renamed","dtstart":"2026-01-15T09:00:00Z","dtend":"2026-01-15T10:30:00Z","all_day":false}}}`))
	if err != nil {
		t.Fatalf("EventSet update: %v", err)
	}
	out := res.(EventSetOut)
	if _, ok := out.Updated["e1"]; ok {
		t.Fatalf("precondition failure must not be recorded as updated: %+v", out)
	}
	if _, ok := out.NotUpdated["e1"]; !ok {
		t.Fatalf("precondition failure should be recorded in not_updated: %+v", out)
	}
	if len(be.putOpts) != 1 || string(be.putOpts[0].IfMatch) != `"v1"` {
		t.Fatalf("update must forward the quoted If-Match etag: %+v", be.putOpts)
	}
}

func TestEventSetUpdateRequiresIfMatch(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{
		getObj: &wcaldav.CalendarObject{
			ETag: `"v1"`,
			Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:e1\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260115T090000Z\r\nDTEND:20260115T100000Z\r\nSUMMARY:Old\r\nEND:VEVENT\r\n")),
		},
	}
	h := EventSet(be, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{"calendar_id":"default","update":{"e1":{"mode":"series","summary":"Renamed","dtstart":"2026-01-15T09:00:00Z","dtend":"2026-01-15T10:30:00Z","all_day":false}}}`))
	if err != nil {
		t.Fatalf("EventSet update: %v", err)
	}
	out := res.(EventSetOut)
	if _, ok := out.NotUpdated["e1"]; !ok {
		t.Fatalf("missing if_match should be recorded in not_updated: %+v", out)
	}
	if len(be.putOpts) != 0 {
		t.Fatalf("update without if_match must not write the object: %+v", be.putOpts)
	}
}

func TestEventSetDestroyAndBadID(t *testing.T) {
	sess := eventSession()
	be := &fakeEventBackend{}
	h := EventSet(be, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{"calendar_id":"default","destroy":["e1","../escape"]}`))
	if err != nil {
		t.Fatalf("EventSet destroy: %v", err)
	}
	out := res.(EventSetOut)
	if len(out.Destroyed) != 1 || out.Destroyed[0] != "e1" {
		t.Errorf("only the safe id should be destroyed: %+v", out.Destroyed)
	}
	if _, ok := out.NotDestroyed["../escape"]; !ok {
		t.Errorf("path-traversal id must be rejected: %+v", out.NotDestroyed)
	}
	if len(be.deleted) != 1 {
		t.Errorf("delete should be called once, got %d", len(be.deleted))
	}
}

func TestIsSafeResourceID(t *testing.T) {
	for _, ok := range []string{"e1", uuid.NewString(), "abc-123_DEF"} {
		if !isSafeResourceID(ok) {
			t.Errorf("%q should be safe", ok)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", "a\\b", "a..b", strings.Repeat("x", 300), "a\x00b"} {
		if isSafeResourceID(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
	_ = errors.New
}
