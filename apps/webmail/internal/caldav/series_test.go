package caldav

import (
	"strings"
	"testing"

	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

func TestEventQuerySeriesBoundaries(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	for _, tc := range []struct {
		rule     string
		count    int
		complete bool
	}{
		{"FREQ=HOURLY;INTERVAL=2;COUNT=4", 4, true},
		{"FREQ=DAILY;COUNT=2\r\nRDATE:20260104T080000Z,20260105T080000Z", 4, true},
		{"FREQ=SECONDLY\r\nEXDATE:20260101T080000Z", 0, false},
		{"FREQ=UNKNOWN", 1, false},
		{"FREQ=DAILY;BYMONTH=13", 1, false},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			obj := seriesObject(t, "u", "20260101T080000Z", tc.rule, "s")
			got, complete := expandEvent(t.Context(), &obj, "default", ws, we)
			assert.Len(t, got, tc.count)
			assert.Equal(t, tc.complete, complete)
		})
	}
}

func TestDAVIncludesOverlappingEvents(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	filter := wcaldav.CompFilter{Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VEVENT", Start: ws, End: we}}}
	for _, extra := range []string{
		"DTSTART:20260101T000000Z",
		"DTSTART:20251231T230000Z\r\nDTEND:20260201T000000Z",
		"DTSTART:20251231T230000Z\r\nDTEND:20260101T010000Z\r\nRRULE:FREQ=WEEKLY;COUNT=1",
		"DTSTART:20250101T000000Z\r\nRDATE:20260105T090000Z",
	} {
		obj := wcaldav.CalendarObject{Path: "/x/u.ics", Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20251201T000000Z\r\n"+extra+"\r\nEND:VEVENT\r\n"))}
		ok, err := matchCalendarObject(filter, &obj)
		require.NoError(t, err)
		assert.True(t, ok, extra)
	}
}

func TestInviteWriterPreservesSeriesForPartialOrAmbiguousRequests(t *testing.T) {
	sess := eventSession()
	invite := inviteICS("series", "mailto:alice@example.org", "1")
	stored := strings.Replace(invite, "END:VEVENT", "RRULE:FREQ=WEEKLY\r\nEND:VEVENT", 1)
	occurrence := strings.Replace(invite, "DTSTART:", "RECURRENCE-ID:20260612T090000Z\r\nDTSTART:", 1)
	for _, invite := range []string{
		occurrence,
		strings.Replace(stored, "END:VEVENT", "ORGANIZER:mailto:bob@example.org\r\nEND:VEVENT", 1),
		strings.Replace(stored, "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:series\r\nDTSTART:20260612T090000Z\r\nORGANIZER:mailto:bob@example.org\r\nEND:VEVENT\r\nEND:VCALENDAR", 1),
	} {
		be := &fakeEventBackend{getObj: &wcaldav.CalendarObject{ETag: "v3", Data: decodeICS(t, stored)}}
		w := NewInviteWriter(be, revealWith(sess, ""), staticSession(sess))
		require.ErrorIs(t, w.RemoveEvent(t.Context(), []byte(invite)), methods.ErrCalendarUnchanged)
		require.ErrorIs(t, w.WriteAcceptedEvent(t.Context(), []byte(invite)), methods.ErrCalendarUnchanged)
		assert.Empty(t, be.deleted)
		assert.Empty(t, be.putCals)
	}
}

func TestDAVExcludesEventsEndingAtWindowStart(t *testing.T) {
	ws, we := win(t, "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")
	filter := wcaldav.CompFilter{Name: "VCALENDAR", Comps: []wcaldav.CompFilter{{Name: "VEVENT", Start: ws, End: we}}}
	obj := wcaldav.CalendarObject{Data: decodeICS(t, ics("BEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20251201T000000Z\r\nDTSTART:20251231T230000Z\r\nDTEND:20260101T000000Z\r\nEND:VEVENT\r\n"))}
	ok, err := matchCalendarObject(filter, &obj)
	require.NoError(t, err)
	assert.False(t, ok)
}
