package caldav

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-ical"
	dav "github.com/emersion/go-webdav"
	wcaldav "github.com/emersion/go-webdav/caldav"
	"github.com/google/uuid"
)

// fakeAgentDAV is a minimal wcaldav.Backend stand-in mounted in a
// httptest.Server so AgentBackend's outbound DAV verbs exercise the
// real wcaldav.Client + multistatus parser instead of a hand-rolled
// XML stub. The agent path scheme (no `a_<UUID>` segment) means we
// cannot reuse the production Backend as the fixture, so this struct
// implements wcaldav.Backend with just enough surface to answer
// FindCalendars requests against the agent-format URL space.
type fakeAgentDAV struct {
	mailbox string
	cals    []wcaldav.Calendar
}

func (f *fakeAgentDAV) CurrentUserPrincipal(_ context.Context) (string, error) {
	return "/dav/principals/" + f.mailbox + "/", nil
}

func (f *fakeAgentDAV) CalendarHomeSetPath(_ context.Context) (string, error) {
	return "/dav/calendar/" + f.mailbox + "/", nil
}

func (f *fakeAgentDAV) ListCalendars(_ context.Context) ([]wcaldav.Calendar, error) {
	out := make([]wcaldav.Calendar, len(f.cals))
	copy(out, f.cals)
	return out, nil
}

func (f *fakeAgentDAV) GetCalendar(_ context.Context, urlPath string) (*wcaldav.Calendar, error) {
	for i := range f.cals {
		if f.cals[i].Path == urlPath {
			cal := f.cals[i]
			return &cal, nil
		}
	}
	return nil, dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: not found"))
}

func (f *fakeAgentDAV) CreateCalendar(_ context.Context, _ *wcaldav.Calendar) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *fakeAgentDAV) GetCalendarObject(_ context.Context, _ string, _ *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *fakeAgentDAV) ListCalendarObjects(_ context.Context, _ string, _ *wcaldav.CalendarCompRequest) ([]wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *fakeAgentDAV) QueryCalendarObjects(_ context.Context, _ string, _ *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *fakeAgentDAV) PutCalendarObject(_ context.Context, _ string, _ *ical.Calendar, _ *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *fakeAgentDAV) DeleteCalendarObject(_ context.Context, _ string) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

var _ wcaldav.Backend = (*fakeAgentDAV)(nil)

// authCapture records the Authorization header the agent saw on the
// most recent request so the tests can assert Basic forwarding.
type authCapture struct {
	mu      sync.Mutex
	header  string
	wrapped http.Handler
}

func (a *authCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.header = r.Header.Get("Authorization")
	a.mu.Unlock()
	a.wrapped.ServeHTTP(w, r)
}

func (a *authCapture) Header() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.header
}

// newAgentFixture spins up an httptest.Server hosting a real
// wcaldav.Handler over a fakeAgentDAV. Returns the server, the auth
// capture, and the AgentBackend already pointed at the server URL
// with its httpClient swapped for the server's client.
//
// The wcaldav.Handler is mounted at Prefix "/dav" (not "/dav/calendar")
// so that a PROPFIND on /dav/calendar/<mailbox>/ counts two segments
// after the prefix and lands on resourceTypeCalendarHomeSet -- the
// path-segment dispatcher in go-webdav assumes one principal segment
// and one home-set segment between the prefix and the calendar. The
// agent's CalDAV daemon is expected to mount similarly; this is the
// fixture-side translation, not a change to the agent's URL contract.
func newAgentFixture(t *testing.T, mailbox string, cals []wcaldav.Calendar) (*agentTestServer, *authCapture, *AgentBackend) {
	t.Helper()
	fake := &fakeAgentDAV{mailbox: mailbox, cals: cals}
	handler := &wcaldav.Handler{Backend: fake, Prefix: "/dav"}
	capture := &authCapture{wrapped: handler}
	srv := newAgentTestServer(t, capture)
	t.Cleanup(srv.Close)
	ab, err := NewAgentBackend(srv.URL, "/dav/calendar",
		WithAgentHTTPClient(srv.Client()),
		WithAgentRequestTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("new agent backend: %v", err)
	}
	return srv, capture, ab
}

func ctxWithAccountAndPassword(t *testing.T, accountID uuid.UUID, mailbox, password string) context.Context {
	t.Helper()
	ctx := ContextWithAccount(context.Background(), accountID, mailbox)
	ctx = ContextWithCredential(ctx, []byte(password))
	return ctx
}

