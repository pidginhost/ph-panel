// RPC event handlers (Event/query, Event/set).
//
// Event/query expands each calendar object into the flat, per-occurrence
// EventInstanceWire shape the SPA grid renders: a non-recurring VEVENT
// yields one "master" instance; a recurring VEVENT is expanded over the
// requested window via rrule-go, honouring EXDATE, and RECURRENCE-ID
// override components replace the generated occurrence at their slot.
//
// Event/set creates, updates, and deletes calendar objects. Updates
// fetch-then-patch the master VEVENT so recurrence rules and unknown
// properties authored by desktop CalDAV clients survive ordinary SPA edits.

package caldav

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	goical "github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"
	"github.com/teambition/rrule-go"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/icaltz"
)

// EventInstanceWire is one expanded occurrence the SPA grid renders. Field
// tags match the hand-written TypeScript EventInstanceWire.
type EventInstanceWire struct {
	EventID          string `json:"event_id"`
	CalendarID       string `json:"calendar_id"`
	ETag             string `json:"etag,omitempty"`
	RecurrenceKey    string `json:"recurrence_key"`
	StartsAt         string `json:"starts_at"`
	EndsAt           string `json:"ends_at"`
	OriginalStartsAt string `json:"original_starts_at,omitempty"`
	AllDay           bool   `json:"all_day"`
	Summary          string `json:"summary"`
	Location         string `json:"location,omitempty"`
	RRule            string `json:"rrule,omitempty"`
	Timezone         string `json:"timezone,omitempty"`
	IsException      bool   `json:"is_exception"`
}

// EventQueryIn is the Event/query request.
type EventQueryIn struct {
	CalendarIDs []string `json:"calendar_ids"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
}

// EventQueryOut is the Event/query response.
type EventQueryOut struct {
	List []EventInstanceWire `json:"list"`
	// Incomplete says that List misses occurrences because of a limit.
	Incomplete bool `json:"incomplete,omitempty"`
}

// eventPatch is the per-event payload in Event/set create/update maps.
type eventPatch struct {
	Mode     string  `json:"mode"`
	IfMatch  string  `json:"if_match"`
	Summary  *string `json:"summary"`
	Location *string `json:"location"`
	Dtstart  string  `json:"dtstart"`
	Dtend    string  `json:"dtend"`
	AllDay   bool    `json:"all_day"`
	// RRule is a pointer so an update can distinguish three intents:
	// nil = leave the recurrence rule untouched (drag/resize, which must
	// preserve recurrence); "" = clear the rule (make it a single event);
	// non-empty = set/replace the RRULE. On create, nil/"" mean no rule.
	RRule *string `json:"rrule"`
}

// EventSetIn is the Event/set request.
type EventSetIn struct {
	CalendarID string                `json:"calendar_id"`
	Create     map[string]eventPatch `json:"create"`
	Update     map[string]eventPatch `json:"update"`
	Destroy    []string              `json:"destroy"`
}

type problemWire struct {
	Type   string `json:"type,omitempty"`
	Title  string `json:"title,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// EventSetOut is the JMAP-shape Event/set response.
type EventSetOut struct {
	Created      map[string]any         `json:"created,omitempty"`
	Updated      map[string]any         `json:"updated,omitempty"`
	Destroyed    []string               `json:"destroyed,omitempty"`
	NotCreated   map[string]problemWire `json:"not_created,omitempty"`
	NotUpdated   map[string]problemWire `json:"not_updated,omitempty"`
	NotDestroyed map[string]problemWire `json:"not_destroyed,omitempty"`
}

// eventBackend is the slice of the CalDAV backend the event handlers need.
// The unexported path methods are declared here so *AgentBackend (same
// package) satisfies it and tests can fake the whole surface.
type eventBackend interface {
	panelCalendarPath(accountID uuid.UUID, slug string) string
	panelResourcePath(accountID uuid.UUID, slug, resource string) string
	QueryCalendarObjects(ctx context.Context, urlPath string, q *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error)
	GetCalendarObject(ctx context.Context, urlPath string, req *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error)
	PutCalendarObject(ctx context.Context, urlPath string, cal *goical.Calendar, opts *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error)
	DeleteCalendarObject(ctx context.Context, urlPath string) error
}

const recurrenceKeyMaster = "master"

// One mailbox must not be able to fill the memory of the shared process, and
// an invitation can carry any rule its sender likes.
const (
	// maxEventWindow covers a year view with its leading and trailing weeks.
	maxEventWindow         = 400 * 24 * time.Hour
	maxOccurrencesPerEvent = 2000
	maxEventQueryBytes     = 16 << 20
	// maxEventBytes is the share of one event, so it cannot hide the others.
	maxEventBytes = 1 << 20
	// maxOccurrenceText shortens the texts of repeated occurrences, in
	// characters.
	maxOccurrenceText = 200
	// maxTimeRangeValues caps the dates one object makes a CalDAV time-range
	// filter parse.
	maxTimeRangeValues = 1000
	// maxSeriesAge is just below the 290 years after which rrule-go ends
	// every series. Some clients store a birthday without a year as 1604.
	maxSeriesAge = 290 * 365 * 24 * time.Hour
)

// EventQuery returns the Event/query RPC handler.
func EventQuery(
	backend eventBackend,
	reveal sessionPasswordRevealer,
	getSess sessionGetter,
) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if backend == nil || reveal == nil || getSess == nil {
			return nil, rpcInternalProblem("Event/query is not wired")
		}
		var in EventQueryIn
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, rpcInvalidArgs("Event/query: malformed arguments")
			}
		}
		winStart, err := time.Parse(time.RFC3339, in.Start)
		if err != nil {
			return nil, rpcInvalidArgs("Event/query: start must be RFC3339")
		}
		winEnd, err := time.Parse(time.RFC3339, in.End)
		if err != nil {
			return nil, rpcInvalidArgs("Event/query: end must be RFC3339")
		}
		if !winEnd.After(winStart) {
			return nil, rpcInvalidArgs("Event/query: end must be after start")
		}
		if winEnd.Sub(winStart) > maxEventWindow {
			return nil, rpcInvalidArgs("Event/query: the time range is too long")
		}

		sess, ok := getSess(ctx)
		if !ok || sess.ID == uuid.Nil {
			return nil, rpcUnauthenticatedProblem()
		}
		out := EventQueryOut{List: []EventInstanceWire{}}
		err = reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
			authCtx, cred, idErr := authContextForSession(ctx, s, pw)
			if idErr != nil {
				return idErr
			}
			defer cred.clear()
			budget := maxEventQueryBytes
			for _, calID := range in.CalendarIDs {
				if !ValidSlug(calID) {
					continue
				}
				collection := backend.panelCalendarPath(s.EmailAccountID, calID)
				// expandEvent applies the window, so no filter is needed here.
				objs, qErr := backend.QueryCalendarObjects(authCtx, collection, nil)
				if qErr != nil {
					return qErr
				}
				for i := range objs {
					if err := ctx.Err(); err != nil {
						return err
					}
					list, complete := expandEvent(ctx, &objs[i], calID, winStart, winEnd)
					if err := ctx.Err(); err != nil {
						return err
					}
					out.Incomplete = out.Incomplete || !complete
					share := maxEventBytes
					for _, inst := range list {
						row, err := json.Marshal(inst)
						if err != nil {
							return err
						}
						if len(row) >= share {
							out.Incomplete = true
							break
						}
						if len(row) >= budget {
							out.Incomplete = true
							return nil
						}
						// The comma between two rows counts too.
						share -= len(row) + 1
						budget -= len(row) + 1
						out.List = append(out.List, inst)
					}
				}
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return nil, rpcUnauthenticatedProblem()
			}
			return nil, err
		}
		return out, nil
	}
}

