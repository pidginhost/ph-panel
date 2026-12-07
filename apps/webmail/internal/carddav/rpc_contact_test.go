package carddav

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/emersion/go-vcard"
	dav "github.com/emersion/go-webdav"
	wcarddav "github.com/emersion/go-webdav/carddav"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeContactBackend struct {
	objs    []wcarddav.AddressObject
	listErr error
	getObj  *wcarddav.AddressObject
	getErr  error
	putErr  error
	putOpts []*wcarddav.PutAddressObjectOptions
	putCard []vcard.Card
	deleted []string
}

func (f *fakeContactBackend) panelAddressbookPath(acct uuid.UUID, slug string) string {
	return "/dav/contacts/a_" + acct.String() + "/addressbooks/" + slug
}

func (f *fakeContactBackend) panelResourcePath(acct uuid.UUID, slug, resource string) string {
	return f.panelAddressbookPath(acct, slug) + "/" + resource
}

func (f *fakeContactBackend) ListAddressObjects(_ context.Context, _ string, _ *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.objs, nil
}

func (f *fakeContactBackend) GetAddressObject(_ context.Context, _ string, _ *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error) {
	return f.getObj, f.getErr
}

func (f *fakeContactBackend) PutAddressObject(_ context.Context, _ string, card vcard.Card, opts *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error) {
	if f.putErr != nil {
		return nil, f.putErr
	}
	f.putOpts = append(f.putOpts, opts)
	f.putCard = append(f.putCard, card)
	return &wcarddav.AddressObject{ETag: `"new"`}, nil
}

func (f *fakeContactBackend) DeleteAddressObject(_ context.Context, urlPath string) error {
	f.deleted = append(f.deleted, urlPath)
	return nil
}

type revealerFunc func(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error

func (f revealerFunc) WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
	return f(ctx, id, fn)
}

func contactSession() session.Session {
	return session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "owner@example.net"}
}

