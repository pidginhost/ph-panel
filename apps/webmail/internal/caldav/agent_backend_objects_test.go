package caldav

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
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

// recordingAgentDAV is a fakeAgentDAV variant that records the
// per-request inputs the object verbs receive so the tests can assert
// path translation, conditional-header forwarding, and body shape.
//
// The wcaldav.Handler that wraps it reads If-Match / If-None-Match from
// the request headers into the PutCalendarObjectOptions struct, so for
// PUT we capture them straight off opts. DELETE has no opts arg in the
// wcaldav.Backend contract; the fixture captures the raw request
// headers separately via requestCapture below.
type recordingAgentDAV struct {
	mailbox string
	cals    []wcaldav.Calendar
	objects map[string]wcaldav.CalendarObject

	mu                      sync.Mutex
	putPath                 string
	putOpts                 wcaldav.PutCalendarObjectOptions
	putCalendar             *ical.Calendar
	createCalendarPath      string
	createCalendarReq       *wcaldav.Calendar
	deletePath              string
	getObjectPath           string
	putError                error
	createError             error
	deleteError             error
	getObjectError          error
	putReturn               *wcaldav.CalendarObject
	getObjectReturn         *wcaldav.CalendarObject
	objectIfMatchConflict   bool // PUT/DELETE return 412 on If-Match
	noneMatchWildcardExists bool // PUT returns 412 when client sent If-None-Match:* but the row exists
}

func newRecordingAgentDAV(mailbox string) *recordingAgentDAV {
	return &recordingAgentDAV{mailbox: mailbox, objects: map[string]wcaldav.CalendarObject{}}
}

func (f *recordingAgentDAV) CurrentUserPrincipal(_ context.Context) (string, error) {
	return "/dav/principals/" + f.mailbox + "/", nil
}

func (f *recordingAgentDAV) CalendarHomeSetPath(_ context.Context) (string, error) {
	return "/dav/calendar/" + f.mailbox + "/", nil
}

func (f *recordingAgentDAV) ListCalendars(_ context.Context) ([]wcaldav.Calendar, error) {
	out := make([]wcaldav.Calendar, len(f.cals))
	copy(out, f.cals)
	return out, nil
}

func (f *recordingAgentDAV) GetCalendar(_ context.Context, urlPath string) (*wcaldav.Calendar, error) {
	for i := range f.cals {
		if f.cals[i].Path == urlPath {
			c := f.cals[i]
			return &c, nil
		}
	}
	return nil, dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: not found"))
}

func (f *recordingAgentDAV) CreateCalendar(_ context.Context, cal *wcaldav.Calendar) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalendarPath = cal.Path
	copy := *cal
	f.createCalendarReq = &copy
	if f.createError != nil {
		return f.createError
	}
	return nil
}

func (f *recordingAgentDAV) GetCalendarObject(_ context.Context, urlPath string, _ *wcaldav.CalendarCompRequest) (*wcaldav.CalendarObject, error) {
	f.mu.Lock()
	f.getObjectPath = urlPath
	out := f.getObjectReturn
	err := f.getObjectError
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if out != nil {
		// Echo back path so server stamps it correctly when needed.
		clone := *out
		if clone.Path == "" {
			clone.Path = urlPath
		}
		return &clone, nil
	}
	if obj, ok := f.objects[urlPath]; ok {
		clone := obj
		clone.Path = urlPath
		return &clone, nil
	}
	return nil, dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: object not found"))
}