// EventSet returns the Event/set RPC handler.
func EventSet(
	backend eventBackend,
	reveal sessionPasswordRevealer,
	getSess sessionGetter,
) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if backend == nil || reveal == nil || getSess == nil {
			return nil, rpcInternalProblem("Event/set is not wired")
		}
		var in EventSetIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, rpcInvalidArgs("Event/set: malformed arguments")
		}
		if !ValidSlug(in.CalendarID) {
			return nil, rpcInvalidArgs("Event/set: calendar_id must be a valid calendar")
		}
		sess, ok := getSess(ctx)
		if !ok || sess.ID == uuid.Nil {
			return nil, rpcUnauthenticatedProblem()
		}
		out := EventSetOut{}
		err := reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
			authCtx, cred, idErr := authContextForSession(ctx, s, pw)
			if idErr != nil {
				return idErr
			}
			defer cred.clear()
			applyEventCreates(authCtx, backend, s.EmailAccountID, in.CalendarID, in.Create, &out)
			applyEventUpdates(authCtx, backend, s.EmailAccountID, in.CalendarID, in.Update, &out)
			applyEventDestroys(authCtx, backend, s.EmailAccountID, in.CalendarID, in.Destroy, &out)
			return nil
		})
		if err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return nil, rpcUnauthenticatedProblem()
			}
			return nil, err
		}
		return out, nil
	}
}

// authContextForSession stamps the (account, owner, credential) contract
// the DAV backend reads. The credential is owned by the revealed buffer;
// the caller must finish backend calls before the reveal callback returns.
func authContextForSession(ctx context.Context, s session.Session, pw []byte) (context.Context, *credentialState, error) {
	owner := strings.TrimSpace(s.OwnerEmail)
	if s.EmailAccountID == uuid.Nil || owner == "" {
		return nil, nil, rpcInternalProblem("session has no mailbox identity")
	}
	cred := newCredentialState(pw)
	return context.WithValue(
		ContextWithAccount(ctx, s.EmailAccountID, owner),
		ctxCred,
		cred,
	), cred, nil
}