func revealWith(s session.Session, pw string) sessionPasswordRevealer {
	return revealerFunc(func(_ context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error {
		if id != s.ID {
			return session.ErrNotFound
		}
		return fn(s, []byte(pw))
	})
}

func staticGetter(s session.Session) SessionGetter {
	return func(context.Context) (session.Session, bool) { return s, true }
}

func cardOf(uid, fn string, emails ...string) vcard.Card {
	c := vcard.Card{}
	c.SetValue(vcard.FieldVersion, "4.0")
	c.SetValue(vcard.FieldUID, uid)
	c.SetValue(vcard.FieldFormattedName, fn)
	for _, e := range emails {
		c.AddValue(vcard.FieldEmail, e)
	}
	return c
}

func TestContactGetMapsCardsAndBridgesAuth(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{}
	be.objs = []wcarddav.AddressObject{
		{Path: "/dav/contacts/a_x/addressbooks/contacts/c1.vcf", ETag: `"v1"`, Card: cardOf("c1", "Alice", "alice@example.org")},
	}
	// verify auth bridged: ListAddressObjects runs with caldav account+cred.
	bridgeChecked := false
	getSess := staticGetter(s)
	wrapped := &authCheckBackend{inner: be, t: t, owner: "owner@example.net", acct: s.EmailAccountID, checked: &bridgeChecked}

	h := ContactGet(wrapped, revealWith(s, "pw"), getSess)
	res, err := h(context.Background(), nil)
	if err != nil {
		t.Fatalf("ContactGet: %v", err)
	}
	out := res.(ContactGetOut)
	if len(out.List) != 1 {
		t.Fatalf("want 1 contact, got %d", len(out.List))
	}
	c := out.List[0]
	if c.ID != "c1" || c.FullName != "Alice" || c.ETag != `"v1"` {
		t.Errorf("bad mapping: %+v", c)
	}
	if len(c.Emails) != 1 || c.Emails[0] != "alice@example.org" {
		t.Errorf("emails wrong: %+v", c.Emails)
	}
	if !bridgeChecked {
		t.Error("auth context was not asserted")
	}
}

// authCheckBackend wraps the fake and asserts the bridged ctx on list.
type authCheckBackend struct {
	inner    contactBackend
	t        *testing.T
	owner    string
	acct     uuid.UUID
	checked  *bool
	captured *context.Context
}

func (a *authCheckBackend) panelAddressbookPath(acct uuid.UUID, slug string) string {
	return a.inner.panelAddressbookPath(acct, slug)
}
func (a *authCheckBackend) panelResourcePath(acct uuid.UUID, slug, resource string) string {
	return a.inner.panelResourcePath(acct, slug, resource)
}
func (a *authCheckBackend) ListAddressObjects(ctx context.Context, p string, r *wcarddav.AddressDataRequest) ([]wcarddav.AddressObject, error) {
	if a.captured != nil {
		*a.captured = ctx
	}
	gotAcct, gotOwner, ok := caldav.AccountFromContext(ctx)
	if !ok || gotAcct != a.acct || gotOwner != a.owner {
		a.t.Errorf("account not bridged: %v %q ok=%v", gotAcct, gotOwner, ok)
	}
	if pw, ok := caldav.CredentialFromContext(ctx); !ok || string(pw) != "pw" {
		a.t.Errorf("credential not bridged: %q ok=%v", pw, ok)
	}
	*a.checked = true
	return a.inner.ListAddressObjects(ctx, p, r)
}
func (a *authCheckBackend) GetAddressObject(ctx context.Context, p string, r *wcarddav.AddressDataRequest) (*wcarddav.AddressObject, error) {
	return a.inner.GetAddressObject(ctx, p, r)
}
func (a *authCheckBackend) PutAddressObject(ctx context.Context, p string, c vcard.Card, o *wcarddav.PutAddressObjectOptions) (*wcarddav.AddressObject, error) {
	return a.inner.PutAddressObject(ctx, p, c, o)
}
func (a *authCheckBackend) DeleteAddressObject(ctx context.Context, p string) error {
	return a.inner.DeleteAddressObject(ctx, p)
}

func TestContactGetClearsCredentialContextAfterList(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{}
	var captured context.Context
	bridgeChecked := false
	wrapped := &authCheckBackend{
		inner:    be,
		t:        t,
		owner:    "owner@example.net",
		acct:     s.EmailAccountID,
		checked:  &bridgeChecked,
		captured: &captured,
	}

	h := ContactGet(wrapped, revealWith(s, "pw"), staticGetter(s))
	if _, err := h(context.Background(), nil); err != nil {
		t.Fatalf("ContactGet: %v", err)
	}
	if captured == nil {
		t.Fatal("list did not capture context")
	}
	if pw, ok := caldav.CredentialFromContext(captured); ok {
		t.Fatalf("credential still active after list returned: %q", pw)
	}
}

func TestContactGetMissingDefaultAddressbookReturnsEmptyList(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{
		listErr: dav.NewHTTPError(http.StatusNotFound, errors.New("addressbook not found")),
	}
	h := ContactGet(be, revealWith(s, "pw"), staticGetter(s))
	res, err := h(context.Background(), nil)
	if err != nil {
		t.Fatalf("ContactGet missing addressbook: %v", err)
	}
	out := res.(ContactGetOut)
	if len(out.List) != 0 {
		t.Fatalf("want empty list, got %+v", out.List)
	}
}

func TestContactSetCreate(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"create":{"tmp1":{"full_name":"Bob","emails":["bob@x.io"],"phones":["+123"]}}}`
	res, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("ContactSet create: %v", err)
	}
	out := res.(ContactSetOut)
	created, ok := out.Created["tmp1"].(map[string]string)
	if !ok || created["id"] == "" || created["etag"] != `"new"` {
		t.Fatalf("create result wrong: %+v", out)
	}
	if len(be.putOpts) != 1 || !be.putOpts[0].IfNoneMatch.IsSet() {
		t.Errorf("create must use If-None-Match: %+v", be.putOpts)
	}
	card := be.putCard[0]
	if card.PreferredValue(vcard.FieldFormattedName) != "Bob" {
		t.Errorf("FN not set: %v", card)
	}
	if got := card.Values(vcard.FieldEmail); len(got) != 1 || got[0] != "bob@x.io" {
		t.Errorf("email not set: %v", got)
	}
}

func TestContactSetCreateWithoutFullNameSetsRequiredVCardFields(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"create":{"tmp1":{"emails":["fallback@example.org"]}}}`
	res, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("ContactSet create: %v", err)
	}
	created := res.(ContactSetOut).Created["tmp1"].(map[string]string)
	card := be.putCard[0]
	if card.Value(vcard.FieldVersion) != "4.0" {
		t.Fatalf("VERSION not set: %q", card.Value(vcard.FieldVersion))
	}
	if card.Value(vcard.FieldUID) != created["id"] {
		t.Fatalf("UID = %q, want created id %q", card.Value(vcard.FieldUID), created["id"])
	}
	if got := card.PreferredValue(vcard.FieldFormattedName); got != "fallback@example.org" {
		t.Fatalf("FN = %q, want email fallback", got)
	}
	if got := card.Value(vcard.FieldName); got != ";fallback@example.org;;;" {
		t.Fatalf("N = %q, want generated email fallback", got)
	}
}