func (f *recordingAgentDAV) ListCalendarObjects(_ context.Context, _ string, _ *wcaldav.CalendarCompRequest) ([]wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *recordingAgentDAV) QueryCalendarObjects(_ context.Context, _ string, _ *wcaldav.CalendarQuery) ([]wcaldav.CalendarObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *recordingAgentDAV) PutCalendarObject(_ context.Context, urlPath string, cal *ical.Calendar, opts *wcaldav.PutCalendarObjectOptions) (*wcaldav.CalendarObject, error) {
	f.mu.Lock()
	f.putPath = urlPath
	if opts != nil {
		f.putOpts = *opts
	} else {
		f.putOpts = wcaldav.PutCalendarObjectOptions{}
	}
	f.putCalendar = cal
	conflictIfMatch := f.objectIfMatchConflict
	conflictNoneMatch := f.noneMatchWildcardExists
	out := f.putReturn
	err := f.putError
	f.mu.Unlock()
	if conflictIfMatch && opts != nil && opts.IfMatch.IsSet() {
		return nil, dav.NewHTTPError(http.StatusPreconditionFailed, errors.New("dav/fake: If-Match precondition failed"))
	}
	if conflictNoneMatch && opts != nil && opts.IfNoneMatch.IsWildcard() {
		return nil, dav.NewHTTPError(http.StatusPreconditionFailed, errors.New("dav/fake: If-None-Match:* precondition failed"))
	}
	if err != nil {
		return nil, err
	}
	if out != nil {
		clone := *out
		if clone.Path == "" {
			clone.Path = urlPath
		}
		return &clone, nil
	}
	return &wcaldav.CalendarObject{Path: urlPath, ETag: uuid.NewString(), ModTime: time.Now().UTC()}, nil
}

func (f *recordingAgentDAV) DeleteCalendarObject(_ context.Context, urlPath string) error {
	f.mu.Lock()
	f.deletePath = urlPath
	err := f.deleteError
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return nil
}

var _ wcaldav.Backend = (*recordingAgentDAV)(nil)

// requestCapture stores the headers of every inbound HTTP request so
// the tests can assert the raw If-Match / If-None-Match wire values
// that the wcaldav.Handler doesn't surface through DeleteCalendarObject.
type requestCapture struct {
	mu         sync.Mutex
	wrapped    http.Handler
	lastMethod string
	lastPath   string
	lastHeader http.Header
	lastBody   []byte
}

func (c *requestCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	c.mu.Lock()
	c.lastMethod = r.Method
	c.lastPath = r.URL.Path
	c.lastHeader = r.Header.Clone()
	c.lastBody = append([]byte(nil), body...)
	c.mu.Unlock()
	c.wrapped.ServeHTTP(w, r)
}

func (c *requestCapture) snapshot() (method, path string, header http.Header, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastMethod, c.lastPath, c.lastHeader.Clone(), append([]byte(nil), c.lastBody...)
}

