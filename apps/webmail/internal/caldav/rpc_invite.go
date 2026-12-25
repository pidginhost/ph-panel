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
	"net/http"
	"strings"

	goical "github.com/emersion/go-ical"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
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

// WriteAcceptedEvent decodes the storable iCalendar object and PUTs it
// into the session's default calendar. The resource name is a stable
// hash of the VEVENT UID so re-accepting the same invitation overwrites
// the existing event instead of duplicating it.
func (w *InviteWriter) WriteAcceptedEvent(ctx context.Context, ics []byte) error {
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
	uid, _ := events[0].Props.Text(goical.PropUID)
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return rpcInternalProblem("invite event has no UID")
	}
	return w.withEventPath(ctx, uid, func(authCtx context.Context, path string) error {
		_, putErr := w.backend.PutCalendarObject(authCtx, path, cal, &wcaldav.PutCalendarObjectOptions{})
		return putErr
	})
}

// RemoveEvent deletes the event an earlier acceptance of the invitation
// stored. It is not an error when there is none.
func (w *InviteWriter) RemoveEvent(ctx context.Context, uid string) error {
	if w.backend == nil || w.reveal == nil || w.getSess == nil {
		return errors.New("caldav: InviteWriter is not wired")
	}
	return w.withEventPath(ctx, strings.TrimSpace(uid), func(authCtx context.Context, path string) error {
		err := w.backend.DeleteCalendarObject(authCtx, path)
		if code, ok := extractHTTPStatus(err); ok && code == http.StatusNotFound {
			return nil
		}
		return err
	})
}

// withEventPath runs fn with the session's DAV credentials and the path of the
// invitation's event in the default calendar.
func (w *InviteWriter) withEventPath(ctx context.Context, uid string, fn func(ctx context.Context, path string) error) error {
	sess, ok := w.getSess(ctx)
	if !ok || sess.ID == uuid.Nil {
		return rpcUnauthenticatedProblem()
	}
	err := w.reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
		authCtx, cred, idErr := authContextForSession(ctx, s, pw)
		if idErr != nil {
			return idErr
		}
		defer cred.clear()
		return fn(authCtx, w.backend.panelResourcePath(s.EmailAccountID, DefaultCalendarSlug, inviteResourceID(uid)+".ics"))
	})
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return rpcUnauthenticatedProblem()
		}
		return err
	}
	return nil
}

// inviteResourceID derives a path-safe, deterministic resource name from
// an arbitrary VEVENT UID (which may contain '@', '/', and other tokens
// unsafe in a URL path).
func inviteResourceID(uid string) string {
	sum := sha256.Sum256([]byte(uid))
	return hex.EncodeToString(sum[:16])
}
