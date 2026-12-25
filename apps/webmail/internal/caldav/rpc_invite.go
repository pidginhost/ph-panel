// iMIP calendar writer.
//
// InviteWriter stores an accepted invitation's VEVENT in the tenant's
// default calendar. The methods.CalendarRsvp handler builds the storable
// iCalendar object (from internal/domain/imip) and hands it here; this
// type owns only the session-to-CalDAV bridge and the PUT, mirroring the
// Event/set create path.

package caldav

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	goical "github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// InviteWriter writes an accepted invite into the session's default
// calendar. It satisfies methods.CalendarInviteWriter structurally.
type InviteWriter struct {
	backend eventBackend
	reveal  sessionPasswordRevealer
	getSess sessionGetter
}

// NewInviteWriter builds the production writer over the same CalDAV
// backend + session plumbing the Event handlers use.
func NewInviteWriter(
	backend eventBackend,
	reveal sessionPasswordRevealer,
	getSess sessionGetter,
) *InviteWriter {
	return &InviteWriter{backend: backend, reveal: reveal, getSess: getSess}
}

// WriteAcceptedEvent PUTs the invitation's event into the session's default
// calendar. The resource name is a stable hash of the VEVENT UID so
// re-accepting the same invitation overwrites the existing event instead
// of duplicating it.
func (w *InviteWriter) WriteAcceptedEvent(ctx context.Context, ics []byte) error {
	return w.withStoredEvent(ctx, ics, func(ctx context.Context, path string, cal *goical.Calendar, etag webdav.ConditionalMatch) error {
		opts := &wcaldav.PutCalendarObjectOptions{IfMatch: etag}
		if !etag.IsSet() {
			opts.IfNoneMatch = webdav.ConditionalMatch("*")
		}
		_, err := w.backend.PutCalendarObject(ctx, path, cal, opts)
		return err
	})
}

// RemoveEvent deletes the event an earlier acceptance of the invitation
// stored. It is not an error when there is none.
func (w *InviteWriter) RemoveEvent(ctx context.Context, ics []byte) error {
	return w.withStoredEvent(ctx, ics, func(ctx context.Context, path string, _ *goical.Calendar, etag webdav.ConditionalMatch) error {
		if !etag.IsSet() {
			return nil
		}
		return w.backend.DeleteCalendarObject(contextWithDAVConditionals(ctx, etag, ""), path)
	})
}

// withStoredEvent decodes the invitation, looks up the event stored for its
// UID and runs fn with the session's DAV credentials. etag is empty when no
// event is stored. fn does not run, and the error is
// methods.ErrCalendarUnchanged, when mayReplaceEvent turns the invitation down.
func (w *InviteWriter) withStoredEvent(ctx context.Context, ics []byte, fn func(ctx context.Context, path string, cal *goical.Calendar, etag webdav.ConditionalMatch) error) error {
	if w.backend == nil || w.reveal == nil || w.getSess == nil {
		return errors.New("caldav: InviteWriter is not wired")
	}
	cal, err := goical.NewDecoder(bytes.NewReader(ics)).Decode()
	if err != nil {
		return rpcInternalProblem("could not decode invite event")
	}
	events := cal.Events()
	if len(events) == 0 {
		return rpcInternalProblem("invite has no event to store")
	}
	invited := events[0].Component
	// A reply to an individual occurrence must never replace or
	// delete the series. Only a single, unambiguous master can do so.
	if !wholeInvitation(cal, invited) {
		return methods.ErrCalendarUnchanged
	}
	uid := eventUID(invited)
	if uid == "" {
		return rpcInternalProblem("invite event has no UID")
	}

	sess, ok := w.getSess(ctx)
	if !ok || sess.ID == uuid.Nil {
		return rpcUnauthenticatedProblem()
	}
	err = w.reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
		authCtx, cred, idErr := authContextForSession(ctx, s, pw)
		if idErr != nil {
			return idErr
		}
		defer cred.clear()
		path := w.backend.panelResourcePath(s.EmailAccountID, DefaultCalendarSlug, inviteResourceID(uid)+".ics")
		stored, getErr := w.backend.GetCalendarObject(authCtx, path, nil)
		if code, ok := extractHTTPStatus(getErr); ok && code == http.StatusNotFound {
			return fn(authCtx, path, cal, "")
		}
		if getErr != nil {
			return getErr
		}
		if stored == nil {
			return fn(authCtx, path, cal, "")
		}
		if stored.ETag == "" {
			return rpcInternalProblem("stored event has no etag")
		}
		if !mayReplaceEvent(stored.Data, invited, s.OwnerEmail) {
			slog.WarnContext(ctx, "caldav: invitation does not match the stored event", "account_id", s.EmailAccountID)
			return methods.ErrCalendarUnchanged
		}
		return fn(authCtx, path, cal, webdav.ConditionalMatch(strconv.Quote(stored.ETag)))
	})
	if errors.Is(err, session.ErrNotFound) {
		return rpcUnauthenticatedProblem()
	}
	return err
}

