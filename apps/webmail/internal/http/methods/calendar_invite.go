package methods

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/imip"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// InviteSource returns the raw RFC 5322 bytes of a message addressed by
// the canonical Email id parts. The adapter resolves the mailbox slug
// and fetches the envelope the iMIP parser reads.
type InviteSource interface {
	RawMessage(ctx context.Context, accountID uuid.UUID, mailboxID string, uid, uidvalidity uint32) ([]byte, error)
}

// CalendarReplySender emails the iCalendar REPLY (METHOD:REPLY) to the
// invitation organizer. From / SMTP identity is the session mailbox.
type CalendarReplySender interface {
	SendReply(ctx context.Context, accountID uuid.UUID, to, subject string, ics []byte) error
}

// ErrCalendarUnchanged reports an invitation that may not change the calendar.
var ErrCalendarUnchanged = errors.New("methods: the invitation may not change the calendar")

// CalendarInviteWriter stores the accepted event in the recipient's own
// calendar. A decline removes the event an earlier acceptance stored. Both
// take the invitation's event. They return ErrCalendarUnchanged when the
// invitation may not change the calendar, for example because the stored event
// has another organizer.
type CalendarInviteWriter interface {
	WriteAcceptedEvent(ctx context.Context, ics []byte) error
	RemoveEvent(ctx context.Context, ics []byte) error
}

// InviteAttendeeWire is one ATTENDEE row the invite card renders.
type InviteAttendeeWire struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	PartStat string `json:"part_stat,omitempty"`
}

// CalendarInviteOut is the Calendar/invite response. Found is false when
// the message carries no actionable REQUEST invite (no calendar part, a
// REPLY/CANCEL, or an undecodable part); the SPA then renders no card
// rather than surfacing an error.
type CalendarInviteOut struct {
	Found         bool                 `json:"found"`
	UID           string               `json:"uid,omitempty"`
	Summary       string               `json:"summary,omitempty"`
	Description   string               `json:"description,omitempty"`
	Location      string               `json:"location,omitempty"`
	Organizer     string               `json:"organizer,omitempty"`
	OrganizerName string               `json:"organizer_name,omitempty"`
	Start         string               `json:"start,omitempty"`
	End           string               `json:"end,omitempty"`
	AllDay        bool                 `json:"all_day"`
	Attendees     []InviteAttendeeWire `json:"attendees"`
	YourPartStat  string               `json:"your_part_stat,omitempty"`
}

type calendarInviteIn struct {
	EmailID string `json:"email_id"`
}

// CalendarInvite returns the Calendar/invite handler: it fetches the
// message, parses its invitation, and returns the card fields plus the
// session owner's current PARTSTAT.
func CalendarInvite(source InviteSource) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if source == nil {
			return nil, internalProblem("Calendar/invite is not wired")
		}
		var in calendarInviteIn
		if err := decodeArgs(raw, &in); err != nil {
			return nil, err
		}
		mb, uidvalidity, uid, parseOK := parseFullEmailID(in.EmailID)
		if !parseOK {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Calendar/invite requires a valid email id",
				Status: 400,
			}
		}
		rawMsg, err := source.RawMessage(ctx, s.EmailAccountID, mb, uid, uidvalidity)
		if err != nil {
			return nil, internalProblem("could not load message")
		}
		inv, parseErr := imip.ParseInvite(rawMsg)
		if parseErr == nil {
			return inviteToWire(inv, s.OwnerEmail), nil
		}
		// No actionable invite is a normal outcome, not an error: the SPA
		// calls this for every opened message and renders no card.
		return CalendarInviteOut{Found: false, Attendees: []InviteAttendeeWire{}}, nil
	}
}

func inviteToWire(inv imip.Invite, ownerEmail string) CalendarInviteOut {
	out := CalendarInviteOut{
		Found:         true,
		UID:           inv.UID,
		Summary:       inv.Summary,
		Description:   inv.Description,
		Location:      inv.Location,
		Organizer:     inv.Organizer,
		OrganizerName: inv.OrganizerName,
		AllDay:        inv.AllDay,
		Attendees:     make([]InviteAttendeeWire, 0, len(inv.Attendees)),
	}
	if !inv.Start.IsZero() {
		out.Start = inv.Start.UTC().Format(time.RFC3339)
	}
	if !inv.End.IsZero() {
		out.End = inv.End.UTC().Format(time.RFC3339)
	}
	for _, a := range inv.Attendees {
		out.Attendees = append(out.Attendees, InviteAttendeeWire{
			Email:    a.Email,
			Name:     a.Name,
			PartStat: a.PartStat,
		})
		if strings.EqualFold(a.Email, ownerEmail) {
			out.YourPartStat = a.PartStat
		}
	}
	return out
}

