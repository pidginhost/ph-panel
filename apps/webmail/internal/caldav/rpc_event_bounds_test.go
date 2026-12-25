package caldav

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seriesObject(t *testing.T, resource, start, rule, summary string) wcaldav.CalendarObject {
	t.Helper()
	return wcaldav.CalendarObject{
		Path: "/dav/calendar/a_x/calendars/default/" + resource + ".ics",
		Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:"+resource+"\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:"+start+
			"\r\nSUMMARY:"+summary+"\r\nRRULE:"+rule+"\r\nEND:VEVENT\r\n")),
	}
}

func TestExpandShowsCostlySeriesOnce(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	for _, rule := range []string{
		"FREQ=SECONDLY",
		"FREQ=MINUTELY",
		"FREQ=HOURLY;INTERVAL=24;BYHOUR=5",
		"FREQ=DAILY;BYHOUR=8,9,10,11,12;BYMINUTE=0,10,20,30,40,50",
		"FREQ=DAILY;BYHOUR=" + strings.Repeat("0,", 600) + "0",
		"FREQ=MONTHLY;INTERVAL=9223372036854775807",
		"FREQ=MONTHLY;BYDAY=53MO",
		"FREQ=YEARLY;BYMONTH=12;BYDAY=53MO",
		"FREQ=YEARLY;BYEASTER=9999",
	} {
		t.Run(rule[:min(len(rule), 40)], func(t *testing.T) {
			obj := seriesObject(t, "u", "20260102T090000Z", rule, "s")
			got := expandObject(&obj, "default", ws, we)
			require.Len(t, got, 1)
			assert.Equal(t, "2026-01-02T09:00:00Z", got[0].StartsAt)
			assert.Equal(t, rule, got[0].RRule)
		})
	}
}

func TestExpandKeepsOrdinarySeriesComplete(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z")
	for rule, want := range map[string]int{
		"FREQ=DAILY":                                    365,
		"FREQ=DAILY;BYHOUR=8,14,20":                     365 * 3,
		"FREQ=WEEKLY;BYDAY=MO,WE,FR":                    156,
		"FREQ=MONTHLY;BYDAY=2TU":                        12,
		"FREQ=MONTHLY;BYDAY=-1FR":                       12,
		"FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU":              1,
		"FREQ=YEARLY;BYDAY=20MO":                        1,
		"FREQ=MONTHLY;INTERVAL=3;BYMONTHDAY=1,15,-1":    12,
		"FREQ=WEEKLY;INTERVAL=2;WKST=SU;BYDAY=TU,TH":    53,
		"FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1": 12,
	} {
		t.Run(rule, func(t *testing.T) {
			obj := seriesObject(t, "u", "20160101T080000Z", rule, "s")
			assert.Len(t, expandObject(&obj, "default", ws, we), want)
		})
	}
}

func TestExpandCapsOccurrencesPerEvent(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z")
	obj := seriesObject(t, "u", "20260101T000000Z", "FREQ=DAILY;BYHOUR=0,1,2,3,4,5,6,7,8,9,10,11", "s")
	got, complete := expandEvent(t.Context(), &obj, "default", ws, we)
	assert.Len(t, got, maxOccurrencesPerEvent)
	assert.False(t, complete)
}

func TestExpandReportsCompleteness(t *testing.T) {
	ws, we := win(t, "2026-02-01T00:00:00Z", "2026-03-01T00:00:00Z")
	for _, tc := range []struct {
		start, rule string
		want        bool
	}{
		{"20260101T080000Z", "FREQ=DAILY", true},
		{"20260101T080000Z", "FREQ=HOURLY", false},
		{"20270101T080000Z", "FREQ=HOURLY", true},
	} {
		obj := seriesObject(t, "u", tc.start, tc.rule, "s")
		_, complete := expandEvent(t.Context(), &obj, "default", ws, we)
		assert.Equal(t, tc.want, complete, "%s from %s", tc.rule, tc.start)
	}
}

func TestExpandStopsInsideObjectWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	body := "BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260101T080000Z\r\nRRULE:FREQ=DAILY\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20260101T000000Z\r\nRECURRENCE-ID:20260105T080000Z\r\nDTSTART:20260105T090000Z\r\nEND:VEVENT\r\n"
	obj := wcaldav.CalendarObject{Path: "/x/u.ics", Data: decodeICS(t, ics(body))}
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	require.Len(t, expandObject(&obj, "default", ws, we), 31)
	got, _ := expandEvent(ctx, &obj, "default", ws, we)
	assert.Empty(t, got)
}

func queryEvents(ctx context.Context, be *fakeEventBackend, start, end string) (EventQueryOut, error) {
	sess := eventSession()
	args, _ := json.Marshal(EventQueryIn{CalendarIDs: []string{"default"}, Start: start, End: end})
	res, err := EventQuery(be, revealWith(sess, "pw"), staticSession(sess))(ctx, args)
	if err != nil {
		return EventQueryOut{}, err
	}
	return res.(EventQueryOut), nil
}

func TestEventQueryRejectsLongWindow(t *testing.T) {
	be := &fakeEventBackend{}
	_, err := queryEvents(t.Context(), be, "2026-01-01T00:00:00Z", "2036-01-01T00:00:00Z")
	require.Error(t, err)
	assert.Empty(t, be.queried)
	_, err = queryEvents(t.Context(), be, "2025-12-28T00:00:00Z", "2027-01-10T00:00:00Z")
	require.NoError(t, err)
}

func TestEventQueryKeepsRoomForOtherEvents(t *testing.T) {
	long := strings.Repeat("<", 100_000)
	be := &fakeEventBackend{objs: []wcaldav.CalendarObject{
		seriesObject(t, "noisy", "20260101T000000Z", "FREQ=DAILY;BYHOUR=0,1,2,3,4,5,6,7,8,9,10,11", long),
		seriesObject(t, "quiet", "20260101T080000Z", "FREQ=DAILY", "Standup"),
	}}
	out, err := queryEvents(t.Context(), be, "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z")
	require.NoError(t, err)
	count, size := map[string]int{}, map[string]int{}
	for _, inst := range out.List {
		row, err := json.Marshal(inst)
		require.NoError(t, err)
		count[inst.EventID]++
		size[inst.EventID] += len(row) + 1
		if inst.EventID == "noisy" {
			// The edit dialog saves the text of the first occurrence back.
			assert.Equal(t, inst.RecurrenceKey == recurrenceKeyMaster, inst.Summary == long)
		}
	}
	assert.Equal(t, 365, count["quiet"])
	assert.Positive(t, count["noisy"])
	assert.LessOrEqual(t, size["noisy"], maxEventBytes)
	assert.True(t, out.Incomplete)
}

