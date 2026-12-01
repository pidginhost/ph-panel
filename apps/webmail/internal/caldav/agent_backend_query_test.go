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

// queryingAgentDAV is a wcaldav.Backend fake tailored to the REPORT
// calendar-query path. The wcaldav.Handler bypasses GetCalendar for
// REPORT requests and calls QueryCalendarObjects straight through, so
// this fake just needs to record what it saw and return canned objects.
type queryingAgentDAV struct {
	mailbox string

	mu                sync.Mutex
	queryPath         string
	query             *wcaldav.CalendarQuery
	queryObjects      []wcaldav.CalendarObject
	queryError        error
	listObjectsPath   string
	listObjectsReq    *wcaldav.CalendarCompRequest
	listObjectsError  error
	listObjectsResult []wcaldav.CalendarObject
}

func newQueryingAgentDAV(mailbox string) *queryingAgentDAV {
	return &queryingAgentDAV{mailbox: mailbox}
}

func (f *queryingAgentDAV) CurrentUserPrincipal(_ context.Context) (string, error) {
	return "/dav/principals/" + f.mailbox + "/", nil
}

func (f *queryingAgentDAV) CalendarHomeSetPath(_ context.Context) (string, error) {
	return "/dav/calendar/" + f.mailbox + "/", nil
}

func (f *queryingAgentDAV) ListCalendars(_ context.Context) ([]wcaldav.Calendar, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) GetCalendar(_ context.Context, _ string) (*wcaldav.Calendar, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) CreateCalendar(_ context.Context, _ *wcaldav.Calendar) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) GetCalendarObject(_ context.Context, _ string, _ *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) ListCalendarObjects(_ context.Context, urlPath string, req *wcaldav.CalendarCompRequest) ([]wcaldav.CalendarObject, error) {
	f.mu.Lock()
	f.listObjectsPath = urlPath
	f.listObjectsReq = req
	out := f.listObjectsResult
	err := f.listObjectsError
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return cloneObjects(out), nil
}

func (f *queryingAgentDAV) QueryCalendarObjects(_ context.Context, urlPath string, q *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
	f.mu.Lock()
	f.queryPath = urlPath
	if q != nil {
		copy := *q
		f.query = &copy
	} else {
		f.query = nil
	}
	out := f.queryObjects
	err := f.queryError
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return cloneObjects(out), nil
}

func (f *queryingAgentDAV) PutCalendarObject(_ context.Context, _ string, _ *ical.Calendar, _ *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) DeleteCalendarObject(_ context.Context, _ string) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) snapshotQuery() (string, *wcaldav.CalendarQuery) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.query == nil {
		return f.queryPath, nil
	}
	copy := *f.query
	return f.queryPath, &copy
}

var _ wcaldav.Backend = (*queryingAgentDAV)(nil)

func cloneObjects(in []wcaldav.CalendarObject) []wcaldav.CalendarObject {
	out := make([]wcaldav.CalendarObject, len(in))
	copy(out, in)
	return out
}

func buildAgentSampleICSAt(uid string, start, end time.Time) *ical.Calendar {
	cal := buildAgentSampleICS(uid)
	evt := cal.Children[0]
	evt.Props.SetDateTime(ical.PropDateTimeStart, start)
	evt.Props.SetDateTime(ical.PropDateTimeEnd, end)
	return cal
}

// newAgentQueryFixture wires queryingAgentDAV behind a real
// wcaldav.Handler and returns an AgentBackend pointed at it. Mirrors
// newAgentObjectFixture but exposes the fake's QueryCalendarObjects so
// the tests can assert exactly what filter the handler saw.
func newAgentQueryFixture(t *testing.T, mailbox string) (*agentTestServer, *queryingAgentDAV, *requestCapture, *AgentBackend) {
	t.Helper()
	fake := newQueryingAgentDAV(mailbox)
	handler := &wcaldav.Handler{Backend: fake, Prefix: "/dav"}
	capture := &requestCapture{wrapped: handler}
	srv := newAgentTestServer(t, capture)
	t.Cleanup(srv.Close)
	ab, err := NewAgentBackend(srv.URL, "/dav/calendar",
		WithAgentHTTPClient(srv.Client()),
		WithAgentRequestTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatalf("new agent backend: %v", err)
	}
	return srv, fake, capture, ab
}

// ----- parseAgentResourcePath -----

func TestAgentBackend_ParseAgentResourcePath_Accepts(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	mailbox := "alice+work@example.org"
	slug, resource, err := ab.parseAgentResourcePath(mailbox, "/dav/calendar/"+mailbox+"/work/evt-1.ics")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if slug != "work" || resource != "evt-1.ics" {
		t.Fatalf("got slug=%q resource=%q", slug, resource)
	}
}