func TestAgentBackend_PanelCalendarPath_Shape(t *testing.T) {
	ab, err := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	got := ab.panelCalendarPath(acc, "work")
	want := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentBackend_ParsePanelCalendarPath_Accepts(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	acc := uuid.New()
	gotAcc, slug, err := ab.parsePanelCalendarPath("/dav/calendar/a_" + acc.String() + "/calendars/work/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotAcc != acc || slug != "work" {
		t.Fatalf("got acc=%s slug=%q", gotAcc, slug)
	}
}

func TestAgentBackend_ParsePanelCalendarPath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	acc := uuid.New()
	cases := []string{
		"",
		"a_" + acc.String() + "/calendars/work/",
		"/wrong/prefix/a_" + acc.String() + "/calendars/work/",
		"/dav/calendar/b_uuid/calendars/work/",
		"/dav/calendar/a_not-a-uuid/calendars/work/",
		"/dav/calendar/a_" + acc.String() + "/not-calendars/work/",
		"/dav/calendar/a_" + acc.String() + "/calendars/Bad-Slug-Has-Upper/",
		"/dav/calendar/a_" + acc.String() + "/calendars/work/extra/",
		"/dav/calendar/a_" + acc.String() + "/calendars/",
	}
	for _, c := range cases {
		if _, _, err := ab.parsePanelCalendarPath(c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

func TestAgentBackend_ParseAgentCalendarPath_Accepts(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	// Agent paths come back through url.Parse, so the mailbox segment
	// is already %-decoded by the time we see it.
	slug, err := ab.parseAgentCalendarPath("alice+work@example.org", "/dav/calendar/alice+work@example.org/default/")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if slug != "default" {
		t.Fatalf("slug = %q want %q", slug, "default")
	}
}

func TestAgentBackend_ParseAgentCalendarPath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	cases := []string{
		"/dav/calendar/alice@example.org/",          // home set, no slug
		"/dav/calendar/bob@example.org/default/",    // wrong mailbox
		"/dav/calendar/alice@example.org/Bad-Slug/", // bad slug shape (uppercase)
		"/dav/calendar/alice@example.org/a/b/",      // nested
		"",
	}
	for _, c := range cases {
		if _, err := ab.parseAgentCalendarPath("alice@example.org", c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

func TestAgentBackend_ListCalendars_TranslatesAgentPaths(t *testing.T) {
	mailbox := "alice@example.org"
	// The fake Backend hands these paths straight to internal.Href{Path: ...}
	// which url-encodes on the wire and decodes on the client; the values
	// the AgentBackend ends up seeing are the decoded form.
	agentDefault := "/dav/calendar/" + mailbox + "/default/"
	agentWork := "/dav/calendar/" + mailbox + "/work/"
	cals := []wcaldav.Calendar{
		{Path: agentDefault, Name: "Default", Description: "primary", SupportedComponentSet: []string{"VEVENT", "VTODO"}},
		{Path: agentWork, Name: "Work", SupportedComponentSet: []string{"VEVENT"}},
	}
	_, capture, ab := newAgentFixture(t, mailbox, cals)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	got, err := ab.ListCalendars(ctx)
	if err != nil {
		t.Fatalf("ListCalendars: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d calendars want 2", len(got))
	}
	wantDefault := "/dav/calendar/a_" + acc.String() + "/calendars/default/"
	wantWork := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	paths := map[string]wcaldav.Calendar{}
	for _, c := range got {
		paths[c.Path] = c
	}
	if c, ok := paths[wantDefault]; !ok {
		t.Fatalf("missing default; got paths %v", keys(paths))
	} else if c.Name != "Default" {
		t.Fatalf("default name = %q want Default", c.Name)
	}
	if c, ok := paths[wantWork]; !ok {
		t.Fatalf("missing work; got paths %v", keys(paths))
	} else if c.Name != "Work" {
		t.Fatalf("work name = %q want Work", c.Name)
	}

	// Verify Basic auth was sent with the expected credential.
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if got := capture.Header(); got != wantAuth {
		t.Fatalf("Authorization header = %q want %q", got, wantAuth)
	}
}

func TestAgentBackend_ListCalendars_DropsForeignPaths(t *testing.T) {
	mailbox := "alice@example.org"
	good := "/dav/calendar/" + mailbox + "/work/"
	foreign := "/dav/calendar/bob@example.org/work/"
	upperSlug := "/dav/calendar/" + mailbox + "/UpperBad/"
	cals := []wcaldav.Calendar{
		{Path: good, Name: "Work", SupportedComponentSet: []string{"VEVENT"}},
		{Path: foreign, Name: "Bob Work", SupportedComponentSet: []string{"VEVENT"}},
		{Path: upperSlug, Name: "Bad Slug", SupportedComponentSet: []string{"VEVENT"}},
	}
	_, _, ab := newAgentFixture(t, mailbox, cals)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	got, err := ab.ListCalendars(ctx)
	if err != nil {
		t.Fatalf("ListCalendars: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d calendars want 1 (foreign and bad-slug rows must be dropped)", len(got))
	}
	wantPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	if got[0].Path != wantPath {
		t.Fatalf("path = %q want %q", got[0].Path, wantPath)
	}
}

func TestAgentBackend_ListCalendars_NoAuth(t *testing.T) {
	_, _, ab := newAgentFixture(t, "alice@example.org", nil)
	if _, err := ab.ListCalendars(context.Background()); !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListCalendars_NoCredential(t *testing.T) {
	_, _, ab := newAgentFixture(t, "alice@example.org", nil)
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	if _, err := ab.ListCalendars(ctx); !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListCalendars_RedactsOutboundErrors(t *testing.T) {
	ab, err := NewAgentBackend("http://agent-caldav.test", "/dav/calendar",
		WithAgentHTTPClient(agentFailingClient(func(_ *http.Request) error {
			return errors.New("operation not permitted")
		})),
	)
	if err != nil {
		t.Fatalf("new agent backend: %v", err)
	}
	mailbox := "alice-secret@example.org"
	ctx := ctxWithAccountAndPassword(t, uuid.New(), mailbox, "hunter2")

	_, err = ab.ListCalendars(ctx)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/calendar"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
	if !strings.Contains(msg, "/<redacted>") {
		t.Fatalf("error = %q want redacted agent URL", msg)
	}
}

func TestAgentBackend_ListCalendars_RedactsUpstreamErrorBody(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" at "+r.URL.Path+" with hunter2", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/calendar", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new agent backend: %v", err)
	}
	ctx := ctxWithAccountAndPassword(t, uuid.New(), mailbox, "hunter2")

	_, err = ab.ListCalendars(ctx)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/calendar"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
	if !strings.Contains(msg, "upstream DAV request failed") {
		t.Fatalf("error = %q want generic upstream failure", msg)
	}
}

func TestAgentBackend_GetCalendar_TranslatesAgentPath(t *testing.T) {
	mailbox := "alice@example.org"
	agentPath := "/dav/calendar/" + mailbox + "/work/"
	cals := []wcaldav.Calendar{
		{Path: agentPath, Name: "Work", Description: "stuff", SupportedComponentSet: []string{"VEVENT"}},
	}
	_, capture, ab := newAgentFixture(t, mailbox, cals)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.GetCalendar(ctx, panelPath)
	if err != nil {
		t.Fatalf("GetCalendar: %v", err)
	}
	if got.Path != panelPath {
		t.Fatalf("path = %q want %q", got.Path, panelPath)
	}
	if got.Name != "Work" {
		t.Fatalf("name = %q want Work", got.Name)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if got := capture.Header(); got != wantAuth {
		t.Fatalf("Authorization header = %q want %q", got, wantAuth)
	}
}

func TestAgentBackend_GetCalendar_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, ab := newAgentFixture(t, mailbox, nil)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.GetCalendar(ctx, "/dav/calendar/a_"+otherAcc.String()+"/calendars/work/")
	if err == nil {
		t.Fatal("expected cross-account 404")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want a 404", err)
	}
}

func TestAgentBackend_GetCalendar_MissingSlugReturns404(t *testing.T) {
	mailbox := "alice@example.org"
	agentPath := "/dav/calendar/" + mailbox + "/default/"
	cals := []wcaldav.Calendar{
		{Path: agentPath, Name: "Default", SupportedComponentSet: []string{"VEVENT"}},
	}
	_, _, ab := newAgentFixture(t, mailbox, cals)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.GetCalendar(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/")
	if err == nil {
		t.Fatal("expected 404 for missing slug")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_GetCalendar_MalformedPath(t *testing.T) {
	_, _, ab := newAgentFixture(t, "alice@example.org", nil)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, "alice@example.org", "hunter2")

	_, err := ab.GetCalendar(ctx, "/wrong/prefix/work/")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_GetCalendar_NoCredential(t *testing.T) {
	_, _, ab := newAgentFixture(t, "alice@example.org", nil)
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.GetCalendar(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_GetCalendar_NoAuth(t *testing.T) {
	_, _, ab := newAgentFixture(t, "alice@example.org", nil)
	_, err := ab.GetCalendar(context.Background(), "/dav/calendar/a_"+uuid.New().String()+"/calendars/work/")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func keys(m map[string]wcaldav.Calendar) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