func TestEventQueryCapsResponseSize(t *testing.T) {
	be := &fakeEventBackend{}
	long := strings.Repeat("x", 900_000)
	for range 25 {
		be.objs = append(be.objs, seriesObject(t, "u", "20260101T080000Z", "FREQ=DAILY", long))
	}
	out, err := queryEvents(t.Context(), be, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	require.NoError(t, err)
	body, err := json.Marshal(out)
	require.NoError(t, err)
	assert.NotEmpty(t, out.List)
	const envelope = 64
	assert.LessOrEqual(t, len(body), maxEventQueryBytes+envelope)
	assert.True(t, out.Incomplete)
}

func TestEventQueryReportsCompleteList(t *testing.T) {
	be := &fakeEventBackend{objs: []wcaldav.CalendarObject{seriesObject(t, "u", "20160101T080000Z", "FREQ=DAILY", "Standup")}}
	out, err := queryEvents(t.Context(), be, "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z")
	require.NoError(t, err)
	assert.Len(t, out.List, 365)
	assert.False(t, out.Incomplete)
}

func TestEventQueryStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	be := &fakeEventBackend{queryFunc: func(context.Context, string, *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
		cancel()
		return []wcaldav.CalendarObject{seriesObject(t, "u", "20260101T080000Z", "FREQ=DAILY", "s")}, nil
	}}
	_, err := queryEvents(ctx, be, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	assert.True(t, errors.Is(err, context.Canceled), "got %v", err)
}

// The DAV REPORT path evaluates time ranges on its own, before any handler.
func TestMatchCalendarObjectTimeRange(t *testing.T) {
	ws, we := win(t, "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z")
	filter := func(start, end time.Time) wcaldav.CompFilter {
		return wcaldav.CompFilter{Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VEVENT", Start: start, End: end}}}
	}
	for _, tc := range []struct {
		name, start, rule string
		filter            wcaldav.CompFilter
		want              bool
	}{
		{"series in range", "20260101T080000Z", "FREQ=DAILY", filter(ws, we), true},
		{"ended series", "20260101T080000Z", "FREQ=DAILY;COUNT=2", filter(ws, we), false},
		{"costly series goes to the client", "20260101T080000Z", "FREQ=SECONDLY", filter(ws, we), true},
		{"open-ended range", "20260101T080000Z", "FREQ=DAILY", filter(ws, time.Time{}), true},
		{"unreadable rule goes to the client", "20260101T080000Z", "FREQ=NEVER", filter(ws, we), true},
		{"birthday saved without a year", "16040315T000000Z", "FREQ=YEARLY", filter(ws, we), true},
		{"other component", "20260101T080000Z", "FREQ=SECONDLY", wcaldav.CompFilter{
			Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VTODO", Start: ws, End: we}},
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := seriesObject(t, "u", tc.start, tc.rule, "s")
			got, err := matchCalendarObject(tc.filter, &obj)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestMatchCalendarObjectBoundsWorkPerObject(t *testing.T) {
	ws, we := win(t, "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z")
	filter := wcaldav.CompFilter{Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VEVENT", Start: ws, End: we}}}
	match := func(body string) bool {
		got, err := matchCalendarObject(filter, &wcaldav.CalendarObject{Path: "/x/u.ics", Data: decodeICS(t, ics(body))})
		require.NoError(t, err)
		return got
	}
	event := func(extra string) string {
		return "BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260101T080000Z\r\n" + extra + "END:VEVENT\r\n"
	}
	// None of these occurs in the range. A match means it was not evaluated.
	never := "RRULE:FREQ=DAILY;BYMONTH=2;BYMONTHDAY=30\r\n"
	assert.False(t, match(event(never)))
	assert.True(t, match(event(never)+event(never)))
	assert.False(t, match(event("")+event("RECURRENCE-ID:20260101T080000Z\r\n")))
	assert.True(t, match(strings.Repeat(event(""), maxTimeRangeValues+1)))
	assert.True(t, match(event("RRULE:FREQ=DAILY;COUNT=1\r\n"+strings.Repeat("EXDATE:20260101T080000Z\r\n", maxTimeRangeValues+1))))
}

// The rules of a time zone are not the rules of the event.
func TestMatchCalendarObjectIgnoresTimezoneRules(t *testing.T) {
	ws, _ := win(t, "2026-03-01T00:00:00Z", "2026-04-01T00:00:00Z")
	filter := wcaldav.CompFilter{Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VEVENT", Start: ws}}}
	body := "BEGIN:VTIMEZONE\r\nTZID:Europe/Paris\r\nBEGIN:STANDARD\r\nDTSTART:19701025T030000\r\nTZOFFSETFROM:+0200\r\n" +
		"TZOFFSETTO:+0100\r\nRRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20260101T000000Z\r\nDTSTART;TZID=Europe/Paris:20260101T080000\r\nEND:VEVENT\r\n"
	got, err := matchCalendarObject(filter, &wcaldav.CalendarObject{Path: "/x/u.ics", Data: decodeICS(t, ics(body))})
	require.NoError(t, err)
	assert.False(t, got)
}
