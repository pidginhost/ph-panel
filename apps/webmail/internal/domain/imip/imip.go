// Package imip implements the iMIP (RFC 6047) pieces the webmail
// calendar needs: parsing an inbound VEVENT invitation out of an email
// and building the VEVENT REPLY a tenant sends back when they
// accept / decline / tentatively-accept it.
//
// The package is deliberately transport-free: ParseInvite takes the raw
// RFC 5322 message bytes the IMAP layer already fetches, and BuildReply
// returns iCalendar bytes the caller emails (METHOD:REPLY) and writes to
// the tenant's calendar. No IMAP, SMTP, or CalDAV dependency lives here,
// which keeps the protocol logic unit-testable.

package imip

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"strconv"
	"strings"
	"time"

	ical "github.com/emersion/go-ical"
	"github.com/emersion/go-message/mail"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/icaltz"
)

var (
	// ErrNoInvite means the message carried no text/calendar part.
	ErrNoInvite = errors.New("imip: message has no calendar invite")
	// ErrNotRequest means the calendar part exists but is not an
	// organiser REQUEST (e.g. it is itself a REPLY or a CANCEL), so
	// there is nothing for the recipient to RSVP to.
	ErrNotRequest = errors.New("imip: calendar part is not a REQUEST")
	// ErrMalformedInvite means the calendar part could not be decoded
	// or is missing the fields a reply needs (UID, organizer, start).
	ErrMalformedInvite = errors.New("imip: malformed calendar invite")
)

// PartStat values a recipient may send in a REPLY. These are the only
// values BuildReply accepts.
const (
	PartStatAccepted  = "ACCEPTED"
	PartStatDeclined  = "DECLINED"
	PartStatTentative = "TENTATIVE"
)

// Attendee is one ATTENDEE row of the invite.
type Attendee struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	PartStat string `json:"part_stat,omitempty"`
}

// Invite is the parsed view of an inbound VEVENT REQUEST the SPA renders
// as an invitation card.
type Invite struct {
	UID           string     `json:"uid"`
	Method        string     `json:"method"`
	Sequence      int        `json:"sequence"`
	Summary       string     `json:"summary"`
	Description   string     `json:"description,omitempty"`
	Location      string     `json:"location,omitempty"`
	Organizer     string     `json:"organizer"`
	OrganizerName string     `json:"organizer_name,omitempty"`
	Start         time.Time  `json:"start"`
	End           time.Time  `json:"end"`
	AllDay        bool       `json:"all_day"`
	Attendees     []Attendee `json:"attendees"`

	sourceCalendar *ical.Calendar
}

// ParseInvite walks the raw message, decodes the first text/calendar
// part, and returns the first VEVENT it carries. It requires the
// calendar METHOD to be REQUEST; anything else yields ErrNotRequest.
func ParseInvite(raw []byte) (Invite, error) {
	ics, err := extractCalendarPart(raw)
	if err != nil {
		return Invite{}, err
	}
	cal, err := ical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		return Invite{}, fmt.Errorf("%w: %v", ErrMalformedInvite, err)
	}
	icaltz.Normalize(cal)
	method, _ := cal.Props.Text(ical.PropMethod)
	method = strings.ToUpper(strings.TrimSpace(method))
	if method != "REQUEST" {
		return Invite{}, ErrNotRequest
	}
	events := cal.Events()
	if len(events) == 0 {
		return Invite{}, ErrMalformedInvite
	}
	ev := events[0]

	uid, _ := ev.Props.Text(ical.PropUID)
	if strings.TrimSpace(uid) == "" {
		return Invite{}, ErrMalformedInvite
	}
	orgProp := ev.Props.Get(ical.PropOrganizer)
	if orgProp == nil || strings.TrimSpace(orgProp.Value) == "" {
		return Invite{}, ErrMalformedInvite
	}
	organizer := addressFromCalAddress(orgProp.Value)
	if organizer == "" {
		return Invite{}, ErrMalformedInvite
	}
	start, err := ev.DateTimeStart(time.UTC)
	if err != nil || start.IsZero() {
		return Invite{}, ErrMalformedInvite
	}
	end, _ := ev.DateTimeEnd(time.UTC)

	summary, _ := ev.Props.Text(ical.PropSummary)
	description, _ := ev.Props.Text(ical.PropDescription)
	location, _ := ev.Props.Text(ical.PropLocation)
	seq := 0
	if seqProp := ev.Props.Get(ical.PropSequence); seqProp != nil {
		if n, convErr := seqProp.Int(); convErr == nil {
			seq = n
		}
	}

	inv := Invite{
		UID:            strings.TrimSpace(uid),
		Method:         method,
		Sequence:       seq,
		Summary:        strings.TrimSpace(summary),
		Description:    strings.TrimSpace(description),
		Location:       strings.TrimSpace(location),
		Organizer:      organizer,
		OrganizerName:  orgProp.Params.Get(ical.ParamCommonName),
		Start:          start,
		End:            end,
		AllDay:         isDateProp(startProp(ev)),
		sourceCalendar: cal,
	}
	for _, att := range ev.Props.Values(ical.PropAttendee) {
		email := addressFromCalAddress(att.Value)
		if email == "" {
			continue
		}
		inv.Attendees = append(inv.Attendees, Attendee{
			Email:    email,
			Name:     att.Params.Get(ical.ParamCommonName),
			PartStat: strings.ToUpper(att.Params.Get(ical.ParamParticipationStatus)),
		})
	}
	return inv, nil
}