// ----- create / update / destroy -----

func applyEventCreates(ctx context.Context, b eventBackend, acct uuid.UUID, slug string, creates map[string]eventPatch, out *EventSetOut) {
	for clientID, patch := range creates {
		uid := uuid.NewString()
		cal, err := buildEventCalendar(uid, patch)
		if err != nil {
			recordProblem(&out.NotCreated, clientID, err)
			continue
		}
		path := b.panelResourcePath(acct, slug, uid+".ics")
		// If-None-Match: * makes the PUT create-only so a UID collision
		// never clobbers an existing object.
		obj, err := b.PutCalendarObject(ctx, path, cal, &wcaldav.PutCalendarObjectOptions{
			IfNoneMatch: webdav.ConditionalMatch("*"),
		})
		if err != nil {
			recordProblem(&out.NotCreated, clientID, err)
			continue
		}
		if out.Created == nil {
			out.Created = map[string]any{}
		}
		out.Created[clientID] = map[string]string{"event_id": uid, "etag": etagOf(obj)}
	}
}

func applyEventUpdates(ctx context.Context, b eventBackend, acct uuid.UUID, slug string, updates map[string]eventPatch, out *EventSetOut) {
	for eventID, patch := range updates {
		if !isSafeResourceID(eventID) {
			recordProblem(&out.NotUpdated, eventID, rpcInvalidArgs("invalid event id"))
			continue
		}
		ifMatch := strings.TrimSpace(patch.IfMatch)
		if ifMatch == "" {
			recordProblem(&out.NotUpdated, eventID, rpcInvalidArgs("if_match is required"))
			continue
		}
		path := b.panelResourcePath(acct, slug, eventID+".ics")
		existing, err := b.GetCalendarObject(ctx, path, nil)
		if err != nil || existing == nil || existing.Data == nil {
			recordProblem(&out.NotUpdated, eventID, orErr(err, "event not found"))
			continue
		}
		if err := patchMasterEvent(existing.Data, patch); err != nil {
			recordProblem(&out.NotUpdated, eventID, err)
			continue
		}
		opts := &wcaldav.PutCalendarObjectOptions{}
		opts.IfMatch = webdav.ConditionalMatch(ifMatch)
		obj, err := b.PutCalendarObject(ctx, path, existing.Data, opts)
		if err != nil {
			recordProblem(&out.NotUpdated, eventID, err)
			continue
		}
		if out.Updated == nil {
			out.Updated = map[string]any{}
		}
		out.Updated[eventID] = map[string]string{"etag": etagOf(obj)}
	}
}

func applyEventDestroys(ctx context.Context, b eventBackend, acct uuid.UUID, slug string, destroy []string, out *EventSetOut) {
	for _, eventID := range destroy {
		if !isSafeResourceID(eventID) {
			recordProblem(&out.NotDestroyed, eventID, rpcInvalidArgs("invalid event id"))
			continue
		}
		path := b.panelResourcePath(acct, slug, eventID+".ics")
		if err := b.DeleteCalendarObject(ctx, path); err != nil {
			recordProblem(&out.NotDestroyed, eventID, err)
			continue
		}
		out.Destroyed = append(out.Destroyed, eventID)
	}
}

// ----- iCalendar build / patch -----

func buildEventCalendar(uid string, patch eventPatch) (*goical.Calendar, error) {
	start, end, err := patchTimes(patch)
	if err != nil {
		return nil, err
	}
	ev := goical.NewEvent()
	ev.Props.SetText(goical.PropUID, uid)
	ev.Props.SetDateTime(goical.PropDateTimeStamp, time.Now().UTC())
	setEventStartEnd(ev, start, end, patch.AllDay)
	if patch.Summary != nil {
		ev.Props.SetText(goical.PropSummary, strings.TrimSpace(*patch.Summary))
	}
	if patch.Location != nil && strings.TrimSpace(*patch.Location) != "" {
		ev.Props.SetText(goical.PropLocation, strings.TrimSpace(*patch.Location))
	}
	if patch.RRule != nil {
		if r := normaliseRRule(*patch.RRule); r != "" {
			setRRuleProp(ev.Component, r)
		}
	}
	cal := goical.NewCalendar()
	cal.Props.SetText(goical.PropProductID, "-//phpanel//webmail//EN")
	cal.Props.SetText(goical.PropVersion, "2.0")
	cal.Children = append(cal.Children, ev.Component)
	return cal, nil
}

