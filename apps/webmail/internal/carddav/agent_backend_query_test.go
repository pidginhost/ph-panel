package carddav

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-vcard"
	dav "github.com/emersion/go-webdav"
	wcarddav "github.com/emersion/go-webdav/carddav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
)

// queryingAgentDAV is a wcarddav.Backend fake tailored to the REPORT
// addressbook-query path. The wcarddav.Handler bypasses
// GetAddressBook for REPORT requests and calls QueryAddressObjects
// straight through, so this fake just needs to record what it saw
// and return canned objects.
type queryingAgentDAV struct {
	mailbox string

	mu           sync.Mutex
	queryPath    string
	query        *wcarddav.AddressBookQuery
	queryObjects []wcarddav.AddressObject
	queryError   error
}

func newQueryingAgentDAV(mailbox string) *queryingAgentDAV {
	return &queryingAgentDAV{mailbox: mailbox}
}

func (f *queryingAgentDAV) CurrentUserPrincipal(_ context.Context) (string, error) {
	return "/dav/principals/" + f.mailbox + "/", nil
}

func (f *queryingAgentDAV) AddressBookHomeSetPath(_ context.Context) (string, error) {
	return "/dav/contacts/" + f.mailbox + "/", nil
}

func (f *queryingAgentDAV) ListAddressBooks(_ context.Context) ([]wcarddav.AddressBook, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) GetAddressBook(_ context.Context, _ string) (*wcarddav.AddressBook, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) CreateAddressBook(_ context.Context, _ *wcarddav.AddressBook) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) DeleteAddressBook(_ context.Context, _ string) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) GetAddressObject(_ context.Context, _ string, _ *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) ListAddressObjects(_ context.Context, _ string, _ *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) QueryAddressObjects(_ context.Context, urlPath string, q *wcarddav.AddressBookQuery) ([]wcarddav.AddressObject, error) {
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

func (f *queryingAgentDAV) PutAddressObject(_ context.Context, _ string, _ vcard.Card, _ *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) DeleteAddressObject(_ context.Context, _ string) error {
	return dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *queryingAgentDAV) snapshotQuery() (string, *wcarddav.AddressBookQuery) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.query == nil {
		return f.queryPath, nil
	}
	copy := *f.query
	return f.queryPath, &copy
}

var _ wcarddav.Backend = (*queryingAgentDAV)(nil)

func cloneObjects(in []wcarddav.AddressObject) []wcarddav.AddressObject {
	out := make([]wcarddav.AddressObject, len(in))
	copy(out, in)
	return out
}

