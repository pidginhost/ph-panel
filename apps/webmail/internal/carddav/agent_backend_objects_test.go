package carddav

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

	"github.com/emersion/go-vcard"
	dav "github.com/emersion/go-webdav"
	wcarddav "github.com/emersion/go-webdav/carddav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
)

// recordingAgentDAV is a fakeAgentDAV variant that records the
// per-request inputs the object verbs receive so the tests can
// assert path translation, conditional-header forwarding, and body
// shape.
//
// The wcarddav.Handler that wraps it reads If-Match / If-None-Match
// from the request headers into PutAddressObjectOptions, so for PUT
// we capture them straight off opts. DELETE has no opts arg in the
// wcarddav.Backend contract; the fixture captures the raw request
// headers separately via requestCapture below.
type recordingAgentDAV struct {
	mailbox string
	books   []wcarddav.AddressBook
	objects map[string]wcarddav.AddressObject

	mu                      sync.Mutex
	putPath                 string
	putOpts                 wcarddav.PutAddressObjectOptions
	putCard                 vcard.Card
	createBookPath          string
	createBookReq           *wcarddav.AddressBook
	deletePath              string
	deleteBookPath          string
	getObjectPath           string
	putError                error
	createError             error
	deleteError             error
	deleteBookError         error
	getObjectError          error
	putReturn               *wcarddav.AddressObject
	getObjectReturn         *wcarddav.AddressObject
	objectIfMatchConflict   bool // PUT returns 412 on If-Match
	noneMatchWildcardExists bool // PUT returns 412 when client sent If-None-Match:* but the row exists
}

func newRecordingAgentDAV(mailbox string) *recordingAgentDAV {
	return &recordingAgentDAV{mailbox: mailbox, objects: map[string]wcarddav.AddressObject{}}
}

func (f *recordingAgentDAV) CurrentUserPrincipal(_ context.Context) (string, error) {
	return "/dav/principals/" + f.mailbox + "/", nil
}

func (f *recordingAgentDAV) AddressBookHomeSetPath(_ context.Context) (string, error) {
	return "/dav/contacts/" + f.mailbox + "/", nil
}

func (f *recordingAgentDAV) ListAddressBooks(_ context.Context) ([]wcarddav.AddressBook, error) {
	out := make([]wcarddav.AddressBook, len(f.books))
	copy(out, f.books)
	return out, nil
}

func (f *recordingAgentDAV) GetAddressBook(_ context.Context, urlPath string) (*wcarddav.AddressBook, error) {
	for i := range f.books {
		if f.books[i].Path == urlPath {
			b := f.books[i]
			return &b, nil
		}
	}
	return nil, dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: not found"))
}

func (f *recordingAgentDAV) CreateAddressBook(_ context.Context, ab *wcarddav.AddressBook) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createBookPath = ab.Path
	copy := *ab
	f.createBookReq = &copy
	if f.createError != nil {
		return f.createError
	}
	return nil
}

func (f *recordingAgentDAV) DeleteAddressBook(_ context.Context, urlPath string) error {
	f.mu.Lock()
	f.deleteBookPath = urlPath
	err := f.deleteBookError
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return nil
}

func (f *recordingAgentDAV) GetAddressObject(_ context.Context, urlPath string, _ *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error) {
	f.mu.Lock()
	f.getObjectPath = urlPath
	out := f.getObjectReturn
	err := f.getObjectError
	f.mu.Unlock()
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
	if obj, ok := f.objects[urlPath]; ok {
		clone := obj
		clone.Path = urlPath
		return &clone, nil
	}
	return nil, dav.NewHTTPError(http.StatusNotFound, errors.New("dav/fake: object not found"))
}

func (f *recordingAgentDAV) ListAddressObjects(_ context.Context, _ string, _ *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *recordingAgentDAV) QueryAddressObjects(_ context.Context, _ string, _ *wcarddav.AddressBookQuery) ([]wcarddav.AddressObject, error) {
	return nil, dav.NewHTTPError(http.StatusNotImplemented, errors.New("dav/fake: not impl"))
}