// patchMasterEvent applies the provided fields to the master VEVENT in
// place. Omitted fields, UID, and unknown authored properties stay intact.
func patchMasterEvent(cal *goical.Calendar, patch eventPatch) error {
	comp := masterEventComponent(cal)
	if comp == nil {
		return rpcInvalidArgs("calendar object has no event")
	}
	if patch.Summary != nil {
		comp.Props.SetText(goical.PropSummary, strings.TrimSpace(*patch.Summary))
	}
	if patch.Location != nil {
		comp.Props.SetText(goical.PropLocation, strings.TrimSpace(*patch.Location))
	}
	if patch.Dtstart != "" || patch.Dtend != "" {
		start, end, err := patchTimes(patch)
		if err != nil {
			return err
		}
		ev := &goical.Event{Component: comp}
		setEventStartEnd(ev, start, end, patch.AllDay)
	}
	// RRule is patched only when the client sent the field (pointer set).
	// nil preserves any existing recurrence (drag/resize); "" clears it;
	// a value replaces it. This is what lets the recurrence editor make a
	// single event recurring or vice versa without a drag wiping the rule.
	if patch.RRule != nil {
		previous := currentRRule(comp)
		next := normaliseRRule(*patch.RRule)
		if next != "" {
			setRRuleProp(comp, next)
		} else {
			delete(comp.Props, goical.PropRecurrenceRule)
		}
		if previous != next {
			pruneRecurrenceArtifacts(cal, comp)
		}
	}
	comp.Props.SetDateTime(goical.PropDateTimeStamp, time.Now().UTC())
	return nil
}

// normaliseRRule trims an optional "RRULE:" prefix and surrounding space.
func normaliseRRule(raw string) string {
	rule := strings.TrimSpace(raw)
	if len(rule) >= len("RRULE:") && strings.EqualFold(rule[:len("RRULE:")], "RRULE:") {
		return strings.TrimSpace(rule[len("RRULE:"):])
	}
	return rule
}

func currentRRule(comp *goical.Component) string {
	if comp == nil {
		return ""
	}
	if p := comp.Props.Get(goical.PropRecurrenceRule); p != nil {
		return normaliseRRule(p.Value)
	}
	return ""
}

func pruneRecurrenceArtifacts(cal *goical.Calendar, master *goical.Component) {
	delete(master.Props, goical.PropExceptionDates)
	delete(master.Props, goical.PropRecurrenceDates)

	children := cal.Children[:0]
	for _, child := range cal.Children {
		if child.Name == goical.CompEvent && child != master && child.Props.Get(goical.PropRecurrenceID) != nil {
			continue
		}
		children = append(children, child)
	}
	cal.Children = children
}

// setRRuleProp writes the RRULE as a raw RECUR value. SetText must not be
// used: it would escape the ';' and ',' that delimit RRULE parts and tag
// the property VALUE=TEXT, producing an unparseable rule.
func setRRuleProp(comp *goical.Component, rule string) {
	comp.Props[goical.PropRecurrenceRule] = []goical.Prop{
		{Name: goical.PropRecurrenceRule, Value: rule},
	}
}

func patchTimes(patch eventPatch) (time.Time, time.Time, error) {
	start, err := parseEventWireTime(patch.Dtstart, patch.AllDay)
	if err != nil {
		return time.Time{}, time.Time{}, rpcInvalidArgs("invalid dtstart")
	}
	end, err := parseEventWireTime(patch.Dtend, patch.AllDay)
	if err != nil {
		return time.Time{}, time.Time{}, rpcInvalidArgs("invalid dtend")
	}
	if !end.After(start) {
		if patch.AllDay {
			end = start.AddDate(0, 0, 1)
		} else {
			end = start.Add(time.Hour)
		}
	}
	return start, end, nil
}

func setEventStartEnd(ev *goical.Event, start, end time.Time, allDay bool) {
	if allDay {
		setDateProp(ev.Component, goical.PropDateTimeStart, start)
		setDateProp(ev.Component, goical.PropDateTimeEnd, end)
		return
	}
	ev.Props.SetDateTime(goical.PropDateTimeStart, start.UTC())
	ev.Props.SetDateTime(goical.PropDateTimeEnd, end.UTC())
}

func setDateProp(comp *goical.Component, name string, t time.Time) {
	prop := &goical.Prop{Name: name, Value: t.Format("20060102")}
	prop.Params = goical.Params{}
	prop.Params.Set(goical.ParamValue, string(goical.ValueDate))
	comp.Props[name] = []goical.Prop{*prop}
}

// ----- expansion -----