func startProp(ev ical.Event) *ical.Prop {
	if p := ev.Props.Get(ical.PropDateTimeStart); p != nil {
		return p
	}
	return &ical.Prop{}
}

// BuildReply produces the METHOD:REPLY iCalendar bytes for inv, carrying
// a single ATTENDEE line for attendeeEmail with the chosen partStat.
// partStat must be one of ACCEPTED / DECLINED / TENTATIVE.
func BuildReply(inv Invite, attendeeEmail, attendeeName, partStat string) ([]byte, error) {
	partStat = strings.ToUpper(strings.TrimSpace(partStat))
	switch partStat {
	case PartStatAccepted, PartStatDeclined, PartStatTentative:
	default:
		return nil, fmt.Errorf("imip: unsupported PARTSTAT %q", partStat)
	}
	if strings.TrimSpace(attendeeEmail) == "" {
		return nil, errors.New("imip: reply needs an attendee email")
	}
	if strings.TrimSpace(inv.UID) == "" || strings.TrimSpace(inv.Organizer) == "" {
		return nil, ErrMalformedInvite
	}

	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//phpanel//webmail//EN")
	cal.Props.SetText(ical.PropMethod, "REPLY")

	ev := ical.NewEvent()
	ev.Props.SetText(ical.PropUID, inv.UID)
	ev.Props.Set(intProp(ical.PropSequence, inv.Sequence))
	if inv.Summary != "" {
		ev.Props.SetText(ical.PropSummary, inv.Summary)
	}
	if !inv.Start.IsZero() {
		setInviteTimeProp(ev, ical.PropDateTimeStart, inv.Start, inv.AllDay)
	}
	if !inv.End.IsZero() {
		setInviteTimeProp(ev, ical.PropDateTimeEnd, inv.End, inv.AllDay)
	}
	ev.Props.SetDateTime(ical.PropDateTimeStamp, replyStamp(inv))

	org := ical.NewProp(ical.PropOrganizer)
	org.Value = "mailto:" + inv.Organizer
	if inv.OrganizerName != "" {
		org.Params.Set(ical.ParamCommonName, inv.OrganizerName)
	}
	ev.Props.Set(org)

	att := ical.NewProp(ical.PropAttendee)
	att.Value = "mailto:" + strings.TrimSpace(attendeeEmail)
	att.Params.Set(ical.ParamParticipationStatus, partStat)
	att.Params.Set(ical.ParamRSVP, "FALSE")
	if strings.TrimSpace(attendeeName) != "" {
		att.Params.Set(ical.ParamCommonName, strings.TrimSpace(attendeeName))
	}
	ev.Props.Set(att)

	cal.Children = append(cal.Children, ev.Component)

	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, fmt.Errorf("imip: encode reply: %w", err)
	}
	return buf.Bytes(), nil
}

// BuildCalendarObject re-encodes the invite as a plain storable VEVENT
// (no METHOD) for writing into the recipient's own calendar, stamping
// the recipient's PARTSTAT on their ATTENDEE line so the saved event
// reflects how they replied. partStat may be empty to store without an
// attendance mark.
func BuildCalendarObject(inv Invite, attendeeEmail, partStat string) ([]byte, error) {
	if strings.TrimSpace(inv.UID) == "" || inv.Start.IsZero() {
		return nil, ErrMalformedInvite
	}
	partStat = strings.ToUpper(strings.TrimSpace(partStat))
	if partStat != "" && !isValidPartStat(partStat) {
		return nil, fmt.Errorf("imip: unsupported PARTSTAT %q", partStat)
	}

	cal := calendarObjectFromSource(inv, attendeeEmail, partStat)
	if cal == nil {
		cal = calendarObjectFromFields(inv, attendeeEmail, partStat)
	}

	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, fmt.Errorf("imip: encode calendar object: %w", err)
	}
	return buf.Bytes(), nil
}

