package icaltz

import (
	"strings"
	"testing"
	"time"

	ical "github.com/emersion/go-ical"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowsZonesResolve(t *testing.T) {
	assert.Greater(t, len(windowsZones), 130)
	for windows, iana := range windowsZones {
		_, err := time.LoadLocation(iana)
		assert.NoError(t, err, windows)
	}
}

func TestNormalizeKeepsCalendarConsistent(t *testing.T) {
	cal, err := ical.NewDecoder(strings.NewReader(strings.Join([]string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:x",
		"BEGIN:VTIMEZONE", "TZID:GTB Standard Time", "END:VTIMEZONE",
		"BEGIN:VEVENT", "UID:u",
		`DTSTART;TZID="GTB Standard Time":20260701T100000`,
		"DTEND;TZID=Europe/Paris:20260701T110000",
		"EXDATE;TZID=GTB Standard Time:20260702T100000",
		"EXDATE;TZID=Unknown Zone:20260703T100000",
		"END:VEVENT", "END:VCALENDAR", "",
	}, "\r\n"))).Decode()
	require.NoError(t, err)

	Normalize(cal)

	zone, event := cal.Children[0], cal.Children[1]
	assert.Equal(t, "Europe/Bucharest", zone.Props.Get(ical.PropTimezoneID).Value)
	start, err := event.Props.DateTime(ical.PropDateTimeStart, time.UTC)
	require.NoError(t, err)
	assert.Equal(t, "2026-07-01T07:00:00Z", start.UTC().Format(time.RFC3339))
	assert.Equal(t, "Europe/Paris", event.Props.Get(ical.PropDateTimeEnd).Params.Get(ical.PropTimezoneID))
	assert.Equal(t, "Europe/Bucharest", event.Props[ical.PropExceptionDates][0].Params.Get(ical.PropTimezoneID))
	assert.Equal(t, "Unknown Zone", event.Props[ical.PropExceptionDates][1].Params.Get(ical.PropTimezoneID))
}