func (f *recordingAgentDAV) PutAddressObject(_ context.Context, urlPath string, card vcard.Card, opts *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error) {
	f.mu.Lock()
	f.putPath = urlPath
	if opts != nil {
		f.putOpts = *opts
	} else {
		f.putOpts = wcarddav.PutAddressObjectOptions{}
	}
	f.putCard = card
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
	return &wcarddav.AddressObject{Path: urlPath, ETag: uuid.NewString(), ModTime: time.Now().UTC()}, nil
}

func (f *recordingAgentDAV) DeleteAddressObject(_ context.Context, urlPath string) error {
	f.mu.Lock()
	f.deletePath = urlPath
	err := f.deleteError
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return nil
}

var _ wcarddav.Backend = (*recordingAgentDAV)(nil)

// requestCapture stores the headers of every inbound HTTP request so
// the tests can assert the raw If-Match / If-None-Match wire values
// that the wcarddav.Handler doesn't surface through
// DeleteAddressObject.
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
// wcarddav.Handler hosted on httptest.Server and returns an
// AgentBackend pointed at it. Mirrors newAgentFixture but exposes
// the recording fake and request capture so the object-verb tests
// can assert what the agent actually saw.
func newAgentObjectFixture(t *testing.T, mailbox string) (*agentTestServer, *recordingAgentDAV, *requestCapture, *AgentBackend) {
	t.Helper()
	fake := newRecordingAgentDAV(mailbox)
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

func buildAgentSampleVCard(uid, fn string) vcard.Card {
	card := vcard.Card{}
	card.SetValue(vcard.FieldVersion, "4.0")
	card.SetValue(vcard.FieldUID, uid)
	card.SetValue(vcard.FieldFormattedName, fn)
	return card
}

// ----- panelResourcePath / parsePanelResourcePath -----

func TestAgentBackend_PanelResourcePath_Shape(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	acc := uuid.New()
	got := ab.panelResourcePath(acc, "contacts", "alice.vcf")
	want := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentBackend_ParsePanelResourcePath_Accepts(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	acc := uuid.New()
	gotAcc, slug, name, err := ab.parsePanelResourcePath("/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotAcc != acc || slug != "contacts" || name != "alice.vcf" {
		t.Fatalf("got acc=%s slug=%q name=%q", gotAcc, slug, name)
	}
}

func TestAgentBackend_ParsePanelResourcePath_Rejects(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	acc := uuid.New()
	cases := []string{
		"",
		"a_" + acc.String() + "/addressbooks/contacts/alice.vcf",
		"/wrong/prefix/a_" + acc.String() + "/addressbooks/contacts/alice.vcf",
		"/dav/contacts/b_uuid/addressbooks/contacts/alice.vcf",
		"/dav/contacts/a_not-a-uuid/addressbooks/contacts/alice.vcf",
		"/dav/contacts/a_" + acc.String() + "/not-addressbooks/contacts/alice.vcf",
		"/dav/contacts/a_" + acc.String() + "/addressbooks/Bad-Slug/alice.vcf",
		"/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.txt", // bad extension
		"/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/",          // collection, not resource
		"/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/x/y.vcf",   // nested
	}
	for _, c := range cases {
		if _, _, _, err := ab.parsePanelResourcePath(c); err == nil {
			t.Fatalf("expected error on %q", c)
		}
	}
}

// ----- CreateAddressBook -----

func TestAgentBackend_CreateAddressBook_SendsMKCOLAgainstAgent(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	if err := ab.CreateAddressBook(ctx, &wcarddav.AddressBook{
		Path:        panelPath,
		Name:        "Work",
		Description: "stuff",
	}); err != nil {
		t.Fatalf("CreateAddressBook: %v", err)
	}

	method, path, header, body := capture.snapshot()
	if method != "MKCOL" {
		t.Fatalf("method = %q want MKCOL", method)
	}
	wantPath := "/dav/contacts/" + mailbox + "/work/"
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
		t.Fatal("MKCOL body was empty; expected mkcol XML with addressbook resourcetype")
	}
	// The wcarddav.Handler's mkcolReq parser requires both the
	// DAV:collection and CARDDAV:addressbook resource types and the
	// displayname; if any of them are missing the recorded
	// createBookReq stays nil because the handler errors before
	// calling Backend.CreateAddressBook.
	if fake.createBookReq == nil {
		t.Fatal("agent fake did not see CreateAddressBook; body must include collection + addressbook resource types")
	}
	wantAgentPath := "/dav/contacts/" + mailbox + "/work/"
	if fake.createBookPath != wantAgentPath {
		t.Fatalf("agent saw path %q want %q", fake.createBookPath, wantAgentPath)
	}
	if fake.createBookReq.Name != "Work" {
		t.Fatalf("agent saw display name %q want Work", fake.createBookReq.Name)
	}
}

func TestAgentBackend_CreateAddressBook_EscapesReservedMailboxChars(t *testing.T) {
	mailbox := "alice%tag@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	if err := ab.CreateAddressBook(ctx, &wcarddav.AddressBook{
		Path: panelPath,
		Name: "Work",
	}); err != nil {
		t.Fatalf("CreateAddressBook: %v", err)
	}

	_, gotPath, _, _ := capture.snapshot()
	wantPath := "/dav/contacts/" + mailbox + "/work/"
	if gotPath != wantPath {
		t.Fatalf("agent path = %q want %q", gotPath, wantPath)
	}
	if fake.createBookReq == nil {
		t.Fatal("agent fake did not see CreateAddressBook")
	}
}