// expandEvent lists the occurrences of one object in the window. The second
// result is false when a limit left some out. It stops early when ctx ends.
func expandEvent(ctx context.Context, obj *wcaldav.CalendarObject, calendarID string, winStart, winEnd time.Time) ([]EventInstanceWire, bool) {
	if obj == nil || obj.Data == nil {
		return nil, true
	}
	eventID := eventIDFromPath(obj.Path)
	if eventID == "" {
		return nil, true
	}
	icaltz.Normalize(obj.Data)
	// Preserve the etag verbatim (quotes included) so the SPA can round it
	// back as a byte-exact If-Match on update.
	etag := obj.ETag

	var master *goical.Component
	var overrideComps []*goical.Component
	for _, child := range obj.Data.Children {
		if child.Name != goical.CompEvent {
			continue
		}
		if rid := child.Props.Get(goical.PropRecurrenceID); rid != nil {
			overrideComps = append(overrideComps, child)
			continue
		}
		if master == nil {
			master = child
		}
	}
	if master == nil {
		return nil, true
	}

	allDay := isAllDayProp(master.Props.Get(goical.PropDateTimeStart))
	mStart, err := propDateTime(master, goical.PropDateTimeStart)
	if err != nil {
		return nil, true
	}
	defaultLoc := mStart.Location()
	mEnd := eventEnd(master, mStart, allDay, defaultLoc)
	duration := mEnd.Sub(mStart)
	summary, _ := master.Props.Text(goical.PropSummary)
	location, _ := master.Props.Text(goical.PropLocation)
	rruleStr := ""
	if p := master.Props.Get(goical.PropRecurrenceRule); p != nil {
		rruleStr = p.Value
	}

	base := EventInstanceWire{
		EventID:    eventID,
		CalendarID: calendarID,
		ETag:       etag,
		AllDay:     allDay,
		Summary:    summary,
		Location:   location,
		RRule:      rruleStr,
	}

	overrides := map[string]eventOverride{}
	for _, child := range overrideComps {
		if ctx.Err() != nil {
			return nil, false
		}
		t, err := recurrenceIDTime(child, defaultLoc, mStart, allDay)
		if err != nil {
			continue
		}
		overrides[recurrenceKey(t)] = eventOverride{component: child, recurrence: t}
	}

	var out []EventInstanceWire
	if rruleStr == "" && master.Props.Get(goical.PropRecurrenceDates) == nil && master.Props.Get(goical.PropExceptionDates) == nil {
		if !overlaps(mStart, mEnd, winStart, winEnd) {
			return nil, true
		}
		inst := base
		inst.RecurrenceKey = recurrenceKeyMaster
		inst.StartsAt = formatWireTime(mStart, allDay)
		inst.EndsAt = formatWireTime(mEnd, allDay)
		return append(out, inst), true
	}

	occurrences, complete := expandRecurrence(ctx, master, mStart, rruleStr, duration, allDay, winStart, winEnd)
	for _, occ := range occurrences {
		occEnd := occ.Add(duration)
		if !overlaps(occ, occEnd, winStart, winEnd) {
			continue
		}
		key := recurrenceKey(occ)
		if ov, ok := overrides[key]; ok {
			if ovStart, ovEnd, _, err := eventTimeRange(ov.component, defaultLoc, allDay); err == nil && overlaps(ovStart, ovEnd, winStart, winEnd) {
				out = append(out, overrideInstance(
					base,
					ov.component,
					recurrenceKeyForOccurrence(occ, mStart),
					formatWireTime(ov.recurrence, allDay),
					defaultLoc,
					allDay,
				))
			}
			delete(overrides, key)
			continue
		}
		inst := base
		inst.RecurrenceKey = recurrenceKeyForOccurrence(occ, mStart)
		if inst.RecurrenceKey != recurrenceKeyMaster {
			// Clients edit a series through its master, so only that one
			// needs the full texts.
			inst.Summary = shortenText(inst.Summary)
			inst.Location = shortenText(inst.Location)
		}
		inst.OriginalStartsAt = formatWireTime(occ, allDay)
		inst.StartsAt = formatWireTime(occ, allDay)
		inst.EndsAt = formatWireTime(occEnd, allDay)
		out = append(out, inst)
	}
	// Overrides whose recurrence-id fell outside the generated set (e.g.
	// moved into the window) still render.
	for _, ov := range overrides {
		if ctx.Err() != nil {
			return nil, false
		}
		ovStart, ovEnd, _, err := eventTimeRange(ov.component, defaultLoc, allDay)
		if err != nil || !overlaps(ovStart, ovEnd, winStart, winEnd) {
			continue
		}
		if len(out) >= maxOccurrencesPerEvent {
			return out, false
		}
		out = append(out, overrideInstance(
			base,
			ov.component,
			recurrenceKeyForOccurrence(ov.recurrence, mStart),
			formatWireTime(ov.recurrence, allDay),
			defaultLoc,
			allDay,
		))
	}
	return out, complete
}

func shortenText(text string) string {
	count := 0
	for i := range text {
		if count == maxOccurrenceText {
			return text[:i] + "..."
		}
		count++
	}
	return text
}

type eventOverride struct {
	component  *goical.Component
	recurrence time.Time
}