// CalendarRsvpDeps bundles the collaborators the RSVP handler needs.
type CalendarRsvpDeps struct {
	Source InviteSource
	Reply  CalendarReplySender
	Writer CalendarInviteWriter
}

type calendarRsvpIn struct {
	EmailID  string `json:"email_id"`
	PartStat string `json:"part_stat"`
}

// CalendarRsvpOut is the Calendar/rsvp response. PartStat echoes the
// normalised participation status the server applied. CalendarUnchanged is
// true when the reply went out but the invitation may not change the calendar.
type CalendarRsvpOut struct {
	OK                bool   `json:"ok"`
	PartStat          string `json:"part_stat"`
	CalendarUnchanged bool   `json:"calendar_unchanged,omitempty"`
}

// rsvpPartStat maps the SPA's lowercase action to the iMIP PARTSTAT.
func rsvpPartStat(action string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "accepted", "accept":
		return imip.PartStatAccepted, true
	case "declined", "decline":
		return imip.PartStatDeclined, true
	case "tentative":
		return imip.PartStatTentative, true
	default:
		return "", false
	}
}

func rsvpSubjectPrefix(partStat string) string {
	switch partStat {
	case imip.PartStatAccepted:
		return "Accepted: "
	case imip.PartStatDeclined:
		return "Declined: "
	case imip.PartStatTentative:
		return "Tentative: "
	default:
		return "Re: "
	}
}

// CalendarRsvp returns the Calendar/rsvp handler. It parses the invite,
// emails a METHOD:REPLY carrying the owner's PARTSTAT to the organizer,
// and writes the event into the owner's calendar, or removes it from
// there on a decline.
func CalendarRsvp(deps CalendarRsvpDeps) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if deps.Source == nil || deps.Reply == nil || deps.Writer == nil {
			return nil, internalProblem("Calendar/rsvp is not wired")
		}
		var in calendarRsvpIn
		if err := decodeArgs(raw, &in); err != nil {
			return nil, err
		}
		partStat, ok := rsvpPartStat(in.PartStat)
		if !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Calendar/rsvp part_stat must be accepted, declined, or tentative",
				Status: 400,
			}
		}
		ownerEmail := strings.TrimSpace(s.OwnerEmail)
		if ownerEmail == "" {
			return nil, internalProblem("session has no mailbox identity")
		}
		mb, uidvalidity, uid, parseOK := parseFullEmailID(in.EmailID)
		if !parseOK {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Calendar/rsvp requires a valid email id",
				Status: 400,
			}
		}
		rawMsg, err := deps.Source.RawMessage(ctx, s.EmailAccountID, mb, uid, uidvalidity)
		if err != nil {
			return nil, internalProblem("could not load message")
		}
		inv, parseErr := imip.ParseInvite(rawMsg)
		if parseErr != nil {
			if errors.Is(parseErr, imip.ErrNoInvite) || errors.Is(parseErr, imip.ErrNotRequest) {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "this message has no invitation to respond to",
					Status: 409,
				}
			}
			return nil, internalProblem("could not read invitation")
		}

		replyICS, err := imip.BuildReply(inv, ownerEmail, "", partStat)
		if err != nil {
			return nil, internalProblem("could not build reply")
		}
		eventICS, err := imip.BuildCalendarObject(inv, ownerEmail, partStat)
		if err != nil {
			return nil, internalProblem("could not build calendar event")
		}
		subject := rsvpSubjectPrefix(partStat) + inv.Summary
		if err := deps.Reply.SendReply(ctx, s.EmailAccountID, inv.Organizer, subject, replyICS); err != nil {
			return nil, internalProblem("could not send reply to the organizer")
		}
		if partStat == imip.PartStatDeclined {
			err = deps.Writer.RemoveEvent(ctx, eventICS)
		} else {
			err = deps.Writer.WriteAcceptedEvent(ctx, eventICS)
		}
		unchanged := errors.Is(err, ErrCalendarUnchanged)
		if err != nil && !unchanged {
			var p *wmhttp.Problem
			if errors.As(err, &p) {
				return nil, p
			}
			return nil, internalProblem("could not update the calendar")
		}

		return CalendarRsvpOut{OK: true, PartStat: strings.ToLower(partStat), CalendarUnchanged: unchanged}, nil
	}
}

// decodeArgs unmarshals JSON-RPC args, treating "{}" / empty as a zero
// value and a malformed body as a 400.
func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || looksLikeEmptyObject(raw) {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return &wmhttp.Problem{
			Type:   wmhttp.ProblemInvalidArgs,
			Title:  "malformed arguments",
			Status: 400,
			Detail: err.Error(),
		}
	}
	return nil
}
