package caldav

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// listerFunc adapts a function to calendarLister.
type listerFunc func(ctx context.Context) ([]wcaldav.Calendar, error)

func (f listerFunc) ListCalendars(ctx context.Context) ([]wcaldav.Calendar, error) {
	return f(ctx)
}

// revealerFunc adapts a function to sessionPasswordRevealer.
type revealerFunc func(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error

func (f revealerFunc) WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
	return f(ctx, id, fn)
}

func staticSession(s session.Session) sessionGetter {
	return func(context.Context) (session.Session, bool) { return s, true }
}

func revealWith(s session.Session, password string) sessionPasswordRevealer {
	return revealerFunc(func(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
		if id != s.ID {
			return errors.New("revealer: session id mismatch")
		}
		return fn(s, []byte(password))
	})
}

func TestCalendarGetMapsCalendars(t *testing.T) {
	acct := uuid.New()
	sess := session.Session{ID: uuid.New(), EmailAccountID: acct, OwnerEmail: "owner@example.net"}

	lister := listerFunc(func(ctx context.Context) ([]wcaldav.Calendar, error) {
		// The bridge MUST have stamped account + credential into ctx.
		gotAcct, gotOwner, ok := AccountFromContext(ctx)
		if !ok || gotAcct != acct || gotOwner != "owner@example.net" {
			t.Errorf("account not bridged: %v %q ok=%v", gotAcct, gotOwner, ok)
		}
		pw, ok := CredentialFromContext(ctx)
		if !ok || string(pw) != "s3cret" {
			t.Errorf("credential not bridged: %q ok=%v", pw, ok)
		}
		return []wcaldav.Calendar{
			{Path: "/dav/calendar/a_" + acct.String() + "/calendars/default/", Name: ""},
			{Path: "/dav/calendar/a_" + acct.String() + "/calendars/work/", Name: "Work"},
		}, nil
	})

	h := CalendarGet(lister, revealWith(sess, "s3cret"), staticSession(sess))
	res, err := h(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CalendarGet: %v", err)
	}
	out, ok := res.(CalendarGetOut)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	if len(out.List) != 2 {
		t.Fatalf("want 2 calendars, got %d", len(out.List))
	}
	if out.List[0].ID != "default" || out.List[0].Name != "Calendar" {
		t.Errorf("default calendar mapped wrong: %+v", out.List[0])
	}
	if out.List[1].ID != "work" || out.List[1].Name != "Work" {
		t.Errorf("work calendar mapped wrong: %+v", out.List[1])
	}
	if out.List[0].Color == "" || out.List[0].Color == out.List[1].Color {
		t.Errorf("calendars should get distinct non-empty colors: %q %q",
			out.List[0].Color, out.List[1].Color)
	}
	// Color is stable per slug.
	if calendarColor("default") != out.List[0].Color {
		t.Errorf("color not stable for slug")
	}
}

func TestCalendarGetNoSession(t *testing.T) {
	h := CalendarGet(
		listerFunc(func(context.Context) ([]wcaldav.Calendar, error) {
			t.Fatal("lister must not run without a session")
			return nil, nil
		}),
		revealWith(session.Session{}, "x"),
		func(context.Context) (session.Session, bool) { return session.Session{}, false },
	)
	_, err := h(context.Background(), nil)
	assertUnauthenticatedProblem(t, err)
}

func TestCalendarGetExpiredSessionDuringReveal(t *testing.T) {
	sess := session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "a@b.c"}
	h := CalendarGet(
		listerFunc(func(context.Context) ([]wcaldav.Calendar, error) {
			t.Fatal("lister must not run when the session expires")
			return nil, nil
		}),
		revealerFunc(func(context.Context, uuid.UUID, func(session.Session, []byte) error) error {
			return session.ErrNotFound
		}),
		staticSession(sess),
	)
	_, err := h(context.Background(), nil)
	assertUnauthenticatedProblem(t, err)
}