func TestAgentBackend_CreateAddressBook_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	err := ab.CreateAddressBook(ctx, &wcarddav.AddressBook{
		Path: "/dav/contacts/a_" + otherAcc.String() + "/addressbooks/work/",
	})
	if err == nil {
		t.Fatal("expected cross-account 404")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.createBookReq != nil {
		t.Fatal("agent must not be called on a cross-account MKCOL")
	}
}

func TestAgentBackend_CreateAddressBook_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	err := ab.CreateAddressBook(context.Background(), &wcarddav.AddressBook{
		Path: "/dav/contacts/a_" + uuid.New().String() + "/addressbooks/work/",
	})
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_CreateAddressBook_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	err := ab.CreateAddressBook(ctx, &wcarddav.AddressBook{
		Path: "/dav/contacts/a_" + acc.String() + "/addressbooks/work/",
	})
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_CreateAddressBook_RedactsOutboundErrors(t *testing.T) {
	mailbox := "alice-secret@example.org"
	srv := newAgentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "agent saw "+mailbox+" at "+r.URL.Path+" with hunter2", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ab, err := NewAgentBackend(srv.URL, "/dav/contacts", WithAgentHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	err = ab.CreateAddressBook(ctx, &wcarddav.AddressBook{
		Path: "/dav/contacts/a_" + acc.String() + "/addressbooks/work/",
		Name: "Work",
	})
	if err == nil {
		t.Fatal("expected upstream error")
	}
	msg := err.Error()
	for _, secret := range []string{mailbox, "alice-secret", "hunter2", "/dav/contacts/" + mailbox} {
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

// ----- DeleteAddressBook -----

func TestAgentBackend_DeleteAddressBook_ForwardsAuthAndPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/work/"
	if err := ab.DeleteAddressBook(ctx, panelPath); err != nil {
		t.Fatalf("DeleteAddressBook: %v", err)
	}
	method, path, header, _ := capture.snapshot()
	if method != http.MethodDelete {
		t.Fatalf("method = %q want DELETE", method)
	}
	wantAgentPath := "/dav/contacts/" + mailbox + "/work/"
	if path != wantAgentPath {
		t.Fatalf("path = %q want %q", path, wantAgentPath)
	}
	if header.Get("Authorization") == "" {
		t.Fatal("Authorization missing")
	}
	if fake.deleteBookPath != wantAgentPath {
		t.Fatalf("fake saw %q want %q", fake.deleteBookPath, wantAgentPath)
	}
}

func TestAgentBackend_DeleteAddressBook_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	err := ab.DeleteAddressBook(ctx, "/dav/contacts/a_"+otherAcc.String()+"/addressbooks/work/")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.deleteBookPath != "" {
		t.Fatal("agent must not be called on cross-account DELETE")
	}
}

func TestAgentBackend_DeleteAddressBook_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	err := ab.DeleteAddressBook(context.Background(), "/dav/contacts/a_"+uuid.New().String()+"/addressbooks/work/")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteAddressBook_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	err := ab.DeleteAddressBook(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/work/")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteAddressBook_MalformedPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	err := ab.DeleteAddressBook(ctx, "/wrong/prefix/work/")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.deleteBookPath != "" {
		t.Fatal("agent must not be called on malformed path")
	}
}