func calendarObjectFromFields(inv Invite, attendeeEmail, partStat string) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//phpanel//webmail//EN")

	ev := ical.NewEvent()
	ev.Props.SetText(ical.PropUID, inv.UID)
	ev.Props.Set(intProp(ical.PropSequence, inv.Sequence))
	ev.Props.SetDateTime(ical.PropDateTimeStamp, replyStamp(inv))
	setInviteTimeProp(ev, ical.PropDateTimeStart, inv.Start, inv.AllDay)
	if !inv.End.IsZero() {
		setInviteTimeProp(ev, ical.PropDateTimeEnd, inv.End, inv.AllDay)
	}
	if inv.Summary != "" {
		ev.Props.SetText(ical.PropSummary, inv.Summary)
	}
	if inv.Location != "" {
		ev.Props.SetText(ical.PropLocation, inv.Location)
	}
	if inv.Description != "" {
		ev.Props.SetText(ical.PropDescription, inv.Description)
	}
	if inv.Organizer != "" {
		org := ical.NewProp(ical.PropOrganizer)
		org.Value = "mailto:" + inv.Organizer
		if inv.OrganizerName != "" {
			org.Params.Set(ical.ParamCommonName, inv.OrganizerName)
		}
		ev.Props.Set(org)
	}
	applyInviteAttendees(ev.Component, inv.Attendees, attendeeEmail, partStat)

	cal.Children = append(cal.Children, ev.Component)
	return cal
}

func calendarObjectFromSource(inv Invite, attendeeEmail, partStat string) *ical.Calendar {
	if inv.sourceCalendar == nil || inv.sourceCalendar.Component == nil {
		return nil
	}
	cal := ical.NewCalendar()
	cal.Props = cloneProps(inv.sourceCalendar.Props)
	delete(cal.Props, ical.PropMethod)
	if version, _ := cal.Props.Text(ical.PropVersion); strings.TrimSpace(version) == "" {
		cal.Props.SetText(ical.PropVersion, "2.0")
	}
	if prodID, _ := cal.Props.Text(ical.PropProductID); strings.TrimSpace(prodID) == "" {
		cal.Props.SetText(ical.PropProductID, "-//phpanel//webmail//EN")
	}

	targetUID := strings.TrimSpace(inv.UID)
	addedEvent := false
	for _, child := range inv.sourceCalendar.Children {
		if child == nil {
			continue
		}
		if child.Name != ical.CompEvent {
			cal.Children = append(cal.Children, cloneComponent(child))
			continue
		}
		uid, _ := child.Props.Text(ical.PropUID)
		if strings.TrimSpace(uid) != targetUID {
			continue
		}
		cloned := cloneComponent(child)
		ensureStoredEventDTStamp(cloned, inv)
		applyAttendeePartStat(cloned, attendeeEmail, partStat)
		cal.Children = append(cal.Children, cloned)
		addedEvent = true
	}
	if !addedEvent {
		return nil
	}
	return cal
}

// replyStamp picks the DTSTAMP for the reply: the invite start is a
// deterministic, test-stable anchor, falling back to the Unix epoch so
// encoding never emits a zero time.
func replyStamp(inv Invite) time.Time {
	if !inv.Start.IsZero() {
		return inv.Start.UTC()
	}
	return time.Unix(0, 0).UTC()
}

func intProp(name string, v int) *ical.Prop {
	p := ical.NewProp(name)
	p.Value = strconv.Itoa(v)
	return p
}

func isValidPartStat(partStat string) bool {
	switch partStat {
	case PartStatAccepted, PartStatDeclined, PartStatTentative:
		return true
	default:
		return false
	}
}

func setInviteTimeProp(ev *ical.Event, name string, t time.Time, allDay bool) {
	if allDay {
		ev.Props.SetDate(name, t)
		return
	}
	ev.Props.SetDateTime(name, t.UTC())
}