func TestCalendarGetClearsCredentialContextAfterList(t *testing.T) {
	acct := uuid.New()
	sess := session.Session{ID: uuid.New(), EmailAccountID: acct, OwnerEmail: "a@b.c"}
	var captured context.Context
	lister := listerFunc(func(ctx context.Context) ([]wcaldav.Calendar, error) {
		captured = ctx
		if pw, ok := CredentialFromContext(ctx); !ok || string(pw) != "pw" {
			t.Fatalf("credential not active during list: %q ok=%v", pw, ok)
		}
		return []wcaldav.Calendar{
			{Path: "/dav/calendar/a_" + acct.String() + "/calendars/default/"},
		}, nil
	})
	h := CalendarGet(lister, revealWith(sess, "pw"), staticSession(sess))
	if _, err := h(context.Background(), nil); err != nil {
		t.Fatalf("CalendarGet: %v", err)
	}
	if captured == nil {
		t.Fatal("lister did not capture context")
	}
	if pw, ok := CredentialFromContext(captured); ok {
		t.Fatalf("credential still active after list returned: %q", pw)
	}
}

func TestCalendarGetDropsUnparseablePaths(t *testing.T) {
	acct := uuid.New()
	sess := session.Session{ID: uuid.New(), EmailAccountID: acct, OwnerEmail: "a@b.c"}
	lister := listerFunc(func(context.Context) ([]wcaldav.Calendar, error) {
		return []wcaldav.Calendar{
			{Path: "/dav/calendar/a_" + acct.String() + "/notacalendar/"},
			{Path: "/dav/calendar/a_" + acct.String() + "/calendars/default/"},
		}, nil
	})
	h := CalendarGet(lister, revealWith(sess, "pw"), staticSession(sess))
	res, err := h(context.Background(), nil)
	if err != nil {
		t.Fatalf("CalendarGet: %v", err)
	}
	out := res.(CalendarGetOut)
	if len(out.List) != 1 || out.List[0].ID != "default" {
		t.Fatalf("want only the parseable default calendar, got %+v", out.List)
	}
}

func TestCalendarGetPropagatesListerError(t *testing.T) {
	sess := session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "a@b.c"}
	want := errors.New("boom")
	h := CalendarGet(
		listerFunc(func(context.Context) ([]wcaldav.Calendar, error) { return nil, want }),
		revealWith(sess, "pw"),
		staticSession(sess),
	)
	if _, err := h(context.Background(), nil); !errors.Is(err, want) {
		t.Fatalf("want propagated lister error, got %v", err)
	}
}

func TestSlugFromCalendarPathRejectsOddInputs(t *testing.T) {
	acct := uuid.New().String()
	cases := []string{
		"",
		"/",
		"/dav/calendar/a_" + acct + "/calendars/",
		"/dav/calendar/a_" + acct + "/calendars",
		"/dav/calendar/a_" + acct + "/calendars/default/extra/",
		"/dav/calendar/a_not-a-uuid/calendars/default/",
		"/dav/calendar/a_" + acct + "/not-calendars/default/",
		"/dav/calendar/a_" + acct + "/calendars/BadSlug/",
		"/dav/calendar/a_" + acct + "//calendars/default/",
		"calendars/default",
	}
	for _, c := range cases {
		if got, err := slugFromCalendarPath(c); err == nil {
			t.Fatalf("slugFromCalendarPath(%q)=%q, want error", c, got)
		}
	}
}

func TestCalendarPaletteSizeMatchesConstant(t *testing.T) {
	// calendarColor indexes the palette with a uint32 modulo of
	// paletteSize; if the constant drifts from the real slice length the
	// modulo would skip colours or panic. Guard the invariant here.
	if int(paletteSize) != len(calendarPalette) {
		t.Fatalf("paletteSize=%d but len(calendarPalette)=%d", paletteSize, len(calendarPalette))
	}
}

func TestCalendarColorIsStablePaletteMember(t *testing.T) {
	member := make(map[string]bool, len(calendarPalette))
	for _, c := range calendarPalette {
		member[c] = true
	}
	for _, slug := range []string{"default", "work", "", "a/b/c", "Проекты"} {
		got := calendarColor(slug)
		if !member[got] {
			t.Fatalf("calendarColor(%q)=%q not in palette", slug, got)
		}
		if got != calendarColor(slug) {
			t.Fatalf("calendarColor(%q) not stable", slug)
		}
	}
}

func assertUnauthenticatedProblem(t *testing.T, err error) {
	t.Helper()
	var p *wmhttp.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want unauthenticated problem, got %T %v", err, err)
	}
	if p.Type != "urn:phpanel:webmail:problem:unauthenticated" || p.Status != http.StatusUnauthorized {
		t.Fatalf("problem=%+v, want unauthenticated 401", p)
	}
}