func TestAgentBackend_DeleteAddressBook_RedactsUpstreamErrors(t *testing.T) {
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

	err = ab.DeleteAddressBook(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/work/")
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

// ----- GetAddressObject -----

func TestAgentBackend_GetAddressObject_TranslatesPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	agentObjectPath := "/dav/contacts/" + mailbox + "/contacts/alice.vcf"
	storedETag := uuid.NewString()
	fake.objects[agentObjectPath] = wcarddav.AddressObject{
		Card:    buildAgentSampleVCard("uid-1", "Alice"),
		ETag:    storedETag,
		ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	got, err := ab.GetAddressObject(ctx, panelPath, nil)
	if err != nil {
		t.Fatalf("GetAddressObject: %v", err)
	}
	if got == nil {
		t.Fatal("expected AddressObject, got nil")
	}
	if got.Path != panelPath {
		t.Fatalf("returned path = %q want %q (must be rewritten to panel format)", got.Path, panelPath)
	}
	if got.ETag != storedETag {
		t.Fatalf("etag = %q want %q", got.ETag, storedETag)
	}
	if got.Card == nil {
		t.Fatal("card is nil")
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

func TestAgentBackend_GetAddressObject_AppliesAddressDataRequest(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	agentObjectPath := "/dav/contacts/" + mailbox + "/contacts/alice.vcf"
	card := buildAgentSampleVCard("uid-1", "Alice")
	card.SetValue(vcard.FieldEmail, "alice@example.org")
	card.SetValue(vcard.FieldTelephone, "+15550100")
	fake.objects[agentObjectPath] = wcarddav.AddressObject{Card: card}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	got, err := ab.GetAddressObject(ctx, panelPath, &wcarddav.AddressDataRequest{
		Props: []string{vcard.FieldEmail},
	})
	if err != nil {
		t.Fatalf("GetAddressObject: %v", err)
	}
	if _, ok := got.Card[vcard.FieldVersion]; !ok {
		t.Fatalf("projected card missing VERSION: %#v", got.Card)
	}
	if _, ok := got.Card[vcard.FieldEmail]; !ok {
		t.Fatalf("projected card missing EMAIL: %#v", got.Card)
	}
	for _, field := range []string{vcard.FieldFormattedName, vcard.FieldUID, vcard.FieldTelephone} {
		if _, ok := got.Card[field]; ok {
			t.Fatalf("projected card unexpectedly kept %s: %#v", field, got.Card)
		}
	}
}

func TestAgentBackend_GetAddressObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.GetAddressObject(ctx, "/dav/contacts/a_"+otherAcc.String()+"/addressbooks/contacts/alice.vcf", nil)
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

func TestAgentBackend_GetAddressObject_MalformedPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.GetAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/bad.txt", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.getObjectPath != "" {
		t.Fatal("agent must not be called for a malformed resource name")
	}
}

func TestAgentBackend_GetAddressObject_MissingUpstreamObjectReturns404(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	_, err := ab.GetAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/missing.vcf", nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
}

func TestAgentBackend_GetAddressObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	_, err := ab.GetAddressObject(context.Background(), "/dav/contacts/a_"+uuid.New().String()+"/addressbooks/contacts/alice.vcf", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_GetAddressObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.GetAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf", nil)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_GetAddressObject_RedactsUpstreamErrors(t *testing.T) {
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

	_, err = ab.GetAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf", nil)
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

func TestAgentBackend_GetAddressObject_PreservesUnmappedAgent4xx(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	fake.getObjectError = dav.NewHTTPError(http.StatusLocked, errors.New("dav/fake: locked secret"))

	_, err := ab.GetAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf", nil)
	if err == nil {
		t.Fatal("expected upstream 423 to surface")
	}
	if code, ok := extractHTTPStatus(err); !ok || code != http.StatusLocked {
		t.Fatalf("err = %v want HTTP 423", err)
	}
	if strings.Contains(err.Error(), "locked secret") {
		t.Fatalf("err = %v leaked upstream body", err)
	}
}

// ----- PutAddressObject -----

func TestAgentBackend_PutAddressObject_ForwardsBodyAndAuth(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	wantETag := uuid.NewString()
	fake.putReturn = &wcarddav.AddressObject{
		ETag:    wantETag,
		ModTime: time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC),
	}

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	got, err := ab.PutAddressObject(ctx, panelPath, buildAgentSampleVCard("uid-1", "Alice"), nil)
	if err != nil {
		t.Fatalf("PutAddressObject: %v", err)
	}
	if got == nil {
		t.Fatal("expected AddressObject, got nil")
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
	wantAgentPath := "/dav/contacts/" + mailbox + "/contacts/alice.vcf"
	if path != wantAgentPath {
		t.Fatalf("agent path = %q want %q", path, wantAgentPath)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(mailbox+":hunter2"))
	if header.Get("Authorization") != wantAuth {
		t.Fatalf("Authorization = %q want %q", header.Get("Authorization"), wantAuth)
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, vcard.MIMEType) {
		t.Fatalf("Content-Type = %q want text/vcard", ct)
	}
	if !bytes.Contains(body, []byte("UID:uid-1")) {
		t.Fatalf("body did not contain serialised UID; body=%q", body)
	}
	if fake.putPath != wantAgentPath {
		t.Fatalf("fake saw put path %q want %q", fake.putPath, wantAgentPath)
	}
}

func TestAgentBackend_PutAddressObject_ForwardsIfMatch(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	etag := uuid.NewString()
	opts := &wcarddav.PutAddressObjectOptions{
		IfMatch: dav.ConditionalMatch("\"" + etag + "\""),
	}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	_, err := ab.PutAddressObject(ctx, panelPath, buildAgentSampleVCard("uid-1", "Alice"), opts)
	if err != nil {
		t.Fatalf("PutAddressObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-Match"); got != "\""+etag+"\"" {
		t.Fatalf("If-Match header = %q want quoted etag", got)
	}
	if !fake.putOpts.IfMatch.IsSet() {
		t.Fatal("fake never saw If-Match in opts")
	}
}

func TestAgentBackend_PutAddressObject_ForwardsIfNoneMatchWildcard(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	opts := &wcarddav.PutAddressObjectOptions{
		IfNoneMatch: dav.ConditionalMatch("*"),
	}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	_, err := ab.PutAddressObject(ctx, panelPath, buildAgentSampleVCard("uid-1", "Alice"), opts)
	if err != nil {
		t.Fatalf("PutAddressObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-None-Match"); got != "*" {
		t.Fatalf("If-None-Match header = %q want *", got)
	}
	if !fake.putOpts.IfNoneMatch.IsWildcard() {
		t.Fatal("fake never saw If-None-Match wildcard")
	}
}

func TestAgentBackend_PutAddressObject_IfMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.objectIfMatchConflict = true

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	opts := &wcarddav.PutAddressObjectOptions{IfMatch: dav.ConditionalMatch("\"" + etag + "\"")}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"

	_, err := ab.PutAddressObject(ctx, panelPath, buildAgentSampleVCard("uid-1", "Alice"), opts)
	if err == nil {
		t.Fatal("expected 412 from If-Match conflict")
	}
	if !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_PutAddressObject_IfNoneMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.noneMatchWildcardExists = true

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	opts := &wcarddav.PutAddressObjectOptions{IfNoneMatch: dav.ConditionalMatch("*")}
	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"

	_, err := ab.PutAddressObject(ctx, panelPath, buildAgentSampleVCard("uid-1", "Alice"), opts)
	if err == nil {
		t.Fatal("expected 412 from If-None-Match:* conflict")
	}
	if !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_PutAddressObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	_, err := ab.PutAddressObject(ctx, "/dav/contacts/a_"+otherAcc.String()+"/addressbooks/contacts/alice.vcf", buildAgentSampleVCard("uid-1", "Alice"), nil)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.putPath != "" {
		t.Fatal("agent must not be called on cross-account PUT")
	}
}

func TestAgentBackend_PutAddressObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	_, err := ab.PutAddressObject(context.Background(),
		"/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf",
		buildAgentSampleVCard("uid-1", "Alice"), nil,
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_PutAddressObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	_, err := ab.PutAddressObject(ctx,
		"/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf",
		buildAgentSampleVCard("uid-1", "Alice"), nil,
	)
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_PutAddressObject_NilCardBadRequest(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, _, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	_, err := ab.PutAddressObject(ctx,
		"/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf",
		nil, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("err = %v want 400", err)
	}
}

func TestAgentBackend_PutAddressObject_RedactsUpstreamErrors(t *testing.T) {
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

	_, err = ab.PutAddressObject(ctx,
		"/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf",
		buildAgentSampleVCard("uid-1", "Alice"), nil,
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

// ----- DeleteAddressObject -----

func TestAgentBackend_DeleteAddressObject_ForwardsAuthAndPath(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	if err := ab.DeleteAddressObject(ctx, panelPath); err != nil {
		t.Fatalf("DeleteAddressObject: %v", err)
	}
	method, path, header, _ := capture.snapshot()
	if method != http.MethodDelete {
		t.Fatalf("method = %q want DELETE", method)
	}
	wantAgentPath := "/dav/contacts/" + mailbox + "/contacts/alice.vcf"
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

func TestAgentBackend_DeleteAddressObject_ForwardsIfMatchFromContext(t *testing.T) {
	mailbox := "alice@example.org"
	_, _, capture, ab := newAgentObjectFixture(t, mailbox)
	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	ctx = contextWithDAVConditionals(ctx, dav.ConditionalMatch("\""+etag+"\""), "")

	panelPath := "/dav/contacts/a_" + acc.String() + "/addressbooks/contacts/alice.vcf"
	if err := ab.DeleteAddressObject(ctx, panelPath); err != nil {
		t.Fatalf("DeleteAddressObject: %v", err)
	}
	_, _, header, _ := capture.snapshot()
	if got := header.Get("If-Match"); got != "\""+etag+"\"" {
		t.Fatalf("If-Match header on wire = %q want quoted etag", got)
	}
}

func TestAgentBackend_DeleteAddressObject_IfMatch412Surfaces(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	fake.deleteError = dav.NewHTTPError(http.StatusPreconditionFailed, errors.New("dav/fake: If-Match precondition failed"))

	acc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, acc, mailbox, "hunter2")
	etag := uuid.NewString()
	ctx = contextWithDAVConditionals(ctx, dav.ConditionalMatch("\""+etag+"\""), "")

	err := ab.DeleteAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf")
	if err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("err = %v want 412", err)
	}
}

func TestAgentBackend_DeleteAddressObject_RejectsCrossAccount(t *testing.T) {
	mailbox := "alice@example.org"
	_, fake, _, ab := newAgentObjectFixture(t, mailbox)
	myAcc := uuid.New()
	otherAcc := uuid.New()
	ctx := ctxWithAccountAndPassword(t, myAcc, mailbox, "hunter2")

	err := ab.DeleteAddressObject(ctx, "/dav/contacts/a_"+otherAcc.String()+"/addressbooks/contacts/alice.vcf")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v want 404", err)
	}
	if fake.deletePath != "" {
		t.Fatal("agent must not be called on cross-account DELETE")
	}
}

func TestAgentBackend_DeleteAddressObject_NoAuth(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	err := ab.DeleteAddressObject(context.Background(), "/dav/contacts/a_"+uuid.New().String()+"/addressbooks/contacts/alice.vcf")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteAddressObject_NoCredential(t *testing.T) {
	_, _, _, ab := newAgentObjectFixture(t, "alice@example.org")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	err := ab.DeleteAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf")
	if !errors.Is(err, errAuthMissing) {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_DeleteAddressObject_RedactsUpstreamErrors(t *testing.T) {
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

	err = ab.DeleteAddressObject(ctx, "/dav/contacts/a_"+acc.String()+"/addressbooks/contacts/alice.vcf")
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