func applyInviteAttendees(comp *ical.Component, attendees []Attendee, attendeeEmail, partStat string) {
	owner := strings.TrimSpace(attendeeEmail)
	ownerMatched := false
	for _, source := range attendees {
		email := strings.TrimSpace(source.Email)
		if email == "" {
			continue
		}
		ps := strings.ToUpper(strings.TrimSpace(source.PartStat))
		if owner != "" && strings.EqualFold(email, owner) {
			ps = partStat
			ownerMatched = true
		}
		addAttendee(comp, email, strings.TrimSpace(source.Name), ps)
	}
	if owner != "" && !ownerMatched {
		addAttendee(comp, owner, "", partStat)
	}
}

func addAttendee(comp *ical.Component, email, name, partStat string) {
	att := ical.NewProp(ical.PropAttendee)
	att.Value = "mailto:" + email
	if name != "" {
		att.Params.Set(ical.ParamCommonName, name)
	}
	if partStat != "" {
		att.Params.Set(ical.ParamParticipationStatus, partStat)
		att.Params.Set(ical.ParamRSVP, "FALSE")
	}
	comp.Props.Add(att)
}

func applyAttendeePartStat(comp *ical.Component, attendeeEmail, partStat string) {
	owner := strings.TrimSpace(attendeeEmail)
	if owner == "" {
		return
	}
	key := ical.PropAttendee
	attendees := comp.Props[key]
	matched := false
	for i := range attendees {
		email := addressFromCalAddress(attendees[i].Value)
		if !strings.EqualFold(email, owner) {
			continue
		}
		if attendees[i].Params == nil {
			attendees[i].Params = ical.Params{}
		}
		if partStat != "" {
			attendees[i].Params.Set(ical.ParamParticipationStatus, partStat)
			attendees[i].Params.Set(ical.ParamRSVP, "FALSE")
		}
		matched = true
	}
	comp.Props[key] = attendees
	if !matched {
		addAttendee(comp, owner, "", partStat)
	}
}

func ensureStoredEventDTStamp(comp *ical.Component, inv Invite) {
	if len(comp.Props[ical.PropDateTimeStamp]) == 1 {
		return
	}
	prop := ical.NewProp(ical.PropDateTimeStamp)
	prop.SetDateTime(replyStamp(inv))
	comp.Props[ical.PropDateTimeStamp] = []ical.Prop{*prop}
}

func cloneComponent(comp *ical.Component) *ical.Component {
	if comp == nil {
		return nil
	}
	out := &ical.Component{
		Name:  comp.Name,
		Props: cloneProps(comp.Props),
	}
	if len(comp.Children) > 0 {
		out.Children = make([]*ical.Component, 0, len(comp.Children))
		for _, child := range comp.Children {
			if child != nil {
				out.Children = append(out.Children, cloneComponent(child))
			}
		}
	}
	return out
}

func cloneProps(props ical.Props) ical.Props {
	out := make(ical.Props, len(props))
	for name, values := range props {
		cloned := make([]ical.Prop, len(values))
		for i, prop := range values {
			cloned[i] = cloneProp(prop)
		}
		out[name] = cloned
	}
	return out
}

func cloneProp(prop ical.Prop) ical.Prop {
	out := prop
	out.Params = cloneParams(prop.Params)
	return out
}

func cloneParams(params ical.Params) ical.Params {
	out := make(ical.Params, len(params))
	for name, values := range params {
		out[name] = append([]string(nil), values...)
	}
	return out
}

// extractCalendarPart walks the MIME tree and returns the bytes of the
// first text/calendar part, or ErrNoInvite when none is present.
func extractCalendarPart(raw []byte) ([]byte, error) {
	mr, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedInvite, err)
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMalformedInvite, err)
		}
		ctype, _, mtErr := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if mtErr != nil {
			continue
		}
		if !strings.EqualFold(ctype, "text/calendar") {
			continue
		}
		body, readErr := io.ReadAll(part.Body)
		if readErr != nil {
			return nil, fmt.Errorf("%w: read calendar part: %v", ErrMalformedInvite, readErr)
		}
		return body, nil
	}
	return nil, ErrNoInvite
}

// addressFromCalAddress strips the "mailto:" scheme (case-insensitive)
// and surrounding whitespace from an iCalendar CAL-ADDRESS value.
func addressFromCalAddress(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 7 && strings.EqualFold(v[:7], "mailto:") {
		v = v[7:]
	}
	return strings.TrimSpace(v)
}

func isDateProp(prop *ical.Prop) bool {
	if prop == nil {
		return false
	}
	if strings.EqualFold(prop.Params.Get(ical.ParamValue), string(ical.ValueDate)) {
		return true
	}
	return len(strings.TrimSpace(prop.Value)) == len("20060102")
}