// newAgentObjectFixture wires the recording fake behind a real
// wcaldav.Handler hosted on httptest.Server and returns an AgentBackend
// pointed at it. Mirrors newAgentFixture but exposes the recording
// fake and request capture so the object-verb tests can assert what
// the agent actually saw.
func newAgentObjectFixture(t *testing.T, mailbox string) (*agentTestServer, *recordingAgentDAV, *requestCapture, *AgentBackend) {
	t.Helper()
	fake := newRecordingAgentDAV(mailbox)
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

func buildAgentSampleICS(uid string) *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//phpanel-test//EN")
	evt := ical.NewComponent(ical.CompEvent)
	evt.Props.SetText(ical.PropUID, uid)
	evt.Props.SetDateTime(ical.PropDateTimeStamp, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	evt.Props.SetDateTime(ical.PropDateTimeStart, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	evt.Props.SetDateTime(ical.PropDateTimeEnd, time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC))
	evt.Props.SetText(ical.PropSummary, "test event")
	cal.Children = append(cal.Children, evt)
	return cal
}

// ----- panelResourcePath / parsePanelResourcePath -----

func TestAgentBackend_PanelResourcePath_Shape(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	acc := uuid.New()
	got := ab.panelResourcePath(acc, "work", "evt.ics")
	want := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentBackend_ParsePanelResourcePath_Accepts(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	acc := uuid.New()
	gotAcc, slug, name, err := ab.parsePanelResourcePath("/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotAcc != acc || slug != "work" || name != "evt.ics" {
		t.Fatalf("got acc=%s slug=%q name=%q", gotAcc, slug, name)
	}
}

func TestAgentBackend_ParsePanelResourcePath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/calendar")
	acc := uuid.New()
	cases := []string{
		"",
		"a_" + acc.String() + "/calendars/work/evt.ics",
		"/wrong/prefix/a_" + acc.String() + "/calendars/work/evt.ics",
		"/dav/calendar/b_uuid/calendars/work/evt.ics",
		"/dav/calendar/a_not-a-uuid/calendars/work/evt.ics",
		"/dav/calendar/a_" + acc.String() + "/not-calendars/work/evt.ics",
		"/dav/calendar/a_" + acc.String() + "/calendars/Bad-Slug/evt.ics",
		"/dav/calendar/a_" + acc.String() + "/calendars/work/evt.txt", // bad extension
		"/dav/calendar/a_" + acc.String() + "/calendars/work/",        // collection, not resource
		"/dav/calendar/a_" + acc.String() + "/calendars/work/x/y.ics", // nested
	}
	for _, c := range cases {
		if _, _, _, err := ab.parsePanelResourcePath(c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

// ----- CreateCalendar -----

func TestAgentBackend_CreateCalendar_SendsMKCOLAgainstAgent(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	if err := ab.CreateCalendar(ctx, &wcaldav.Calendar{
		Path:        panelPath,
		Name:        "Work",
		Description: "stuff",
	}); err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}

	method, path, header, body := capture.snapshot()
	if method != "MKCOL" {
		t.Fatalf("method = %q want MKCOL", method)
	}
	wantPath := "/dav/calendar/" + mailbox + "/work/"
	if path != wantPath {
		t.Fatalf("path = %q want %q", path, wantPath)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if got := header.Get("Authorization"); got != wantAuth {
		t.Fatalf("Authorization = %q want %q", got, wantAuth)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(strings.ToLower(ct), "xml") {
		t.Fatalf("Content-Type = %q want xml media type", ct)
	}
	if len(body) == 0 {
		t.Fatal("MKCOL body was empty; expected mkcol XML with calendar resourcetype")
	}
	// The wcaldav.Handler's mkcolReq parser requires both the
	// DAV:collection and CALDAV:calendar resource types and the
	// displayname; if any of them are missing the recorded
	// createCalendarReq stays nil because the handler errors before
	// calling Backend.CreateCalendar.
	if fake.createCalendarReq == nil {
		t.Fatal("agent fake did not see CreateCalendar; body must include collection + calendar resource types")
	}
	wantAgentPath := "/dav/calendar/" + mailbox + "/work/"
	if fake.createCalendarPath != wantAgentPath {
		t.Fatalf("agent saw path %q want %q", fake.createCalendarPath, wantAgentPath)
	}
	if fake.createCalendarReq.Name != "Work" {
		t.Fatalf("agent saw display name %q want Work", fake.createCalendarReq.Name)
	}
}

func TestAgentBackend_CreateCalendar_EscapesReservedMailboxChars(t *testing.T) {
	mailbox := "alice%tag@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/"
	if err := ab.CreateCalendar(ctx, &wcaldav.Calendar{
		Path: panelPath,
		Name: "Work",
	}); err != nil {
		t.Fatalf("CreateCalendar: %v", err)
	}

	_, gotPath, _, _ := capture.snapshot()
	wantPath := "/dav/calendar/" + mailbox + "/work/"
	if gotPath != wantPath {
		t.Fatalf("agent path = %q want %q", gotPath, wantPath)
	}
	if fake.createCalendarReq == nil {
		t.Fatal("agent fake did not see CreateCalendar")
	}
}

func TestAgentBackend_CreateCalendar_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	err := ab.CreateCalendar(ctx, &wcaldav.Calendar{
		Path: "/dav/calendar/a_" + otherAcc.String() + "/calendars/work/",
	})
	if err == nil {
		t.Fatal("expected cross-account 404")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.createCalendarReq != nil {
		t.Fatal("agent must not be called on a cross-account MKCOL")
	}
}

func TestAgentBackend_CreateCalendar_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	err := ab.CreateCalendar(context.Background(), &wcaldav.Calendar{
		Path: "/dav/calendar/a_" + uuid.New().String() + "/calendars/work/",
	})
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_CreateCalendar_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	err := ab.CreateCalendar(ctx, &wcaldav.Calendar{
		Path: "/dav/calendar/a_" + acc.String() + "/calendars/work/",
	})
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_CreateCalendar_RedactsOutboundErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" at "+r.URL.Path+" with hunter2", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/calendar", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	err = ab.CreateCalendar(ctx, &wcaldav.Calendar{
		Path: "/dav/calendar/a_" + acc.String() + "/calendars/work/",
		Name: "Work",
	})
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/calendar/" + mailbox} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
	// The status-mapper folds the upstream response body into a fixed
	// "upstream status <code>" string so the agent's error text never
	// makes it back to the panel client. Either that or the generic
	// "upstream DAV request failed" form (transport-layer failures)
	// is acceptable; both shapes guarantee no secret leakage.
	if !strings.Contains(msg, "upstream status 500") && !strings.Contains(msg, "upstream DAV request failed") {
		t.Fatalf("err = %q want generic upstream form", msg)
	}
}

// ----- GetCalendarObject -----

func TestAgentBackend_GetCalendarObject_TranslatesPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	agentObjectPath := "/dav/calendar/" + mailbox + "/work/evt.ics"
	storedETag := uuid.NewString()
	fake.objects[agentObjectPath] = wcaldav.CalendarObject{
		Data:    buildAgentSampleICS("uid-1"),
		ETag:    storedETag,
		ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	got, err := ab.GetCalendarObject(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("GetCalendarObject: %v", err)
	}
	if got == nil {
		t.Fatal("expected CalendarObject, got nil")
	}
	if got.Path != panelPath {
		t.Fatalf("returned path = %q want %q (must be rewritten to panel format)", got.Path, panelPath)
	}
	if got.ETag != storedETag {
		t.Fatalf("etag = %q want %q", got.ETag, storedETag)
	}
	if got.Data == nil {
		t.Fatal("calendar data is nil")
	}

	method, path, header, _ := capture.snapshot()
	if method != http.MethodGet {
		t.Fatalf("method = %q want GET", method)
	}
	if path != agentObjectPath {
		t.Fatalf("agent saw path %q want %q", path, agentObjectPath)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if got := header.Get("Authorization"); got != wantAuth {
		t.Fatalf("Authorization = %q want %q", got, wantAuth)
	}
	if fake.getObjectPath != agentObjectPath {
		t.Fatalf("agent backend saw path %q want %q", fake.getObjectPath, agentObjectPath)
	}
}

func TestAgentBackend_GetCalendarObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.GetCalendarObject(ctx, "/dav/calendar/a_"+otherAcc.String()+"/calendars/work/evt.ics", nil)
	if err == nil {
		t.Fatal("expected cross-account 404")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.getObjectPath != "" {
		t.Fatal("agent must not be called on cross-account GET")
	}
}

func TestAgentBackend_GetCalendarObject_MalformedPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.GetCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/bad.txt", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.getObjectPath != "" {
		t.Fatal("agent must not be called for a malformed resource name")
	}
}

func TestAgentBackend_GetCalendarObject_MissingUpstreamObjectReturns404(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.GetCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/missing.ics", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_GetCalendarObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	_, err := ab.GetCalendarObject(context.Background(), "/dav/calendar/a_"+uuid.New().String()+"/calendars/work/evt.ics", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_GetCalendarObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.GetCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_GetCalendarObject_RedactsUpstreamErrors(t *testing.T) {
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

	_, err = ab.GetCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics", nil)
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

// ----- PutCalendarObject -----

func TestAgentBackend_PutCalendarObject_ForwardsBodyAndAuth(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	wantETag := uuid.NewString()
	fake.putReturn = &wcaldav.CalendarObject{
		ETag:    wantETag,
		ModTime: time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC),
	}

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	got, err := ab.PutCalendarObject(ctx, panelPath, buildAgentSampleICS("uid-1"), nil)
	if err != nil {
		t.Fatalf("PutCalendarObject: %v", err)
	}
	if got == nil {
		t.Fatal("expected CalendarObject, got nil")
	}
	if got.Path != panelPath {
		t.Fatalf("returned path = %q want %q (panel form)", got.Path, panelPath)
	}
	if got.ETag != wantETag {
		t.Fatalf("etag = %q want %q", got.ETag, wantETag)
	}

	method, path, header, body := capture.snapshot()
	if method != http.MethodPut {
		t.Fatalf("method = %q want PUT", method)
	}
	wantAgentPath := "/dav/calendar/" + mailbox + "/work/evt.ics"
	if path != wantAgentPath {
		t.Fatalf("agent path = %q want %q", path, wantAgentPath)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if header.Get("Authorization") != wantAuth {
		t.Fatalf("Authorization = %q want %q", header.Get("Authorization"), wantAuth)
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, ical.MIMEType) {
		t.Fatalf("Content-Type = %q want text/calendar", ct)
	}
	if !bytes.Contains(body, []byte("UID:uid-1")) {
		t.Fatalf("body did not contain serialised UID; body=%q", body)
	}
	if fake.putPath != wantAgentPath {
		t.Fatalf("fake saw put path %q want %q", fake.putPath, wantAgentPath)
	}
}

func TestAgentBackend_PutCalendarObject_ForwardsIfMatch(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	etag := uuid.NewString()
	opts := &wcaldav.PutCalendarObjectOptions{
		IfMatch: dav.ConditionalMatch("\"" + etag + "\""),
	}
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	_, err := ab.PutCalendarObject(ctx, panelPath, buildAgentSampleICS("uid-1"), opts)
	if err != nil {
		t.Fatalf("PutCalendarObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-Match"); got != "\""+etag+"\"" {
		t.Fatalf("If-Match header = %q want quoted etag", got)
	}
	if !fake.putOpts.IfMatch.IsSet() {
		t.Fatal("fake never saw If-Match in opts")
	}
}

func TestAgentBackend_PutCalendarObject_ForwardsIfNoneMatchWildcard(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	opts := &wcaldav.PutCalendarObjectOptions{
		IfNoneMatch: dav.ConditionalMatch("*"),
	}
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	_, err := ab.PutCalendarObject(ctx, panelPath, buildAgentSampleICS("uid-1"), opts)
	if err != nil {
		t.Fatalf("PutCalendarObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-None-Match"); got != "*" {
		t.Fatalf("If-None-Match header = %q want *", got)
	}
	if !fake.putOpts.IfNoneMatch.IsWildcard() {
		t.Fatal("fake never saw If-None-Match wildcard")
	}
}

func TestAgentBackend_PutCalendarObject_IfMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.objectIfMatchConflict = true

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	opts := &wcaldav.PutCalendarObjectOptions{IfMatch: dav.ConditionalMatch("\"" + etag + "\"")}
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"

	_, err := ab.PutCalendarObject(ctx, panelPath, buildAgentSampleICS("uid-1"), opts)
	if err == nil {
		t.Fatal("expected 412 from If-Match conflict")
	}
	if !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_PutCalendarObject_IfNoneMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.noneMatchWildcardExists = true

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	opts := &wcaldav.PutCalendarObjectOptions{IfNoneMatch: dav.ConditionalMatch("*")}
	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"

	_, err := ab.PutCalendarObject(ctx, panelPath, buildAgentSampleICS("uid-1"), opts)
	if err == nil {
		t.Fatal("expected 412 from If-None-Match:* conflict")
	}
	if !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_PutCalendarObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.PutCalendarObject(ctx, "/dav/calendar/a_"+otherAcc.String()+"/calendars/work/evt.ics", buildAgentSampleICS("uid-1"), nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.putPath != "" {
		t.Fatal("agent must not be called on cross-account PUT")
	}
}

func TestAgentBackend_PutCalendarObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	_, err := ab.PutCalendarObject(context.Background(),
		"/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics",
		buildAgentSampleICS("uid-1"), nil,
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_PutCalendarObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.PutCalendarObject(ctx,
		"/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics",
		buildAgentSampleICS("uid-1"), nil,
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_PutCalendarObject_NilCalendarBadRequest(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	_, err := ab.PutCalendarObject(ctx,
		"/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics",
		nil, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("err = %v want 400", err)
	}
}

func TestAgentBackend_PutCalendarObject_RedactsUpstreamErrors(t *testing.T) {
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

	_, err = ab.PutCalendarObject(ctx,
		"/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics",
		buildAgentSampleICS("uid-1"), nil,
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

// ----- DeleteCalendarObject -----

func TestAgentBackend_DeleteCalendarObject_ForwardsAuthAndPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	if err := ab.DeleteCalendarObject(ctx, panelPath); err != nil {
		t.Fatalf("DeleteCalendarObject: %v", err)
	}
	method, path, header, _ := capture.snapshot()
	if method != http.MethodDelete {
		t.Fatalf("method = %q want DELETE", method)
	}
	wantAgentPath := "/dav/calendar/" + mailbox + "/work/evt.ics"
	if path != wantAgentPath {
		t.Fatalf("path = %q want %q", path, wantAgentPath)
	}
	if header.Get("Authorization") == "" {
		t.Fatal("Authorization missing")
	}
	if fake.deletePath != wantAgentPath {
		t.Fatalf("fake saw %q want %q", fake.deletePath, wantAgentPath)
	}
}

func TestAgentBackend_DeleteCalendarObject_ForwardsIfMatchFromContext(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	ctx = contextWithDAVConditionals(ctx, dav.ConditionalMatch("\""+etag+"\""), "")

	panelPath := "/dav/calendar/a_" + acc.String() + "/calendars/work/evt.ics"
	if err := ab.DeleteCalendarObject(ctx, panelPath); err != nil {
		t.Fatalf("DeleteCalendarObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-Match"); got != "\""+etag+"\"" {
		t.Fatalf("If-Match header on wire = %q want quoted etag", got)
	}
}

func TestAgentBackend_DeleteCalendarObject_IfMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.deleteError = dav.NewHTTPError(http.StatusPreconditionFailed, errors.New("dav/fake: If-Match precondition failed"))

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	ctx = contextWithDAVConditionals(ctx, dav.ConditionalMatch("\""+etag+"\""), "")

	err := ab.DeleteCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics")
	if err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_DeleteCalendarObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	err := ab.DeleteCalendarObject(ctx, "/dav/calendar/a_"+otherAcc.String()+"/calendars/work/evt.ics")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.deletePath != "" {
		t.Fatal("agent must not be called on cross-account DELETE")
	}
}

func TestAgentBackend_DeleteCalendarObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	err := ab.DeleteCalendarObject(context.Background(), "/dav/calendar/a_"+uuid.New().String()+"/calendars/work/evt.ics")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteCalendarObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := ContextWithAccount(context.Background(), acc, "alice@example.org")
	err := ab.DeleteCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteCalendarObject_RedactsUpstreamErrors(t *testing.T) {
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

	err = ab.DeleteCalendarObject(ctx, "/dav/calendar/a_"+acc.String()+"/calendars/work/evt.ics")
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