// newAgentQueryFixture wires queryingAgentDAV behind a real
// wcarddav.Handler and returns an AgentBackend pointed at it.
// Mirrors newAgentObjectFixture but exposes the fake's
// QueryAddressObjects so the tests can assert exactly what filter
// the handler saw.
func newAgentQueryFixture(t *testing.T, mailbox string) (*agentTestServer, *queryingAgentDAV, *requestCapture, *AgentBackend) {
	t.Helper()
	fake := newQueryingAgentDAV(mailbox)
	handler := &wcarddav.Handler{Backend: fake, Prefix: "/dav"}
	capture := &requestCapture{wrapped: handler}
	srv := newAgentTestServer(t, capture)
	t.Cleanup(srv.Close)
	ab, err := NewAgentBackend(srv.URL, "/dav/contacts",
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
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	mailbox := "alice+work@example.org"
	slug, resource, err := ab.parseAgentResourcePath(mailbox, "/dav/contacts/"+mailbox+"/work/contact-1.vcf")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if slug != "work" || resource != "contact-1.vcf" {
		t.Fatalf("got slug=%q resource=%q", slug, resource)
	}
}

func TestAgentBackend_ParseAgentResourcePath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	mailbox := "alice@example.org"
	cases := []string{
		"",
		"/wrong/prefix/" + mailbox + "/work/contact.vcf",
		"/dav/contacts/bob@example.org/work/contact.vcf",       // foreign mailbox
		"/dav/contacts/" + mailbox + "/work/",                  // collection, not resource
		"/dav/contacts/" + mailbox + "/Bad-Slug/contact.vcf",   // bad slug
		"/dav/contacts/" + mailbox + "/work/contact.txt",       // bad resource extension
		"/dav/contacts/" + mailbox + "/work/extra/contact.vcf", // nested
		"/dav/contacts/" + mailbox + "/work",                   // no resource at all
	}
	for _, c := range cases {
		if _, _, err := ab.parseAgentResourcePath(mailbox, c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

// ----- ListAddressObjects -----

func TestAgentBackend_ListAddressObjects_ReturnsTranslatedPaths_Single(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	agentPath := "/dav/contacts/" + mailbox + "/work/contact-1.vcf"
	storedETag := uuid.NewString()
	fake.queryObjects = []wcarddav.AddressObject{{
		Path:    agentPath,
		Card:    buildAgentSampleVCard("uid-1", "Alice"),
		ETag:    storedETag,
		ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.ListAddressObjects(ctx, panelPath, &wcarddav.AddressDataRequest{AllProp: true})
	if err != nil {
		t.Fatalf("ListAddressObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	wantPanelResource := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-1.vcf"
	if got[0].Path != wantPanelResource {
		t.Fatalf("path = %q want %q (must be rewritten)", got[0].Path, wantPanelResource)
	}
	if got[0].ETag != storedETag {
		t.Fatalf("etag = %q want %q", got[0].ETag, storedETag)
	}
	if got[0].Card == nil {
		t.Fatal("card is nil")
	}

	// Verify the request hit the right agent path and carried Basic auth.
	method, path, header, body := capture.snapshot()
	if method != "REPORT" {
		t.Fatalf("method = %q want REPORT", method)
	}
	wantAgentColl := "/dav/contacts/" + mailbox + "/work/"
	if path != wantAgentColl {
		t.Fatalf("agent path = %q want %q", path, wantAgentColl)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if header.Get("Authorization") != wantAuth {
		t.Fatalf("Authorization = %q want %q", header.Get("Authorization"), wantAuth)
	}
	// REPORT body must include the FN prop-filter the agent client emits
	// so the server-side parser accepts the addressbook-query.
	if !strings.Contains(string(body), `name="FN"`) {
		t.Fatalf("REPORT body missing FN prop-filter: %s", body)
	}

	queryPath, query := fake.snapshotQuery()
	if queryPath != wantAgentColl {
		t.Fatalf("fake saw query path %q want %q", queryPath, wantAgentColl)
	}
	if query == nil {
		t.Fatal("fake saw nil query")
	}
	// ListAddressObjects ships exactly one prop-filter (FN); the
	// presence is what makes the wire request well-formed.
	if len(query.PropFilters) != 1 || !strings.EqualFold(query.PropFilters[0].Name, vcard.FieldFormattedName) {
		t.Fatalf("PropFilters = %+v want single FN entry", query.PropFilters)
	}
}

func TestAgentBackend_ListAddressObjects_ReturnsMultiple(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcarddav.AddressObject{
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf",
			Card: buildAgentSampleVCard("uid-1", "Alice"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-2.vcf",
			Card: buildAgentSampleVCard("uid-2", "Bob"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.ListAddressObjects(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("ListAddressObjects: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d want 2", len(got))
	}
	wantPaths := map[string]bool{
		"/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-1.vcf": false,
		"/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-2.vcf": false,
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

func TestAgentBackend_ListAddressObjects_DropsForeignAgentPaths(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcarddav.AddressObject{
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf",
			Card: buildAgentSampleVCard("uid-1", "Alice"),
			ETag: uuid.NewString(),
		},
		{
			// Foreign mailbox -- must be dropped silently so the panel
			// URL space can never quote a non-tenant href.
			Path: "/dav/contacts/bob@example.org/work/contact-x.vcf",
			Card: buildAgentSampleVCard("uid-x", "X"),
			ETag: uuid.NewString(),
		},
		{
			// Bad slug shape -- must be dropped.
			Path: "/dav/contacts/" + mailbox + "/UpperBad/contact-y.vcf",
			Card: buildAgentSampleVCard("uid-y", "Y"),
			ETag: uuid.NewString(),
		},
		{
			// Bad resource extension -- must be dropped.
			Path: "/dav/contacts/" + mailbox + "/work/contact.txt",
			Card: buildAgentSampleVCard("uid-z", "Z"),
			ETag: uuid.NewString(),
		},
		{
			// Same mailbox, wrong collection -- must be dropped so a
			// malformed agent cannot inject another addressbook's
			// object into this collection listing.
			Path: "/dav/contacts/" + mailbox + "/personal/contact-other.vcf",
			Card: buildAgentSampleVCard("uid-other", "O"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.ListAddressObjects(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("ListAddressObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d want 1 (foreign / bad-slug / bad-resource / wrong-addressbook must be dropped)", len(got))
	}
	want := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-1.vcf"
	if got[0].Path != want {
		t.Fatalf("path = %q want %q", got[0].Path, want)
	}
}

func TestAgentBackend_ListAddressObjects_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.ListAddressObjects(ctx, "/dav/contacts/a_"+otherAcc.String()+"/addressbooks/work/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called on cross-account list")
	}
}

func TestAgentBackend_ListAddressObjects_MalformedPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.ListAddressObjects(ctx, "/wrong/prefix/work/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called for malformed path")
	}
}

func TestAgentBackend_ListAddressObjects_MissingAddressbook404(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryError = dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: not found"))

	_, err := ab.ListAddressObjects(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/missing/", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_ListAddressObjects_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	_, err := ab.ListAddressObjects(context.Background(), "/dav/contacts/a_"+uuid.New().String()+"/addressbooks/work/", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListAddressObjects_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.ListAddressObjects(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/work/", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_ListAddressObjects_RedactsUpstreamErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" with hunter2 at "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/contacts", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err = ab.ListAddressObjects(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/work/", nil)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/contacts/" + mailbox} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
}

// ----- QueryAddressObjects -----

func TestAgentBackend_QueryAddressObjects_FiltersTranslatedObjects(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	// Two cards: one matches "Alice" on FN, one doesn't.
	fake.queryObjects = []wcarddav.AddressObject{
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf",
			Card: buildAgentSampleVCard("uid-1", "Alice Smith"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-2.vcf",
			Card: buildAgentSampleVCard("uid-2", "Bob Jones"),
			ETag: uuid.NewString(),
		},
	}

	q := &wcarddav.AddressBookQuery{
		PropFilters: []wcarddav.PropFilter{
			{
				Name: vcard.FieldFormattedName,
				TextMatches: []wcarddav.TextMatch{
					{Text: "Alice", MatchType: wcarddav.MatchContains},
				},
			},
		},
	}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.QueryAddressObjects(ctx, panelPath, q)
	if err != nil {
		t.Fatalf("QueryAddressObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	wantPanel := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-1.vcf"
	if got[0].Path != wantPanel {
		t.Fatalf("path = %q want %q", got[0].Path, wantPanel)
	}

	method, path, _, body := capture.snapshot()
	if method != "REPORT" {
		t.Fatalf("method = %q want REPORT", method)
	}
	wantAgentColl := "/dav/contacts/" + mailbox + "/work/"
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
	// QueryAddressObjects forwards a list-all REPORT (single FN
	// prop-filter, no text-match) and applies the caller's filter
	// locally; if the wire body carried Alice the agent would do the
	// filtering and we couldn't assert parity with the local Backend.
	if len(fakeQuery.PropFilters) != 1 || len(fakeQuery.PropFilters[0].TextMatches) != 0 {
		t.Fatalf("agent should see one FN prop-filter with no text-matches; got %+v", fakeQuery.PropFilters)
	}
	if strings.Contains(string(body), "Alice") {
		t.Fatalf("REPORT body must not include caller's text-match value; body=%s", body)
	}
	if !strings.Contains(string(body), `name="FN"`) {
		t.Fatalf("REPORT body missing FN prop-filter: %s", body)
	}
}

func TestAgentBackend_QueryAddressObjects_NilFilterStillCallsAgent(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcarddav.AddressObject{{
		Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf",
		Card: buildAgentSampleVCard("uid-1", "Alice"),
		ETag: uuid.NewString(),
	}}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.QueryAddressObjects(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("QueryAddressObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d objects want 1", len(got))
	}
	_, fakeQuery := fake.snapshotQuery()
	if fakeQuery == nil {
		t.Fatal("fake saw nil query")
	}
	if len(fakeQuery.PropFilters) != 1 {
		t.Fatalf("PropFilters = %+v want single FN entry", fakeQuery.PropFilters)
	}
	_, _, _, body := capture.snapshot()
	if !strings.Contains(string(body), `name="FN"`) {
		t.Fatalf("REPORT body missing FN prop-filter: %s", body)
	}
}

func TestAgentBackend_QueryAddressObjects_DropsForeignAgentPaths(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcarddav.AddressObject{
		{
			Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf",
			Card: buildAgentSampleVCard("uid-1", "Alice"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/contacts/bob@example.org/work/contact-x.vcf",
			Card: buildAgentSampleVCard("uid-x", "Bob"),
			ETag: uuid.NewString(),
		},
		{
			Path: "/dav/contacts/" + mailbox + "/personal/contact-y.vcf",
			Card: buildAgentSampleVCard("uid-y", "Y"),
			ETag: uuid.NewString(),
		},
	}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.QueryAddressObjects(ctx, panelPath, &wcarddav.AddressBookQuery{})
	if err != nil {
		t.Fatalf("QueryAddressObjects: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d want 1 (foreign mailbox and wrong-addressbook hrefs must be dropped)", len(got))
	}
	want := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/contact-1.vcf"
	if got[0].Path != want {
		t.Fatalf("path = %q want %q", got[0].Path, want)
	}
}

func TestAgentBackend_QueryAddressObjects_LocalLimitTrims(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	fake.queryObjects = []wcarddav.AddressObject{
		{Path: "/dav/contacts/" + mailbox + "/work/contact-1.vcf", Card: buildAgentSampleVCard("uid-1", "A"), ETag: uuid.NewString()},
		{Path: "/dav/contacts/" + mailbox + "/work/contact-2.vcf", Card: buildAgentSampleVCard("uid-2", "B"), ETag: uuid.NewString()},
		{Path: "/dav/contacts/" + mailbox + "/work/contact-3.vcf", Card: buildAgentSampleVCard("uid-3", "C"), ETag: uuid.NewString()},
	}

	q := &wcarddav.AddressBookQuery{Limit: 2}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	got, err := ab.QueryAddressObjects(ctx, panelPath, q)
	if err != nil {
		t.Fatalf("QueryAddressObjects: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d want 2 after Limit=2", len(got))
	}
}

func TestAgentBackend_QueryAddressObjects_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.QueryAddressObjects(ctx,
		"/dav/contacts/a_"+otherAcc.String()+"/addressbooks/work/",
		&wcarddav.AddressBookQuery{},
	)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.queryPath != "" {
		t.Fatal("agent must not be called on cross-account query")
	}
}

func TestAgentBackend_QueryAddressObjects_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	_, err := ab.QueryAddressObjects(context.Background(),
		"/dav/contacts/a_"+uuid.New().String()+"/addressbooks/work/",
		&wcarddav.AddressBookQuery{},
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_QueryAddressObjects_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentQueryFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.QueryAddressObjects(ctx,
		"/dav/contacts/a_"+acc.String()+"/addressbooks/work/",
		&wcarddav.AddressBookQuery{},
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_QueryAddressObjects_Upstream4xxSurfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentQueryFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	// 403 on the agent must surface as a DAV error (not 200 with empty
	// list or a generic 502).
	fake.queryError = dav.NewHTTPError(http.StatusForbidden, errors.New("dav/fake: forbidden"))

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	_, err := ab.QueryAddressObjects(ctx, panelPath, &wcarddav.AddressBookQuery{})
	if err == nil {
		t.Fatal("expected upstream 403 to surface")
	}
	if code, ok := extractHTTPStatus(err); !ok || code != http.StatusForbidden {
		t.Fatalf("err = %v want HTTP 403", err)
	}
	msg := err.Error()
	if strings.Contains(msg, "hunter2") || strings.Contains(msg, "/dav/contacts/"+mailbox) {
		t.Fatalf("err = %v leaked secrets", err)
	}
}

func TestAgentBackend_QueryAddressObjects_RedactsUpstreamErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" with hunter2 at "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/contacts", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err = ab.QueryAddressObjects(ctx,
		"/dav/contacts/a_"+acc.String()+"/addressbooks/work/",
		&wcarddav.AddressBookQuery{},
	)
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/contacts/" + mailbox} {
		if strings.Contains(msg, secret) {
			t.Fatalf("error leaked %q in %q", secret, msg)
		}
	}
}
