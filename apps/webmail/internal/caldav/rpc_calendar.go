// RPC calendar handlers.
//
// The SPA's calendar feature talks to the JMAP-shape RPC envelope
// (`Calendar/get`, later `Event/query` + `Event/set`), not WebDAV. These
// handlers bridge a session-authenticated RPC call into the agent-locality
// CalDAV backend: they reveal the session's IMAP password, stamp the
// (account, owner, password) auth contract the backend reads via
// AccountFromContext + CredentialFromContext, and translate the backend's
// CalDAV value objects into the wire shapes `useCalendars`/`useEvents`
// expect.
//
// Listing a calendar drives the agent's ListCalendars, which calls
// EnsureDAVRoot and seeds a default calendar on first access -- so a fresh
// mailbox gets a usable calendar the first time the screen loads.

package caldav

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"

	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// CalendarWire is the per-calendar shape the SPA renders. Field tags match
// the hand-written TypeScript CalendarWire (id/name/color).
type CalendarWire struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// CalendarGetOut is the Calendar/get response: a flat list of calendars.
type CalendarGetOut struct {
	List []CalendarWire `json:"list"`
}

// calendarLister is the slice of the CalDAV backend Calendar/get needs.
// *AgentBackend satisfies it; tests fake it.
type calendarLister interface {
	ListCalendars(ctx context.Context) ([]wcaldav.Calendar, error)
}

// sessionPasswordRevealer reveals the session's IMAP password for the
// duration of fn. *session.Service satisfies it.
type sessionPasswordRevealer interface {
	WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error
}

// sessionGetter pulls the authenticated session a prior middleware stamped
// into the request context. wmhttp.SessionFromContext satisfies it.
type sessionGetter func(ctx context.Context) (session.Session, bool)

// CalendarGet returns the Calendar/get RPC handler. It lists the
// authenticated mailbox's calendars, mapping CalDAV collections to the
// SPA's CalendarWire.
func CalendarGet(
	lister calendarLister,
	reveal sessionPasswordRevealer,
	getSess sessionGetter,
) func(ctx context.Context, args json.RawMessage) (any, error) {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		if lister == nil || reveal == nil || getSess == nil {
			return nil, rpcInternalProblem("Calendar/get is not wired")
		}
		sess, ok := getSess(ctx)
		if !ok || sess.ID == uuid.Nil {
			return nil, rpcUnauthenticatedProblem()
		}
		out := CalendarGetOut{List: []CalendarWire{}}
		err := reveal.WithRevealedPassword(ctx, sess.ID, func(s session.Session, pw []byte) error {
			ownerEmail := strings.TrimSpace(s.OwnerEmail)
			if s.EmailAccountID == uuid.Nil || ownerEmail == "" {
				return rpcInternalProblem("session has no mailbox identity")
			}
			cred := newCredentialState(pw)
			defer cred.clear()
			authCtx := context.WithValue(
				ContextWithAccount(ctx, s.EmailAccountID, ownerEmail),
				ctxCred,
				cred,
			)
			cals, listErr := lister.ListCalendars(authCtx)
			if listErr != nil {
				return listErr
			}
			for _, c := range cals {
				slug, slugErr := slugFromCalendarPath(c.Path)
				if slugErr != nil {
					continue
				}
				out.List = append(out.List, CalendarWire{
					ID:    slug,
					Name:  calendarDisplayName(c.Name, slug),
					Color: calendarColor(slug),
				})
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

func rpcUnauthenticatedProblem() *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   "urn:phpanel:webmail:problem:unauthenticated",
		Title:  "unauthenticated",
		Status: http.StatusUnauthorized,
		Detail: "request has no active webmail session",
	}
}

func rpcInternalProblem(title string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInternal,
		Title:  title,
		Status: http.StatusInternalServerError,
	}
}

// slugFromCalendarPath extracts the collection slug from a panel-format
// calendar path like `/dav/calendar/a_<uuid>/calendars/<slug>/`.
func slugFromCalendarPath(p string) (string, error) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, seg := range parts {
		if seg != "calendars" || i == 0 || i+2 != len(parts) {
			continue
		}
		accountSegment := parts[i-1]
		if !strings.HasPrefix(accountSegment, "a_") {
			continue
		}
		if _, err := uuid.Parse(strings.TrimPrefix(accountSegment, "a_")); err != nil {
			continue
		}
		slug := parts[i+1]
		if !ValidSlug(slug) {
			return "", fmt.Errorf("caldav: invalid calendar slug in path %q", p)
		}
		return slug, nil
	}
	return "", fmt.Errorf("caldav: no panel calendar slug in path %q", p)
}

// calendarDisplayName prefers the CalDAV display name; failing that it
// prettifies the slug so the canonical "default" collection reads as
// "Calendar" instead of a bare slug.
func calendarDisplayName(name, slug string) string {
	if n := strings.TrimSpace(name); n != "" && n != slug {
		return n
	}
	if slug == DefaultCalendarSlug {
		return "Calendar"
	}
	return slug
}

// DefaultCalendarSlug mirrors the agent's seeded default collection name so
// the display-name prettifier and event handlers agree on the canonical id.
const DefaultCalendarSlug = "default"

// calendarPalette is a small, theme-agnostic set of accessible accent
// colours. A calendar keeps a stable colour derived from its slug so event
// chips read consistently without a server-side colour store.
var calendarPalette = []string{
	"#6366f1", // indigo
	"#0ea5e9", // sky
	"#10b981", // emerald
	"#f59e0b", // amber
	"#f43f5e", // rose
	"#8b5cf6", // violet
	"#14b8a6", // teal
	"#ec4899", // fuchsia
}

// paletteSize is the palette length as a uint32 so calendarColor can take
// the hash modulo and index without an int<->uint32 conversion (gosec
// G115). TestCalendarPaletteSizeMatchesConstant guards it against drift.
const paletteSize uint32 = 8

func calendarColor(slug string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(slug))
	return calendarPalette[h.Sum32()%paletteSize]
}