func overrideInstance(base EventInstanceWire, comp *goical.Component, key, originalStart string, defaultLoc *time.Location, fallbackAllDay bool) EventInstanceWire {
	inst := base
	inst.RecurrenceKey = key
	inst.IsException = true
	inst.OriginalStartsAt = originalStart
	if s, _ := comp.Props.Text(goical.PropSummary); s != "" {
		inst.Summary = s
	}
	if l, _ := comp.Props.Text(goical.PropLocation); l != "" {
		inst.Location = l
	}
	start, end, allDay, err := eventTimeRange(comp, defaultLoc, fallbackAllDay)
	if err == nil {
		inst.AllDay = allDay
		inst.StartsAt = formatWireTime(start, allDay)
		inst.EndsAt = formatWireTime(end, allDay)
	}
	return inst
}

func expandRecurrence(ctx context.Context, master *goical.Component, dtstart time.Time, rruleStr string, duration time.Duration, allDay bool, winStart, winEnd time.Time) ([]time.Time, bool) {
	set := &rrule.Set{}
	complete := true
	if rule := normaliseRRule(rruleStr); rule != "" {
		opt := expansionOptions(rule, dtstart.Location())
		if opt != nil {
			opt.Dtstart = dtstart
			if opt.Until.IsZero() || opt.Until.After(winEnd) {
				opt.Until = winEnd
			}
			if rr, err := rrule.NewRRule(*opt); err == nil {
				set.RRule(rr)
			}
		}
		complete = set.GetRRule() != nil || !dtstart.Before(winEnd)
	}
	// A series can consist of explicit dates alone. Its first date and
	// fallback dates for unsupported rules still respect exclusions.
	if set.GetRRule() == nil {
		set.RDate(dtstart)
	}
	for _, date := range recurrenceDates(ctx, master, goical.PropRecurrenceDates, dtstart, allDay) {
		set.RDate(date)
	}
	for _, ex := range recurrenceDates(ctx, master, goical.PropExceptionDates, dtstart, allDay) {
		set.ExDate(ex)
	}
	if ctx.Err() != nil {
		return nil, false
	}
	// Widen the lower bound by the event duration so occurrences that start
	// before the window but overlap it still surface.
	from := winStart.Add(-duration)
	next := set.Iterator()
	var out []time.Time
	for {
		if ctx.Err() != nil {
			return nil, false
		}
		occ, ok := next()
		if !ok || !occ.Before(winEnd) {
			return out, complete
		}
		if !occ.After(from) {
			continue
		}
		if len(out) == maxOccurrencesPerEvent {
			return out, false
		}
		out = append(out, occ)
	}
}

func expansionOptions(rule string, loc *time.Location) *rrule.ROption {
	if len(rule) > 1024 {
		return nil
	}
	opt, err := rrule.StrToROptionInLocation(strings.ToUpper(rule), loc)
	if err != nil || !expandableRule(rule, opt) {
		return nil
	}
	return opt
}

// expandableRule reports whether a rule is cheap enough to expand. It turns
// down rules that repeat within the day more than 24 times, and values that
// make rrule-go loop without end or index out of range.
func expandableRule(rule string, opt *rrule.ROption) bool {
	if opt.Interval > 10_000 || len(opt.Byeaster) > 0 {
		return false
	}
	// A small explicit count bounds simple intervals. BY filters can
	// prevent the iterator from ever reaching that count.
	if opt.Freq > rrule.DAILY {
		return opt.Count > 0 && opt.Count <= maxOccurrencesPerEvent && !strings.Contains(strings.ToUpper(rule), "BY")
	}
	if max(1, len(opt.Byhour))*max(1, len(opt.Byminute))*max(1, len(opt.Bysecond)) > 24 {
		return false
	}
	// BYDAY=20MO counts within the year. Within a month five is the most.
	if opt.Freq == rrule.YEARLY && len(opt.Bymonth) == 0 {
		return true
	}
	return !slices.ContainsFunc(opt.Byweekday, func(day rrule.Weekday) bool {
		return day.N() > 5 || day.N() < -5
	})
}

// matchCalendarObject is wcaldav.Match with a bound on the work a time range
// can cause. An object whose range cannot be evaluated is returned: the DAV
// client filters again, and leaving it out would hide the event.
func matchCalendarObject(filter wcaldav.CompFilter, obj *wcaldav.CalendarObject) (bool, error) {
	recurring, values := 0, 0
	if canMatchTimeRange(filter, obj.Data.Component, &recurring, &values) {
		if ok, err := wcaldav.Match(overlapFilter(filter, obj.Data.Component), obj); err == nil {
			return ok, nil
		}
	}
	return wcaldav.Match(withoutTimeRange(filter), obj)
}