func TestContactSetUpdateReplacesEmails(t *testing.T) {
	s := contactSession()
	existing := cardOf("c1", "Alice", "old@x.io")
	existing.SetValue(vcard.FieldName, "Example;Alice;;;")
	existing.SetValue("PHOTO", "data:image/png;base64,abc")
	be := &fakeContactBackend{
		getObj: &wcarddav.AddressObject{ETag: `"v1"`, Card: existing},
	}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"update":{"c1":{"if_match":"\"v1\"","full_name":"Alice B","emails":["new@x.io","alt@x.io"]}}}`
	res, err := h(context.Background(), json.RawMessage(body))
	if err != nil {
		t.Fatalf("ContactSet update: %v", err)
	}
	if _, ok := res.(ContactSetOut).Updated["c1"]; !ok {
		t.Fatalf("update not recorded: %+v", res)
	}
	if len(be.putOpts) != 1 || string(be.putOpts[0].IfMatch) != `"v1"` {
		t.Errorf("update must send If-Match: %+v", be.putOpts)
	}
	card := be.putCard[0]
	emails := card.Values(vcard.FieldEmail)
	if len(emails) != 2 || emails[0] != "new@x.io" {
		t.Errorf("emails not replaced: %v", emails)
	}
	if card.PreferredValue(vcard.FieldFormattedName) != "Alice B" {
		t.Errorf("FN not updated: %v", card)
	}
	if got := card.Value(vcard.FieldName); got != "Example;Alice;;;" {
		t.Errorf("custom N should be preserved: %q", got)
	}
	if got := card.Value("PHOTO"); got != "data:image/png;base64,abc" {
		t.Errorf("PHOTO should be preserved: %q", got)
	}
}

func TestContactSetUpdateKeepsGeneratedStructuredNameInSync(t *testing.T) {
	s := contactSession()
	existing := cardOf("c1", "Alice", "old@x.io")
	existing.SetValue(vcard.FieldName, ";Alice;;;")
	be := &fakeContactBackend{
		getObj: &wcarddav.AddressObject{ETag: `"v1"`, Card: existing},
	}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	body := `{"update":{"c1":{"if_match":"\"v1\"","full_name":"Alice B"}}}`
	if _, err := h(context.Background(), json.RawMessage(body)); err != nil {
		t.Fatalf("ContactSet update: %v", err)
	}
	if got := be.putCard[0].Value(vcard.FieldName); got != ";Alice B;;;" {
		t.Fatalf("N = %q, want generated name to track FN", got)
	}
}

func TestContactSetUpdateRequiresIfMatch(t *testing.T) {
	s := contactSession()
	existing := cardOf("c1", "Alice", "old@x.io")
	be := &fakeContactBackend{
		getObj: &wcarddav.AddressObject{ETag: `"v1"`, Card: existing},
	}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	res, err := h(context.Background(), json.RawMessage(`{"update":{"c1":{"full_name":"Alice B"}}}`))
	if err != nil {
		t.Fatalf("ContactSet update: %v", err)
	}
	out := res.(ContactSetOut)
	if _, ok := out.NotUpdated["c1"]; !ok {
		t.Fatalf("missing if_match must land in not_updated: %+v", out)
	}
	if len(be.putCard) != 0 {
		t.Fatalf("missing if_match must not write a card")
	}
}

func TestContactSetDestroyAndBadID(t *testing.T) {
	s := contactSession()
	be := &fakeContactBackend{}
	h := ContactSet(be, revealWith(s, "pw"), staticGetter(s))
	res, err := h(context.Background(), json.RawMessage(`{"destroy":["c1","../escape"]}`))
	if err != nil {
		t.Fatalf("ContactSet destroy: %v", err)
	}
	out := res.(ContactSetOut)
	if len(out.Destroyed) != 1 || out.Destroyed[0] != "c1" {
		t.Errorf("only safe id should be destroyed: %+v", out.Destroyed)
	}
	if _, ok := out.NotDestroyed["../escape"]; !ok {
		t.Errorf("path-traversal id must be rejected: %+v", out.NotDestroyed)
	}
	if len(be.deleted) != 1 {
		t.Errorf("delete should run once, got %d", len(be.deleted))
	}
}

func TestContactNoSession(t *testing.T) {
	be := &fakeContactBackend{}
	noSess := SessionGetter(func(context.Context) (session.Session, bool) { return session.Session{}, false })
	h := ContactGet(be, revealWith(session.Session{}, "x"), noSess)
	_, err := h(context.Background(), nil)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != http.StatusUnauthorized {
		t.Fatalf("want 401 problem, got %T %v", err, err)
	}
}

func TestContactIDFromPath(t *testing.T) {
	cases := map[string]string{
		"/dav/contacts/a_x/addressbooks/contacts/c1.vcf":  "c1",
		"/dav/contacts/a_x/addressbooks/contacts/c1.vcf/": "c1",
		"c2.vcf": "c2",
	}
	for in, want := range cases {
		if got := contactIDFromPath(in); got != want {
			t.Errorf("contactIDFromPath(%q)=%q want %q", in, got, want)
		}
	}
}