func wholeInvitation(cal *goical.Calendar, master *goical.Component) bool {
	if master.Props.Get(goical.PropRecurrenceID) != nil {
		return false
	}
	for _, event := range cal.Events() {
		if len(event.Props[goical.PropUID]) != 1 || len(event.Props[goical.PropOrganizer]) > 1 || len(event.Props[goical.PropSequence]) > 1 {
			return false
		}
		if seq := event.Props.Get(goical.PropSequence); seq != nil {
			if n, err := seq.Int(); err != nil || n < 0 {
				return false
			}
		}
		if event.Component == master {
			continue
		}
		if event.Props.Get(goical.PropRecurrenceID) == nil || eventUID(event.Component) != eventUID(master) {
			return false
		}
		if org := eventOrganizer(event.Component); org != "" && !strings.EqualFold(org, eventOrganizer(master)) {
			return false
		}
	}
	return true
}

// mayReplaceEvent reports whether an invitation may change the stored event.
// Anyone can mail an invitation with a known UID, so it must name the same
// organizer and must not be older. The owner's own events are never touched.
func mayReplaceEvent(stored *goical.Calendar, invited *goical.Component, owner string) bool {
	if stored == nil {
		return false
	}
	event := masterEventComponent(stored)
	if event == nil || !wholeInvitation(stored, event) {
		return false
	}
	organizer := eventOrganizer(event)
	return organizer != "" &&
		!strings.EqualFold(organizer, strings.TrimSpace(owner)) &&
		strings.EqualFold(organizer, eventOrganizer(invited)) &&
		eventUID(event) == eventUID(invited) &&
		eventSequence(invited) >= eventSequence(event)
}

func eventUID(event *goical.Component) string {
	uid, _ := event.Props.Text(goical.PropUID)
	return strings.TrimSpace(uid)
}

func eventOrganizer(event *goical.Component) string {
	prop := event.Props.Get(goical.PropOrganizer)
	if prop == nil {
		return ""
	}
	address := strings.TrimSpace(prop.Value)
	if len(address) >= len("mailto:") && strings.EqualFold(address[:len("mailto:")], "mailto:") {
		address = address[len("mailto:"):]
	}
	return strings.TrimSpace(address)
}

func eventSequence(event *goical.Component) int {
	prop := event.Props.Get(goical.PropSequence)
	if prop == nil {
		return 0
	}
	sequence, err := prop.Int()
	if err != nil {
		return 0
	}
	return sequence
}

// inviteResourceID derives a path-safe, deterministic resource name from
// an arbitrary VEVENT UID (which may contain '@', '/', and other tokens
// unsafe in a URL path).
func inviteResourceID(uid string) string {
	sum := sha256.Sum256([]byte(uid))
	return hex.EncodeToString(sum[:16])
}