// The DAV library tests recurring start times only and excludes a
// single event exactly at the lower bound. Widen that bound for VEVENT
// so overlapping events reach the client. Never mutate the shared query.
func overlapFilter(filter wcaldav.CompFilter, comp *goical.Component) wcaldav.CompFilter {
	filter.Comps = slices.Clone(filter.Comps)
	for i, child := range filter.Comps {
		if child.Name != goical.CompEvent || child.Start.IsZero() {
			continue
		}
		var padding time.Duration
		for _, event := range comp.Children {
			if event.Name != goical.CompEvent {
				continue
			}
			ev := goical.Event{Component: event}
			start, startErr := ev.DateTimeStart(child.Start.Location())
			end, endErr := ev.DateTimeEnd(child.Start.Location())
			if startErr != nil || endErr != nil {
				continue
			}
			if currentRRule(event) != "" {
				padding = max(padding, end.Sub(start)-time.Nanosecond)
			} else if start.Equal(child.Start) {
				padding = max(padding, time.Nanosecond)
			} else if start.Before(child.Start) && end.Equal(child.End) {
				// The library's covers-range test is strict at both ends.
				filter.Comps[i].End = child.End.Add(-time.Nanosecond)
			}
		}
		if padding > maxEventWindow {
			return withoutTimeRange(filter)
		}
		filter.Comps[i].Start = child.Start.Add(-padding)
	}
	return filter
}

// canMatchTimeRange walks the components wcaldav.Match evaluates a time range
// on. All components of a calendar object share one series (RFC 4791, section
// 4.1), so a second rule is not evaluated.
func canMatchTimeRange(filter wcaldav.CompFilter, comp *goical.Component, recurring, values *int) bool {
	if comp.Name != filter.Name {
		return true
	}
	if !filter.Start.IsZero() {
		*values += 1 + len(comp.Props[goical.PropExceptionDates]) + len(comp.Props[goical.PropRecurrenceDates])
		// go-ical ignores RDATE without RRULE. Leave this range to
		// the client instead of dropping explicit occurrences.
		if comp.Props.Get(goical.PropRecurrenceDates) != nil && currentRRule(comp) == "" {
			return false
		}
		if rule := currentRRule(comp); rule != "" {
			*recurring++
			if expansionOptions(rule, time.UTC) == nil {
				return false
			}
			// wcaldav.Match finds no occurrence in a range without an end.
			if filter.End.IsZero() || filter.End.Sub(filter.Start) > maxEventWindow {
				return false
			}
			start, err := comp.Props.DateTime(goical.PropDateTimeStart, filter.Start.Location())
			if err != nil || filter.End.Sub(start) > maxSeriesAge {
				return false
			}
		}
		if *recurring > 1 || *values > maxTimeRangeValues {
			return false
		}
	}
	for _, childFilter := range filter.Comps {
		for _, child := range comp.Children {
			if !canMatchTimeRange(childFilter, child, recurring, values) {
				return false
			}
		}
	}
	return true
}

func withoutTimeRange(filter wcaldav.CompFilter) wcaldav.CompFilter {
	filter.Start, filter.End = time.Time{}, time.Time{}
	filter.Comps = slices.Clone(filter.Comps)
	for i := range filter.Comps {
		filter.Comps[i] = withoutTimeRange(filter.Comps[i])
	}
	filter.Props = slices.Clone(filter.Props)
	for i := range filter.Props {
		filter.Props[i].Start, filter.Props[i].End = time.Time{}, time.Time{}
	}
	return filter
}

func recurrenceDates(ctx context.Context, comp *goical.Component, name string, dtstart time.Time, allDay bool) []time.Time {
	var out []time.Time
	for _, p := range comp.Props[name] {
		for raw := range strings.SplitSeq(p.Value, ",") {
			if ctx.Err() != nil {
				return nil
			}
			if t, err := parseICalPropTime(&p, strings.TrimSpace(raw), dtstart.Location(), dtstart, allDay); err == nil {
				out = append(out, t)
			}
		}
	}
	return out
}

// ----- helpers -----

func masterEventComponent(cal *goical.Calendar) *goical.Component {
	for _, child := range cal.Children {
		if child.Name == goical.CompEvent && child.Props.Get(goical.PropRecurrenceID) == nil {
			return child
		}
	}
	return nil
}

func propDateTime(comp *goical.Component, name string) (time.Time, error) {
	return propDateTimeIn(comp, name, time.UTC)
}

func propDateTimeIn(comp *goical.Component, name string, loc *time.Location) (time.Time, error) {
	prop := comp.Props.Get(name)
	if prop == nil {
		return time.Time{}, fmt.Errorf("caldav: missing %s", name)
	}
	return prop.DateTime(loc)
}

func recurrenceIDTime(comp *goical.Component, defaultLoc *time.Location, dtstart time.Time, allDay bool) (time.Time, error) {
	prop := comp.Props.Get(goical.PropRecurrenceID)
	if prop == nil {
		return time.Time{}, fmt.Errorf("caldav: missing %s", goical.PropRecurrenceID)
	}
	return parseICalPropTime(prop, strings.TrimSpace(prop.Value), defaultLoc, dtstart, allDay)
}