func TestAgentBackend_ParseAgentResourcePath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	mailbox := "alice@example.org"
	cases := []string{
		"",
		"/wrong/prefix/" + mailbox + "/work/evt.ics",
		"/dav/calendar/bob@example.org/work/evt.ics",       // foreign mailbox
		"/dav/calendar/" + mailbox + "/work/",              // collection, not resource
		"/dav/calendar/" + mailbox + "/Bad-Slug/evt.ics",   // bad slug
		"/dav/calendar/" + mailbox + "/work/evt.txt",       // bad resource extension
		"/dav/calendar/" + mailbox + "/work/extra/evt.ics", // nested
		"/dav/calendar/" + mailbox + "/work",               // no resource at all
	}
	for _, c := range cases {
		if _, _, err := ab.parseAgentResourcePath(mailbox, c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

// ----- ListCalendarObjects -----

func TestAgentBackend_ListCalendarObjects_ReturnsTranslatedPaths_Single(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	agentPath := "/dav/calendar/" + mailbox + "/work/evt-1.ics"
	storedETag := uuid.NewString()
	fake.queryObjects = []wcaldav.CalendarObject{{
		Path:    agentPath,
		Data:    buildAgentSampleICS("uid-1"),
		ETag:    storedETag,
		ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.ListCalendarObjects(ctx, panelPath, &wcaldav.CalendarCompRequest{AllProps: true, AllComps: true})
	if err != nil {
		t.Fatalf("ListCalendarObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	wantPanelResource := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt-1.ics"
	if got[0].Path != wantPanelResource {
		t.Fatalf("path = %q want %q (must be rewritten)", got[0].Path, wantPanelResource)
	}
	if got[0].ETag != storedETag {
		t.Fatalf("etag = %q want %q", got[0].ETag, storedETag)
	}
	if got[0].Data == nil {
		t.Fatal("calendar data is nil")
	}

	// Verify the request hit the right agent path and carried Basic auth.
	method, path, header, body := capture.snapshot()
	if method != "REPORT" {
		t.Fatalf("method = %q want REPORT", method)
	}
	wantAgentColl := "/dav/calendar/" + mailbox + "/work/"
	if path != wantAgentColl {
		t.Fatalf("agent path = %q want %q", path, wantAgentColl)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if header.Get("Authorization") != wantAuth {
		t.Fatalf("Authorization = %q want %q", header.Get("Authorization"), wantAuth)
	}
	if strings.Contains(string(body), `name=""`) {
		t.Fatalf("REPORT body has empty comp name: %s", body)
	}
	if !strings.Contains(string(body), `name="VCALENDAR"`) {
		t.Fatalf("REPORT body missing VCALENDAR root comp: %s", body)
	}

	queryPath, query := fake.snapshotQuery()
	if queryPath != wantAgentColl {
		t.Fatalf("fake saw query path %q want %q", queryPath, wantAgentColl)
	}
	if query == nil {
		t.Fatal("fake saw nil query; want VCALENDAR comp filter")
	}
	// ListCalendarObjects uses the comp-filter Name "VCALENDAR" so the
	// REPORT body is well-formed (an empty calendar-query is rejected).
	if !strings.EqualFold(query.CompFilter.Name, "VCALENDAR") {
		t.Fatalf("CompFilter.Name = %q want VCALENDAR (no-filter list still needs root comp-filter)", query.CompFilter.Name)
	}
	if len(query.CompFilter.Comps) != 0 || len(query.CompFilter.Props) != 0 {
		t.Fatalf("CompFilter should have no child filters; got %+v", query.CompFilter)
	}
}

func TestAgentBackend_ListCalendarObjects_ReturnsMultiple(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcaldav.CalendarObject{
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-1.ics",
			Data: buildAgentSampleICS("uid-1"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-2.ics",
			Data: buildAgentSampleICS("uid-2"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.ListCalendarObjects(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("ListCalendarObjects: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d want 2", len(got))
	}
	wantPaths := map[string]bool{
		"/dav/calendar/a_" + acc.String() + "/calendars/work/evt-1.ics": false,
		"/dav/calendar/a_" + acc.String() + "/calendars/work/evt-2.ics": false,
	}
	for _, o := range got {
		if _, ok := wantPaths[o.Path]; !ok {
			t.Fatalf("unexpected path %q", o.Path)
		}
		wantPaths[o.Path] = true
	}
	for p, seen := range wantPaths {
		if !seen {
			t.Fatalf("missing path %q", p)
		}
	}
}

func TestAgentBackend_ListCalendarObjects_DropsForeignAgentPaths(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcaldav.CalendarObject{
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-1.ics",
			Data: buildAgentSampleICS("uid-1"),
			ETag: uuid.NewString(),
		},
		{
			// Foreign mailbox -- must be dropped silently so the panel
			// URL space can never quote a non-tenant href.
			Path: "/dav/calendar/bob@example.org/work/evt-x.ics",
			Data: buildAgentSampleICS("uid-x"),
			ETag: uuid.NewString(),
		},
		{
			// Bad slug shape -- must be dropped.
			Path: "/dav/calendar/" + mailbox + "/UpperBad/evt-y.ics",
			Data: buildAgentSampleICS("uid-y"),
			ETag: uuid.NewString(),
		},
		{
			// Bad resource extension -- must be dropped.
			Path: "/dav/calendar/" + mailbox + "/work/evt.txt",
			Data: buildAgentSampleICS("uid-z"),
			ETag: uuid.NewString(),
		},
		{
			// Same mailbox, wrong collection -- must be dropped so a
			// malformed agent cannot inject another calendar's object
			// into this collection listing.
			Path: "/dav/calendar/" + mailbox + "/personal/evt-other.ics",
			Data: buildAgentSampleICS("uid-other"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.ListCalendarObjects(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("ListCalendarObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d want 1 (foreign / bad-slug / bad-resource / wrong-calendar must be dropped)", len(got))
	}
	want := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt-1.ics"
	if got[0].Path != want {
		t.Fatalf("path = %q want %q", got[0].Path, want)
	}
}

func TestAgentBackend_ListCalendarObjects_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.ListCalendarObjects(ctx, "/dav/calendar/a_"+otherAcc.String()+"/calendars/work/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called on cross-account list")
	}
}

func TestAgentBackend_ListCalendarObjects_MalformedPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.ListCalendarObjects(ctx, "/wrong/prefix/work/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called for malformed path")
	}
}

func TestAgentBackend_ListCalendarObjects_MissingCalendar404(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryError = dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: not found"))

	_, err := ab.ListCalendarObjects(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/missing/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_ListCalendarObjects_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	_, err := ab.ListCalendarObjects(context.Background(), "/dav/calendar/a_"+uuid.New().String()+"/calendars/work/", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListCalendarObjects_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.ListCalendarObjects(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListCalendarObjects_RedactsUpstreamErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" with hunter2 at "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/calendar", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err = ab.ListCalendarObjects(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/", nil)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/calendar/" + mailbox} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
}

// ----- QueryCalendarObjects -----

func TestAgentBackend_QueryCalendarObjects_FiltersTranslatedObjects(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	fake.queryObjects = []wcaldav.CalendarObject{
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-1.ics",
			Data: buildAgentSampleICSAt("uid-1", start.Add(24*time.Hour), start.Add(25*time.Hour)),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-2.ics",
			Data: buildAgentSampleICSAt("uid-2", end.Add(24*time.Hour), end.Add(25*time.Hour)),
			ETag: uuid.NewString(),
		},
	}

	q := &wcaldav.CalendarQuery{
		CompFilter: wcaldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []wcaldav.CompFilter{
				{Name: "VEVENT", Start: start, End: end},
			},
		},
	}
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.QueryCalendarObjects(ctx, panelPath, q)
	if err != nil {
		t.Fatalf("QueryCalendarObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	wantPanel := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt-1.ics"
	if got[0].Path != wantPanel {
		t.Fatalf("path = %q want %q", got[0].Path, wantPanel)
	}

	method, path, _, body := capture.snapshot()
	if method != "REPORT" {
		t.Fatalf("method = %q want REPORT", method)
	}
	wantAgentColl := "/dav/calendar/" + mailbox + "/work/"
	if path != wantAgentColl {
		t.Fatalf("agent path = %q want %q", path, wantAgentColl)
	}
	queryPath, fakeQuery := fake.snapshotQuery()
	if queryPath != wantAgentColl {
		t.Fatalf("fake saw query path %q want %q", queryPath, wantAgentColl)
	}
	if fakeQuery == nil {
		t.Fatal("fake saw nil query")
	}
	if !strings.EqualFold(fakeQuery.CompFilter.Name, "VCALENDAR") {
		t.Fatalf("root CompFilter.Name = %q want VCALENDAR", fakeQuery.CompFilter.Name)
	}
	if len(fakeQuery.CompFilter.Comps) != 0 {
		t.Fatalf("agent query should list all objects before local filtering; got nested filters %+v", fakeQuery.CompFilter.Comps)
	}
	if strings.Contains(string(body), `name=""`) {
		t.Fatalf("REPORT body has empty comp name: %s", body)
	}
}

func TestAgentBackend_QueryCalendarObjects_EmptyFilterStillCallsAgent(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcaldav.CalendarObject{{
		Path: "/dav/calendar/" + mailbox + "/work/evt-1.ics",
		Data: buildAgentSampleICS("uid-1"),
		ETag: uuid.NewString(),
	}}

	// Caller-supplied query with no CompFilter at all must still
	// translate into a well-formed REPORT against the agent (we mirror
	// the ListCalendarObjects fallback: root comp-filter = VCALENDAR).
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.QueryCalendarObjects(ctx, panelPath, &wcaldav.CalendarQuery{})
	if err != nil {
		t.Fatalf("QueryCalendarObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	_, fakeQuery := fake.snapshotQuery()
	if fakeQuery == nil {
		t.Fatal("fake saw nil query")
	}
	if !strings.EqualFold(fakeQuery.CompFilter.Name, "VCALENDAR") {
		t.Fatalf("CompFilter.Name = %q want VCALENDAR fallback", fakeQuery.CompFilter.Name)
	}
	_, _, _, body := capture.snapshot()
	if strings.Contains(string(body), `name=""`) {
		t.Fatalf("REPORT body has empty comp name: %s", body)
	}
}

func TestAgentBackend_QueryCalendarObjects_DropsForeignAgentPaths(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcaldav.CalendarObject{
		{
			Path: "/dav/calendar/" + mailbox + "/work/evt-1.ics",
			Data: buildAgentSampleICS("uid-1"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/calendar/bob@example.org/work/evt-x.ics",
			Data: buildAgentSampleICS("uid-x"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/calendar/" + mailbox + "/personal/evt-y.ics",
			Data: buildAgentSampleICS("uid-y"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	got, err := ab.QueryCalendarObjects(ctx, panelPath, &wcaldav.CalendarQuery{
		CompFilter: wcaldav.CompFilter{Name: "VCALENDAR"},
	})
	if err != nil {
		t.Fatalf("QueryCalendarObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d want 1 (foreign mailbox and wrong-calendar hrefs must be dropped)", len(got))
	}
	want := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt-1.ics"
	if got[0].Path != want {
		t.Fatalf("path = %q want %q", got[0].Path, want)
	}
}

func TestAgentBackend_QueryCalendarObjects_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.QueryCalendarObjects(ctx,
		"/dav/calendar/a_"+otherAcc.String()+"/calendars/work/",
		&wcaldav.CalendarQuery{CompFilter: wcaldav.CompFilter{Name: "VCALENDAR"}},
	)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called on cross-account query")
	}
}

func TestAgentBackend_QueryCalendarObjects_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	_, err := ab.QueryCalendarObjects(context.Background(),
		"/dav/calendar/a_"+uuid.New().String()+"/calendars/work/",
		&wcaldav.CalendarQuery{},
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_QueryCalendarObjects_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.QueryCalendarObjects(ctx,
		"/dav/calendar/a_"+acc.String()+"/calendars/work/",
		&wcaldav.CalendarQuery{},
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_QueryCalendarObjects_Upstream4xxSurfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	// 403 on the agent must surface as a DAV error (not 200 with empty
	// list or a generic 502).
	fake.queryError = dav.NewHTTPError(http.StatusForbidden, errors.New("dav/fake: forbidden"))

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	_, err := ab.QueryCalendarObjects(ctx, panelPath, &wcaldav.CalendarQuery{
		CompFilter: wcaldav.CompFilter{Name: "VCALENDAR"},
	})
	if err == nil {
		t.Fatal("expected upstream 403 to surface")
	}
	if code, ok := extractHTTPStatus(err); !ok || code != http.StatusForbidden {
		t.Fatalf("err = %v want HTTP 403", err)
	}
	msg := err.Error()
	if strings.Contains(msg, "hunter2") || strings.Contains(msg, "/dav/calendar/"+mailbox) {
		t.Fatalf("err = %v leaked secrets", err)
	}
}

func TestAgentBackend_QueryCalendarObjects_RedactsUpstreamErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" with hunter2 at "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/calendar", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err = ab.QueryCalendarObjects(ctx,
		"/dav/calendar/a_"+acc.String()+"/calendars/work/",
		&wcaldav.CalendarQuery{CompFilter: wcaldav.CompFilter{Name: "VCALENDAR"}},
	)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/calendar/" + mailbox} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
}