func eventTimeRange(comp *goical.Component, defaultLoc *time.Location, fallbackAllDay bool) (time.Time, time.Time, bool, error) {
	allDay := fallbackAllDay
	if p := comp.Props.Get(goical.PropDateTimeStart); p != nil {
		allDay = isAllDayProp(p)
	}
	start, err := propDateTimeIn(comp, goical.PropDateTimeStart, defaultLoc)
	if err != nil {
		return time.Time{}, time.Time{}, false, err
	}
	return start, eventEnd(comp, start, allDay, defaultLoc), allDay, nil
}

func eventEnd(comp *goical.Component, start time.Time, allDay bool, loc *time.Location) time.Time {
	ev := &goical.Event{Component: comp}
	if end, err := ev.DateTimeEnd(loc); err == nil && end.After(start) {
		return end
	}
	return defaultEnd(start, allDay)
}

func isAllDayProp(p *goical.Prop) bool {
	if p == nil {
		return false
	}
	if strings.EqualFold(p.Params.Get(goical.ParamValue), string(goical.ValueDate)) {
		return true
	}
	return len(p.Value) == 8 // YYYYMMDD
}

func defaultEnd(start time.Time, allDay bool) time.Time {
	if allDay {
		return start.AddDate(0, 0, 1)
	}
	return start.Add(time.Hour)
}

func overlaps(start, end, winStart, winEnd time.Time) bool {
	return start.Before(winEnd) && end.After(winStart)
}

// recurrenceKey is the stable, opaque per-occurrence key the SPA pairs with
// RECURRENCE-ID overrides. UTC RFC3339 keeps it comparable across the
// generated set and the override map.
func recurrenceKey(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func recurrenceKeyForOccurrence(occ, masterStart time.Time) string {
	if occ.Equal(masterStart) {
		return recurrenceKeyMaster
	}
	return recurrenceKey(occ)
}

func formatWireTime(t time.Time, allDay bool) string {
	if allDay {
		return t.Format("2006-01-02")
	}
	return t.UTC().Format(time.RFC3339)
}

func parseEventWireTime(s string, allDay bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty time")
	}
	if allDay {
		return time.ParseInLocation("2006-01-02", s[:min(10, len(s))], time.UTC)
	}
	return time.Parse(time.RFC3339, s)
}

func parseICalPropTime(prop *goical.Prop, raw string, defaultLoc *time.Location, dtstart time.Time, allDay bool) (time.Time, error) {
	if raw == "" {
		return time.Time{}, errors.New("empty iCalendar time")
	}
	copyProp := *prop
	copyProp.Value = raw
	t, err := copyProp.DateTime(defaultLoc)
	if err != nil {
		return time.Time{}, err
	}
	if !allDay && isAllDayProp(&copyProp) {
		startInLoc := dtstart.In(defaultLoc)
		dateInLoc := t.In(defaultLoc)
		return time.Date(
			dateInLoc.Year(),
			dateInLoc.Month(),
			dateInLoc.Day(),
			startInLoc.Hour(),
			startInLoc.Minute(),
			startInLoc.Second(),
			startInLoc.Nanosecond(),
			defaultLoc,
		), nil
	}
	return t, nil
}

func eventIDFromPath(p string) string {
	trimmed := strings.TrimRight(p, "/")
	idx := strings.LastIndex(trimmed, "/")
	last := trimmed
	if idx >= 0 {
		last = trimmed[idx+1:]
	}
	return strings.TrimSuffix(last, ".ics")
}

// isSafeResourceID rejects event ids that could escape the calendar
// collection when composed into a resource path.
func isSafeResourceID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	if strings.ContainsAny(id, "/\\") || strings.Contains(id, "..") {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func etagOf(obj *wcaldav.CalendarObject) string {
	if obj == nil {
		return ""
	}
	return obj.ETag
}

func recordProblem(m *map[string]problemWire, id string, err error) {
	if *m == nil {
		*m = map[string]problemWire{}
	}
	var p *wmhttp.Problem
	if errors.As(err, &p) {
		(*m)[id] = problemWire{Type: p.Type, Title: p.Title, Detail: p.Detail}
		return
	}
	(*m)[id] = problemWire{
		Type:   "urn:phpanel:webmail:problem:eventSet",
		Title:  "event change failed",
		Detail: redactAgentError(err).Error(),
	}
}

func orErr(err error, fallback string) error {
	if err != nil {
		return err
	}
	return errors.New(fallback)
}

func rpcInvalidArgs(detail string) error {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "invalid arguments",
		Status: http.StatusBadRequest,
		Detail: detail,
	}
}
