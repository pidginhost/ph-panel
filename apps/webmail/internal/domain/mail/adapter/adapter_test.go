package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	maildom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// --- fake MailClient --------------------------------------------------------

// fakeMailClient is the in-memory MailClientI used by every unit test
// in this file. It records calls so individual cases can assert the
// expected IMAP wire shape (folder selected, UID requested, flag
// flipped) without spinning up Dovecot.
type fakeMailClient struct {
	mu sync.Mutex

	folders         []mailclient.Folder
	messagesByName  map[string][]mailclient.MessageSummary
	headersByName   map[string][]mailclient.ThreadingHeader
	messageByUID    map[uint32]*mailclient.Message
	attachmentByUID map[uint32]fakeAttachment

	uidValidityByName map[string]uint32
	currentFolder     string
	currentUV         uint32

	specialSent, specialTrash, specialDrafts, specialJunk string

	delim          rune
	createdFolders []string
	renamedFolders [][2]string
	deletedFolders []string
	folderOpErr    error

	listFoldersErr    error
	listMessagesErr   map[string]error
	fetchErr          error
	sendErr           error
	sentCopy          mailclient.SentCopy
	skipSentAppend    bool
	advanceSentOnSend bool
	sentInvocations   []mailclient.SendOptions
	runPostBuildHook  bool
	setFlagCalls      []setFlagCall
	moveCalls         []moveCall
	deleteCalls       []deleteCall
	streamCalls       []streamAttachmentCall

	// criteriaSink is opt-in; tests that want to assert on the
	// SearchCriteria SearchUIDs received should set it to a non-nil
	// slice before exercising the adapter and read the appended
	// values back.
	criteriaSink []*imap.SearchCriteria
}

type fakeAttachment struct {
	part        int
	filename    string
	contentType string
	body        []byte
	err         error
}

type streamAttachmentCall struct {
	folder      string
	uidvalidity uint32
	uid         uint32
	part        int
}

type setFlagCall struct {
	folder string
	uid    uint32
	flag   string
	on     bool
}

type moveCall struct {
	source string
	uid    uint32
	target string
}

type deleteCall struct {
	folder    string
	uid       uint32
	permanent bool
}

func newFakeMailClient() *fakeMailClient {
	return &fakeMailClient{
		messagesByName:    map[string][]mailclient.MessageSummary{},
		headersByName:     map[string][]mailclient.ThreadingHeader{},
		messageByUID:      map[uint32]*mailclient.Message{},
		attachmentByUID:   map[uint32]fakeAttachment{},
		uidValidityByName: map[string]uint32{},
		listMessagesErr:   map[string]error{},
	}
}

func (f *fakeMailClient) ListFolders(_ context.Context) ([]mailclient.Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listFoldersErr != nil {
		return nil, f.listFoldersErr
	}
	out := make([]mailclient.Folder, len(f.folders))
	copy(out, f.folders)
	return out, nil
}

func (f *fakeMailClient) ListMessages(_ context.Context, folder string, opts mailclient.ListMessagesOptions) ([]mailclient.MessageSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.listMessagesErr[folder]; err != nil {
		return nil, err
	}
	if uv, ok := f.uidValidityByName[folder]; ok {
		f.currentFolder = folder
		f.currentUV = uv
	}
	out := append([]mailclient.MessageSummary(nil), f.messagesByName[folder]...)
	if search := strings.ToLower(strings.TrimSpace(opts.Search)); search != "" {
		filtered := out[:0]
		for _, s := range out {
			if strings.Contains(strings.ToLower(s.Subject), search) ||
				strings.Contains(strings.ToLower(s.From), search) ||
				strings.Contains(strings.ToLower(s.To), search) {
				filtered = append(filtered, s)
			}
		}
		out = filtered
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset >= len(out) {
		return []mailclient.MessageSummary{}, nil
	}
	end := offset + limit
	if end > len(out) {
		end = len(out)
	}
	out = out[offset:end]
	return out, nil
}

// SearchUIDs honors a small subset of imap.SearchCriteria so adapter
// tests can pin "filter applied at SEARCH level, not post-filter"
// without standing up Dovecot. Supports:
//
//   - Header substring match (case-insensitive) for From/To/Cc/Subject
//   - Body substring match against the seeded Message.Body
//   - Text substring match against Subject + From + To + Cc + Body
//   - Since/Before against MessageSummary.Date
//   - Or/Not over the supported criteria subset
//
// Bcc is not implemented because the fake message summary/detail types
// do not retain a delivered Bcc header. Tests that need Bcc should
// assert the SearchCriteria through criteriaSink or use integration
// coverage against Dovecot.
func (f *fakeMailClient) SearchUIDs(_ context.Context, folder string, criteria *imap.SearchCriteria) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if uv, ok := f.uidValidityByName[folder]; ok {
		f.currentFolder = folder
		f.currentUV = uv
	}
	if f.criteriaSink != nil {
		f.criteriaSink = append(f.criteriaSink, criteria)
	}
	out := make([]uint32, 0, len(f.messagesByName[folder]))
	for _, s := range f.messagesByName[folder] {
		if !f.summaryMatchesCriteria(s, criteria) {
			continue
		}
		out = append(out, s.UID)
	}
	return out, nil
}

// summaryMatchesCriteria applies the limited subset of search-criteria
// matching the fake supports. nil or empty criteria match every
// summary.
func (f *fakeMailClient) summaryMatchesCriteria(s mailclient.MessageSummary, criteria *imap.SearchCriteria) bool {
	if criteria == nil {
		return true
	}
	msg := f.messageByUID[s.UID]
	for _, h := range criteria.Header {
		var field string
		switch strings.ToLower(h.Key) {
		case "from":
			field = s.From
		case "to":
			field = s.To
		case "cc":
			if msg != nil {
				field = msg.Cc
			}
		case "bcc":
			return false
		case "subject":
			field = s.Subject
		default:
			return false
		}
		if !strings.Contains(strings.ToLower(field), strings.ToLower(h.Value)) {
			return false
		}
	}
	for _, b := range criteria.Body {
		var field string
		if msg != nil {
			field = msg.Body
		}
		if !strings.Contains(strings.ToLower(field), strings.ToLower(b)) {
			return false
		}
	}
	for _, text := range criteria.Text {
		field := s.Subject + " " + s.From + " " + s.To
		if msg != nil {
			field += " " + msg.Cc + " " + msg.Body
		}
		if !strings.Contains(strings.ToLower(field), strings.ToLower(text)) {
			return false
		}
	}
	if !criteria.Since.IsZero() && s.Date.Before(criteria.Since) {
		return false
	}
	if !criteria.Before.IsZero() && !s.Date.Before(criteria.Before) {
		return false
	}
	for _, n := range criteria.Not {
		if f.summaryMatchesCriteria(s, &n) {
			return false
		}
	}
	for _, pair := range criteria.Or {
		left, right := pair[0], pair[1]
		if !f.summaryMatchesCriteria(s, &left) && !f.summaryMatchesCriteria(s, &right) {
			return false
		}
	}
	return true
}

// FetchSummariesByUIDs returns summaries for the requested UID slice
// in the same order. UIDs without a seeded summary are dropped, which
// matches the production client's behavior when a UID has been
// expunged between SEARCH and FETCH.
func (f *fakeMailClient) FetchSummariesByUIDs(_ context.Context, folder string, uids []uint32) ([]mailclient.MessageSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if uv, ok := f.uidValidityByName[folder]; ok {
		f.currentFolder = folder
		f.currentUV = uv
	}
	byUID := make(map[uint32]mailclient.MessageSummary, len(f.messagesByName[folder]))
	for _, s := range f.messagesByName[folder] {
		byUID[s.UID] = s
	}
	out := make([]mailclient.MessageSummary, 0, len(uids))
	for _, u := range uids {
		if s, ok := byUID[u]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeMailClient) FetchMessage(_ context.Context, folder string, uid uint32, _ bool) (*mailclient.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	if uv, ok := f.uidValidityByName[folder]; ok {
		f.currentFolder = folder
		f.currentUV = uv
	}
	msg, ok := f.messageByUID[uid]
	if !ok {
		return nil, errors.New("uid not found")
	}
	return msg, nil
}

// StreamAttachment mirrors the real client's contract: the UIDVALIDITY
// check comes first, a (uid, part) with no attachment is
// ErrAttachmentNotFound, and fn only runs for a served part.
func (f *fakeMailClient) StreamAttachment(_ context.Context, folder string, uidvalidity, uid uint32, part int, fn func(mailclient.AttachmentMeta, io.Reader) error) error {
	f.mu.Lock()
	f.streamCalls = append(f.streamCalls, streamAttachmentCall{folder: folder, uidvalidity: uidvalidity, uid: uid, part: part})
	if uv, ok := f.uidValidityByName[folder]; ok {
		f.currentFolder = folder
		f.currentUV = uv
	}
	if f.uidValidityByName[folder] != uidvalidity {
		f.mu.Unlock()
		return mailclient.ErrUIDValidityMismatch
	}
	a, ok := f.attachmentByUID[uid]
	f.mu.Unlock()
	if !ok || a.part != part {
		return mailclient.ErrAttachmentNotFound
	}
	if a.err != nil {
		return a.err
	}
	return fn(mailclient.AttachmentMeta{Filename: a.filename, ContentType: a.contentType}, bytes.NewReader(a.body))
}

func (f *fakeMailClient) SetFlag(_ context.Context, folder string, uid uint32, flag string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setFlagCalls = append(f.setFlagCalls, setFlagCall{folder: folder, uid: uid, flag: flag, on: on})
	return nil
}

func (f *fakeMailClient) Move(_ context.Context, folder string, uid uint32, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moveCalls = append(f.moveCalls, moveCall{source: folder, uid: uid, target: target})
	return nil
}

func (f *fakeMailClient) Delete(_ context.Context, folder string, uid uint32, permanent bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, deleteCall{folder: folder, uid: uid, permanent: permanent})
	return nil
}

func (f *fakeMailClient) Send(_ context.Context, opts mailclient.SendOptions) (mailclient.SentCopy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return mailclient.SentCopy{}, f.sendErr
	}
	if f.runPostBuildHook && opts.PostBuildHook != nil {
		if _, err := opts.PostBuildHook([]byte("RAW")); err != nil {
			return mailclient.SentCopy{}, err
		}
	}
	f.sentInvocations = append(f.sentInvocations, opts)
	saved := false
	var appendedUID uint32
	if f.specialSent != "" {
		if !f.skipSentAppend {
			appendedUID = f.appendSentSummaryLocked(opts.Subject)
			saved = true
		}
		if f.advanceSentOnSend {
			f.appendSentSummaryLocked("concurrent")
		}
	}
	if f.sentCopy != (mailclient.SentCopy{}) {
		return f.sentCopy, nil
	}
	if saved {
		return mailclient.SentCopy{
			Saved:       true,
			UID:         appendedUID,
			UIDValidity: f.uidValidityByName[f.specialSent],
		}, nil
	}
	return mailclient.SentCopy{}, nil
}

func (f *fakeMailClient) appendSentSummaryLocked(subject string) uint32 {
	var next uint32 = 1
	for _, s := range f.messagesByName[f.specialSent] {
		if s.UID >= next {
			next = s.UID + 1
		}
	}
	f.messagesByName[f.specialSent] = append([]mailclient.MessageSummary{{
		UID:     next,
		Subject: subject,
	}}, f.messagesByName[f.specialSent]...)
	for i := range f.folders {
		if f.folders[i].Name == f.specialSent {
			f.folders[i].Messages++
			break
		}
	}
	return next
}

func (f *fakeMailClient) FetchHeadersForThreading(_ context.Context, mailbox string, uidFrom, uidTo uint32) ([]mailclient.ThreadingHeader, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if uv, ok := f.uidValidityByName[mailbox]; ok {
		f.currentFolder = mailbox
		f.currentUV = uv
	}
	headers := f.headersByName[mailbox]
	out := make([]mailclient.ThreadingHeader, 0, len(headers))
	for _, h := range headers {
		if h.UID >= uidFrom && h.UID <= uidTo {
			out = append(out, h)
		}
	}
	return out, nil
}

func (f *fakeMailClient) SpecialFolders() (string, string, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.specialSent, f.specialTrash, f.specialDrafts, f.specialJunk
}

func (f *fakeMailClient) CurrentFolder() (string, uint32, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.currentFolder == "" {
		return "", 0, false
	}
	return f.currentFolder, f.currentUV, true
}

func (f *fakeMailClient) HierarchyDelimiter() rune {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delim == 0 {
		return '/'
	}
	return f.delim
}

func (f *fakeMailClient) CreateFolder(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdFolders = append(f.createdFolders, name)
	return f.folderOpErr
}

func (f *fakeMailClient) RenameFolder(_ context.Context, oldName, newName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renamedFolders = append(f.renamedFolders, [2]string{oldName, newName})
	return f.folderOpErr
}

func (f *fakeMailClient) DeleteFolder(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedFolders = append(f.deletedFolders, name)
	return f.folderOpErr
}

// seedInbox is the shared "INBOX with two messages" setup used by
// many tests. Returns the slug for INBOX so the test can call adapter
// methods with the right id.
func (f *fakeMailClient) seedInbox(t *testing.T) string {
	t.Helper()
	f.folders = []mailclient.Folder{
		{Name: "INBOX", SpecialUse: "inbox", Messages: 2, Unseen: 1},
		{Name: "Sent", SpecialUse: "sent", Messages: 5},
	}
	f.uidValidityByName["INBOX"] = 42
	f.uidValidityByName["Sent"] = 7
	f.messagesByName["INBOX"] = []mailclient.MessageSummary{
		{UID: 10, Subject: "hello"},
		{UID: 11, Subject: "world"},
	}
	f.headersByName["INBOX"] = []mailclient.ThreadingHeader{
		{UID: 10, MessageID: "a@x", Subject: "hello", Date: time.Unix(1000, 0)},
		{UID: 11, MessageID: "b@x", InReplyTo: "a@x", References: []string{"a@x"}, Subject: "Re: hello", Date: time.Unix(2000, 0)},
	}
	f.messageByUID[10] = &mailclient.Message{
		UID: 10, MessageID: "a@x", Subject: "hello", From: "u@x", To: "v@x",
		Date: time.Unix(1000, 0).UTC(), Body: "hi", HTML: "<p>hi</p>",
		Flags: []string{`\Seen`},
	}
	// UID 11 is the second mailbox entry; the Phase 2 search path
	// can ask FetchMessage / FetchSummariesByUIDs for either UID, so
	// both have to be reachable. Tests that need attachment data on
	// uid 11 attach it on top of this skeleton.
	f.messageByUID[11] = &mailclient.Message{
		UID: 11, MessageID: "b@x", Subject: "Re: hello", From: "u@x", To: "v@x",
		Date: time.Unix(2000, 0).UTC(), Body: "follow up", HTML: "<p>follow up</p>",
		InReplyTo: "a@x",
	}
	f.specialSent = "Sent"
	return slugFor("INBOX")
}

func seedInboxWithUIDsDescending(t *testing.T, mc *fakeMailClient, count int) string {
	t.Helper()
	inboxSlug := mc.seedInbox(t)
	mc.folders[0].Messages = uint32(count)
	mc.messagesByName["INBOX"] = make([]mailclient.MessageSummary, 0, count)
	mc.headersByName["INBOX"] = make([]mailclient.ThreadingHeader, 0, count)
	for i := count; i >= 1; i-- {
		uid := uint32(i)
		messageID := "msg-" + strconv.FormatUint(uint64(uid), 10) + "@x"
		mc.messagesByName["INBOX"] = append(mc.messagesByName["INBOX"], mailclient.MessageSummary{UID: uid, Subject: "message"})
		mc.headersByName["INBOX"] = append(mc.headersByName["INBOX"], mailclient.ThreadingHeader{
			UID:       uid,
			MessageID: messageID,
			Subject:   "message",
			Date:      time.Unix(int64(uid), 0),
		})
	}
	return inboxSlug
}

// --- helpers ----------------------------------------------------------------

func buildSlugMap(t *testing.T, names ...string) *slugMap {
	t.Helper()
	m := newSlugMap()
	for _, n := range names {
		m.Set(slugFor(n), n)
	}
	return m
}

func TestResolveMailboxNameUsesRegisteredClientMap(t *testing.T) {
	mc := &mailclient.MailClient{}
	slugs := slugMapFor(mc)
	slugs.Set(slugFor("Projects/2026"), "Projects/2026")

	got, ok := ResolveMailboxName(mc, slugFor("Projects/2026"))
	if !ok || got != "Projects/2026" {
		t.Fatalf("ResolveMailboxName = %q, %v, want Projects/2026, true", got, ok)
	}
	if _, ok := ResolveMailboxName(mc, slugFor("Missing")); ok {
		t.Fatal("ResolveMailboxName resolved an unregistered mailbox")
	}
	if _, ok := ResolveMailboxName(nil, slugFor("Projects/2026")); ok {
		t.Fatal("ResolveMailboxName resolved a mailbox without a client")
	}
}

// --- MailboxLister ----------------------------------------------------------

func TestMailboxListerStampsSlugsAndUpdatesMap(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{
		{Name: "INBOX", SpecialUse: "inbox", Messages: 4},
		{Name: "Drafts", SpecialUse: "drafts", Messages: 1, NoSelect: false},
		{Name: "[Gmail]", NoSelect: true},
	}
	slugs := newSlugMap()
	l := newMailboxListerWithClient(mc, slugs)
	got, err := l.ListMailboxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 mailboxes (NoSelect skipped), got %d", len(got))
	}
	wantInboxSlug := slugFor("INBOX")
	if got[0].ID != wantInboxSlug || got[0].Name != "INBOX" || got[0].Role != "inbox" {
		t.Fatalf("inbox row: %+v", got[0])
	}
	if name, ok := slugs.Resolve(wantInboxSlug); !ok || name != "INBOX" {
		t.Fatalf("slug map: name=%q ok=%v", name, ok)
	}
	if slug, ok := slugs.SlugFor("INBOX"); !ok || slug != wantInboxSlug {
		t.Fatalf("slug map reverse: slug=%q ok=%v", slug, ok)
	}
}

// --- Querier ----------------------------------------------------------------

func TestQuerierQueryRendersIDsAgainstSlug(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	out, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{InMailbox: inboxSlug},
		Limit:  50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.IDs) != 2 {
		t.Fatalf("ids=%v", out.IDs)
	}
	want := []string{
		formatEmailID(inboxSlug, 42, 10),
		formatEmailID(inboxSlug, 42, 11),
	}
	for i, id := range out.IDs {
		if id != want[i] {
			t.Fatalf("id[%d]=%q want %q", i, id, want[i])
		}
	}
}

func TestQuerierQueryRejectsNilAccountID(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	_, err := q.Query(context.Background(), uuid.Nil, methods.EmailQueryIn{Filter: methods.Filter{InMailbox: "mbox-anything"}})
	if !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("err=%v want ErrInvalidAccountID", err)
	}
}

func TestQuerierQueryUnknownSlug(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	q := newQuerierWithClient(mc, newSlugMap()) // empty slug map
	_, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{InMailbox: slugFor("INBOX")},
	})
	if !errors.Is(err, ErrUnknownMailbox) {
		t.Fatalf("err=%v want ErrUnknownMailbox", err)
	}
}

func TestQuerierListHeadersForThreadingMapsRows(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	hdrs, err := q.ListHeadersForThreading(context.Background(), uuid.New(), inboxSlug)
	if err != nil {
		t.Fatal(err)
	}
	if len(hdrs) != 2 || hdrs[0].MessageID != "a@x" || hdrs[1].InReplyTo != "a@x" {
		t.Fatalf("headers=%+v", hdrs)
	}
}

func TestQuerierListHeadersForThreadingCoversMailboxOutsideListPage(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := seedInboxWithUIDsDescending(t, mc, 201)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	hdrs, err := q.ListHeadersForThreading(context.Background(), uuid.New(), inboxSlug)
	if err != nil {
		t.Fatal(err)
	}
	if len(hdrs) != 201 {
		t.Fatalf("header count=%d want 201", len(hdrs))
	}
	var foundOldest bool
	for _, h := range hdrs {
		if h.UID == 1 {
			foundOldest = true
			break
		}
	}
	if !foundOldest {
		t.Fatalf("oldest uid outside ListMessages page missing: %+v", hdrs)
	}
}

func TestQuerierMailboxUIDValidity(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	uv, err := q.MailboxUIDValidity(context.Background(), uuid.New(), inboxSlug)
	if err != nil {
		t.Fatal(err)
	}
	if uv != 42 {
		t.Fatalf("uv=%d want 42", uv)
	}
}

func TestQuerierStateTokenDependsOnCount(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	tok1, err := q.StateToken(context.Background(), uuid.New(), inboxSlug)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok1, "state:") {
		t.Fatalf("tok1=%q", tok1)
	}
	// Mutate the mailbox -- new message arrives.
	mc.folders[0].Messages = 3
	tok2, err := q.StateToken(context.Background(), uuid.New(), inboxSlug)
	if err != nil {
		t.Fatal(err)
	}
	if tok1 == tok2 {
		t.Fatalf("state token did not change after count bump: %q", tok1)
	}
}

// One message leaves and another arrives, so the count stays the same. The
// thread cache is keyed by the token and would serve ids that are gone.
func TestStateTokenChangesWhenArrivalReplacesDeletedMessage(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	for name, token := range map[string]func(context.Context, uuid.UUID, string) (string, error){
		"querier": newQuerierWithClient(mc, slugs).StateToken,
		"fetcher": newFetcherWithClient(mc, slugs).StateToken,
	} {
		t.Run(name, func(t *testing.T) {
			mc.folders[0].UIDNext = 12
			before, err := token(context.Background(), uuid.New(), inboxSlug)
			if err != nil {
				t.Fatal(err)
			}
			mc.folders[0].UIDNext = 13
			after, err := token(context.Background(), uuid.New(), inboxSlug)
			if err != nil {
				t.Fatal(err)
			}
			if before == after {
				t.Fatalf("state token did not change after an arrival: %q", before)
			}
		})
	}
}

func TestQuerierQueryAppliesStructuredFiltersBeforePaging(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	mc.messagesByName["INBOX"][0].From = "Alice <alice@example.com>"
	mc.messagesByName["INBOX"][1].From = "Bob <bob@example.com>"
	mc.messageByUID[10].Attachments = []mailclient.Attachment{{PartPath: "1", Filename: "a.pdf"}}
	hasAttachment := true
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	out, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{
			InMailbox:     inboxSlug,
			From:          "alice",
			HasAttachment: &hasAttachment,
		},
		Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.IDs) != 1 || out.IDs[0] != formatEmailID(inboxSlug, 42, 10) {
		t.Fatalf("out=%+v", out)
	}
}

func TestQuerierQueryAppliesRootAttachmentWithOperatorFilter(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	mc.messagesByName["INBOX"][0].From = "Alice <alice@example.com>"
	mc.messagesByName["INBOX"][1].From = "Alice <alice@example.com>"
	mc.messageByUID[10].Attachments = []mailclient.Attachment{{PartPath: "1", Filename: "a.pdf"}}
	hasAttachment := true
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	out, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{
			InMailbox:     inboxSlug,
			HasAttachment: &hasAttachment,
			Operator:      methods.OperatorOR,
			Conditions: []methods.Filter{
				{Subject: "hello"},
				{Subject: "world"},
			},
		},
		Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.IDs) != 1 || out.IDs[0] != formatEmailID(inboxSlug, 42, 10) {
		t.Fatalf("out=%+v", out)
	}
}

func TestQuerierQueryPreservesPhase1TextSearch(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	mc.messagesByName["INBOX"][0].Subject = "Invoice paid"
	mc.messagesByName["INBOX"][0].From = "Alice <alice@example.com>"
	mc.messagesByName["INBOX"][0].To = "billing@example.com"
	mc.messagesByName["INBOX"][1].Subject = "World"
	mc.messagesByName["INBOX"][1].From = "Bob <bob@example.com>"
	mc.messagesByName["INBOX"][1].To = "ops@example.com"
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	out, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{
			InMailbox: inboxSlug,
			Text:      "invoice",
		},
		Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{formatEmailID(inboxSlug, 42, 10)}
	if out.Total != uint32(len(want)) || strings.Join(out.IDs, ",") != strings.Join(want, ",") {
		t.Fatalf("out=%+v want ids=%v total=%d", out, want, len(want))
	}
}

func TestQuerierQueryRejectsTooManyMatchesBeforeAttachmentFetch(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := slugFor("INBOX")
	mc.folders = []mailclient.Folder{{Name: "INBOX", SpecialUse: "inbox", Messages: methods.MaxSearchMatches + 1}}
	mc.uidValidityByName["INBOX"] = 42
	mc.messagesByName["INBOX"] = make([]mailclient.MessageSummary, methods.MaxSearchMatches+1)
	for i := range mc.messagesByName["INBOX"] {
		mc.messagesByName["INBOX"][i] = mailclient.MessageSummary{
			UID:     uint32(i + 1),
			Subject: "invoice",
		}
	}
	mc.fetchErr = errors.New("attachment fetch should not run")
	hasAttachment := true
	slugs := buildSlugMap(t, "INBOX")
	q := newQuerierWithClient(mc, slugs)
	_, err := q.Query(context.Background(), uuid.New(), methods.EmailQueryIn{
		Filter: methods.Filter{
			InMailbox:     inboxSlug,
			Subject:       "invoice",
			HasAttachment: &hasAttachment,
		},
		Limit: 50,
	})
	if !errors.Is(err, ErrTooManySearchMatches) {
		t.Fatalf("err=%v want ErrTooManySearchMatches", err)
	}
}

// --- Fetcher ----------------------------------------------------------------

func TestFetcherFetchMessageMapsBody(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	f := newFetcherWithClient(mc, slugs)
	out, err := f.FetchMessage(context.Background(), uuid.New(), inboxSlug, 10, 42, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["subject"] != "hello" || out["body_text"] != "hi" {
		t.Fatalf("payload=%+v", out)
	}
	if id, _ := out["id"].(string); id != formatEmailID(inboxSlug, 42, 10) {
		t.Fatalf("id=%q", id)
	}
}

func TestFetcherFetchMessageRejectsUIDValidityMismatch(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	f := newFetcherWithClient(mc, slugs)
	_, err := f.FetchMessage(context.Background(), uuid.New(), inboxSlug, 10, 999, nil)
	if !errors.Is(err, ErrUIDValidityMismatch) {
		t.Fatalf("err=%v want ErrUIDValidityMismatch", err)
	}
}

func TestFetcherFetchMessageRespectsPropertyFilter(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	f := newFetcherWithClient(mc, slugs)
	out, err := f.FetchMessage(context.Background(), uuid.New(), inboxSlug, 10, 42, []string{"subject"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out["body_text"]; ok {
		t.Fatalf("body_text leaked into filtered response: %+v", out)
	}
	if _, ok := out["subject"]; !ok {
		t.Fatalf("subject missing from filtered response: %+v", out)
	}
	if _, ok := out["id"]; !ok {
		t.Fatalf("id missing even though it is always included: %+v", out)
	}
}

// --- Flagger ----------------------------------------------------------------

func TestFlaggerSetFlagForwardsValidatedCall(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	fl := newFlaggerWithClient(mc, slugs)
	if err := fl.SetFlag(context.Background(), uuid.New(), inboxSlug, 10, 42, `\Seen`, true); err != nil {
		t.Fatal(err)
	}
	if len(mc.setFlagCalls) != 1 || mc.setFlagCalls[0].folder != "INBOX" || mc.setFlagCalls[0].flag != `\Seen` || !mc.setFlagCalls[0].on {
		t.Fatalf("setFlag calls=%+v", mc.setFlagCalls)
	}
}

func TestFlaggerSetFlagRejectsUIDValidityMismatch(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	fl := newFlaggerWithClient(mc, slugs)
	if err := fl.SetFlag(context.Background(), uuid.New(), inboxSlug, 10, 999, `\Seen`, true); !errors.Is(err, ErrUIDValidityMismatch) {
		t.Fatalf("err=%v want ErrUIDValidityMismatch", err)
	}
	if len(mc.setFlagCalls) != 0 {
		t.Fatalf("setFlag was called despite mismatch: %+v", mc.setFlagCalls)
	}
}

func TestFlaggerMoveResolvesBothSlugs(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	sentSlug := slugFor("Sent")
	slugs := buildSlugMap(t, "INBOX", "Sent")
	fl := newFlaggerWithClient(mc, slugs)
	if err := fl.Move(context.Background(), uuid.New(), inboxSlug, 10, 42, sentSlug); err != nil {
		t.Fatal(err)
	}
	if len(mc.moveCalls) != 1 || mc.moveCalls[0].source != "INBOX" || mc.moveCalls[0].target != "Sent" {
		t.Fatalf("move calls=%+v", mc.moveCalls)
	}
}

func TestFlaggerDeleteForwardsPermanent(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	fl := newFlaggerWithClient(mc, slugs)
	if err := fl.Delete(context.Background(), uuid.New(), inboxSlug, 11, 42, true); err != nil {
		t.Fatal(err)
	}
	if len(mc.deleteCalls) != 1 || !mc.deleteCalls[0].permanent {
		t.Fatalf("delete calls=%+v", mc.deleteCalls)
	}
}

// --- Sender -----------------------------------------------------------------

type fakeIdentityRepo struct {
	row identity.Identity
	err error
}

func (f *fakeIdentityRepo) Get(_ context.Context, _ uuid.UUID, _ uuid.UUID) (identity.Identity, error) {
	return f.row, f.err
}

func TestSenderAppendsSignatureAndDispatches(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{
		ID:            uuid.New(),
		SignatureText: "-- \nAlice",
		SignatureHTML: "<p>Alice</p>",
	}}
	s := newSenderWithClient(mc, slugs, ids)
	sentAt, emailID, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:       []string{"to@x"},
		Subject:  "hi",
		BodyText: "body",
		BodyHTML: "<p>body</p>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sentAt <= 0 {
		t.Fatalf("sentAt=%d", sentAt)
	}
	if emailID != formatEmailID(slugFor("Sent"), 7, 1) {
		t.Fatalf("emailID=%q", emailID)
	}
	if len(mc.sentInvocations) != 1 {
		t.Fatalf("sent=%d", len(mc.sentInvocations))
	}
	if !strings.HasSuffix(mc.sentInvocations[0].Body, "-- \nAlice") {
		t.Fatalf("body did not gain signature: %q", mc.sentInvocations[0].Body)
	}
	if !strings.HasSuffix(mc.sentInvocations[0].HTML, "<p>Alice</p>") {
		t.Fatalf("html did not gain signature: %q", mc.sentInvocations[0].HTML)
	}
}

func TestSenderPassesIdentityHeaders(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	ids := &fakeIdentityRepo{row: identity.Identity{
		ID:          uuid.New(),
		DisplayName: "Alice Example",
		FromEmail:   "alice@example.net",
		ReplyTo:     "team@example.net",
	}}
	s := newSenderWithClient(mc, buildSlugMap(t, "Sent"), ids)
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{To: []string{"to@example.net"}})
	require.NoError(t, err)
	require.Len(t, mc.sentInvocations, 1)
	assert.Equal(t, "Alice Example", mc.sentInvocations[0].FromName)
	assert.Equal(t, "team@example.net", mc.sentInvocations[0].ReplyTo)
}

// When the mail client returns a resolved Sent copy, the sender must use it
// directly rather than trying to infer an id from mailbox state.
func TestSenderUsesResolvedSentCopy(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	mc.sentCopy = mailclient.SentCopy{Saved: true, UID: 99, UIDValidity: 55}
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	_, emailID, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:       []string{"to@x"},
		Subject:  "hi",
		BodyText: "body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if emailID != formatEmailID(slugFor("Sent"), 55, 99) {
		t.Fatalf("emailID=%q, want resolved id (55,99)", emailID)
	}
}

func TestSenderDoesNotAcceptUnsavedSentCopy(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 1}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	mc.messagesByName["Sent"] = []mailclient.MessageSummary{{UID: 10, Subject: "old"}}
	mc.skipSentAppend = true
	mc.advanceSentOnSend = true
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	store := &fakeReceiptRecorder{}
	s.receipts = store
	sentAt, emailID, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:             []string{"to@x"},
		Subject:        "hi",
		BodyText:       "body",
		RequestReceipt: true,
	})
	// The message is delivered: the caller learns that only the copy is missing.
	require.ErrorIs(t, err, methods.ErrSentCopyNotSaved)
	assert.NotZero(t, sentAt)
	assert.Empty(t, emailID)
	assert.Len(t, store.created, 1)
}

// A saved copy without a known UID is still a saved copy.
func TestSenderAcceptsSavedCopyWithoutUID(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 1}}
	mc.specialSent = "Sent"
	mc.sentCopy = mailclient.SentCopy{Saved: true}
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, buildSlugMap(t, "Sent"), ids)
	sentAt, emailID, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{To: []string{"to@x"}})
	require.NoError(t, err)
	assert.NotZero(t, sentAt)
	assert.Empty(t, emailID)
}

func TestSenderLeavesOpenPGPArmorUntouched(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{
		ID:            uuid.New(),
		SignatureText: "-- \nAlice",
		SignatureHTML: "<p>Alice</p>",
	}}
	s := newSenderWithClient(mc, slugs, ids)
	const armor = "-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----"
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:             []string{"to@x"},
		Subject:        "pgp",
		BodyText:       armor,
		BodyHTML:       "",
		SignOpenpgp:    true,
		EncryptOpenpgp: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mc.sentInvocations) != 1 {
		t.Fatalf("sent=%d", len(mc.sentInvocations))
	}
	if mc.sentInvocations[0].Body != armor {
		t.Fatalf("pgp armor was modified: %q", mc.sentInvocations[0].Body)
	}
	if mc.sentInvocations[0].HTML != "" {
		t.Fatalf("pgp send gained html alternative: %q", mc.sentInvocations[0].HTML)
	}
}

type fakeOpenpgpEncryptor struct {
	called     bool
	recipients []string
	raw        []byte
	err        error
}

func (f *fakeOpenpgpEncryptor) EncryptForRecipients(_ context.Context, _ uuid.UUID, recipients []string, raw []byte) ([]byte, error) {
	f.called = true
	f.recipients = recipients
	f.raw = raw
	if f.err != nil {
		return nil, f.err
	}
	return append([]byte("ENCRYPTED:"), raw...), nil
}

func newSentReadyClient(t *testing.T) (*fakeMailClient, *slugMap) {
	t.Helper()
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	mc.runPostBuildHook = true
	return mc, buildSlugMap(t, "Sent")
}

func TestSenderServerSidePGPMIMEEncryptsWithAttachments(t *testing.T) {
	mc, slugs := newSentReadyClient(t)
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New(), SignatureText: "-- \nAlice"}}
	enc := &fakeOpenpgpEncryptor{}
	s := newSenderWithClient(mc, slugs, ids)
	s.openpgpEnc = enc
	sha := strings.Repeat("c", 64)
	s.agentBlobs = &fakeAgentBlobFetcher{bodyBySHA: map[string][]byte{sha: []byte("att")}}

	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:             []string{"bob@x"},
		Cc:             []string{"carol@x"},
		Bcc:            []string{"dave@x"},
		Subject:        "secret",
		BodyText:       "plain body",
		EncryptOpenpgp: true,
		Attachments: []methods.SendAttachment{{
			SHA256:   sha,
			Filename: "a.txt",
			MIME:     "text/plain",
		}},
	})
	if err != nil {
		t.Fatalf("encrypt-only with attachments must be allowed: %v", err)
	}
	if !enc.called {
		t.Fatal("server-side encryptor was not invoked")
	}
	if got := strings.Join(enc.recipients, ","); got != "bob@x,carol@x,dave@x" {
		t.Fatalf("encryptor recipients = %q (Bcc must be included)", got)
	}
	// Plaintext body must reach the builder unarmored (the server encrypts
	// the built entity); the body is not required to be PGP-armored.
	if len(mc.sentInvocations) != 1 {
		t.Fatalf("sent=%d", len(mc.sentInvocations))
	}
}

func TestSenderEncryptOnlyWithoutEncryptorFailsClosed(t *testing.T) {
	mc, slugs := newSentReadyClient(t)
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids) // no openpgpEnc wired
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:             []string{"bob@x"},
		Subject:        "secret",
		BodyText:       "plain body",
		EncryptOpenpgp: true,
	})
	if !errors.Is(err, methods.ErrOpenpgpEncryptUnavailable) {
		t.Fatalf("want ErrOpenpgpEncryptUnavailable, got %v", err)
	}
	if len(mc.sentInvocations) != 0 {
		t.Fatal("must not send when encryption is unavailable")
	}
}

func TestSenderRejectsNilIdentity(t *testing.T) {
	mc := newFakeMailClient()
	slugs := buildSlugMap(t)
	s := newSenderWithClient(mc, slugs, &fakeIdentityRepo{})
	_, _, err := s.Send(context.Background(), uuid.New(), uuid.Nil, methods.SendMessage{})
	if !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("err=%v", err)
	}
}

func TestSenderRejectsMissingIdentity(t *testing.T) {
	mc := newFakeMailClient()
	slugs := buildSlugMap(t)
	s := newSenderWithClient(mc, slugs, &fakeIdentityRepo{err: identity.ErrNotFound})
	_, _, err := s.Send(context.Background(), uuid.New(), uuid.New(), methods.SendMessage{})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestSenderMaterializesAgentHashAttachments(t *testing.T) {
	mc := newFakeMailClient()
	slugs := buildSlugMap(t, "Sent")
	mc.folders = []mailclient.Folder{{Name: "Sent"}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	payload := []byte("agent attachment body")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	sha := strings.Repeat("b", 64)
	s.agentBlobs = &fakeAgentBlobFetcher{bodyBySHA: map[string][]byte{sha: payload}}
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To: []string{"a@x"},
		Attachments: []methods.SendAttachment{{
			SHA256:   sha,
			Filename: "agent.txt",
			MIME:     "text/plain",
			Size:     int64(len(payload)),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mc.sentInvocations) != 1 || len(mc.sentInvocations[0].Attachments) != 1 {
		t.Fatalf("send attachments=%+v", mc.sentInvocations)
	}
	got := mc.sentInvocations[0].Attachments[0]
	if got.Filename != "agent.txt" || got.ContentType != "text/plain" || !bytes.Equal(got.Body, payload) {
		t.Fatalf("attachment=%+v body=%q", got, got.Body)
	}
}

func TestSenderRejectsAttachmentsWhenStorageMissing(t *testing.T) {
	mc := newFakeMailClient()
	slugs := buildSlugMap(t, "Sent")
	mc.folders = []mailclient.Folder{{Name: "Sent"}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:          []string{"a@x"},
		Attachments: []methods.SendAttachment{{SHA256: strings.Repeat("c", 64)}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

// --- ThreadLookup -----------------------------------------------------------

func TestThreadLookupResolvesThreadInMailbox(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	// Pre-populate slugs so listFolders side effect is not required.
	slugs := buildSlugMap(t, "INBOX", "Sent")
	l := newThreadLookupWithClient(mc, slugs)
	// Compute the expected thread id the way Email/query does:
	// thread.BuildThreadsContext(slug, uidvalidity, headers)
	threads, _, err := buildThreadsForFolder(context.Background(), mc, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) == 0 {
		t.Fatal("no threads")
	}
	first := threads[0].ID
	got, err := l.LookupByIDs(context.Background(), uuid.New(), []string{first})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MailboxID != inboxSlug || got[0].UIDValidity != 42 {
		t.Fatalf("results=%+v", got)
	}
}

func TestThreadLookupResolvesThreadOutsideListPage(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := seedInboxWithUIDsDescending(t, mc, 201)
	slugs := buildSlugMap(t, "INBOX")
	l := newThreadLookupWithClient(mc, slugs)
	expected, err := thread.BuildThreadsContext(context.Background(), inboxSlug, 42, []maildom.Header{
		{
			UID:       1,
			MessageID: "msg-1@x",
			Subject:   "message",
			Date:      time.Unix(1, 0),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(expected) != 1 {
		t.Fatalf("expected one thread fixture, got %+v", expected)
	}
	got, err := l.LookupByIDs(context.Background(), uuid.New(), []string{expected[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MailboxID != inboxSlug || got[0].UIDValidity != 42 {
		t.Fatalf("results=%+v", got)
	}
	var foundOldest bool
	for _, uid := range got[0].Thread.EmailUIDs {
		if uid == 1 {
			foundOldest = true
			break
		}
	}
	if !foundOldest {
		t.Fatalf("thread outside ListMessages page missing uid 1: %+v", got[0].Thread)
	}
}

// --- AttachmentFetcher ------------------------------------------------------

func TestAttachmentFetcherDownloadsValidated(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	mc.attachmentByUID[10] = fakeAttachment{
		part: 1, filename: "x.pdf", contentType: "application/pdf",
		body: []byte("pdf-bytes"),
	}
	f := newAttachmentFetcherWithClient(mc, slugs)
	var name, mime string
	var got []byte
	err := f.StreamAttachment(context.Background(), uuid.New(), inboxSlug, 42, 10, 1, func(meta mailclient.AttachmentMeta, body io.Reader) error {
		name, mime = meta.Filename, meta.ContentType
		var readErr error
		got, readErr = io.ReadAll(body)
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if name != "x.pdf" || mime != "application/pdf" || string(got) != "pdf-bytes" {
		t.Fatalf("name=%q mime=%q body=%q", name, mime, got)
	}
	want := streamAttachmentCall{folder: "INBOX", uidvalidity: 42, uid: 10, part: 1}
	if len(mc.streamCalls) != 1 || mc.streamCalls[0] != want {
		t.Fatalf("stream calls = %+v, want [%+v] (slug resolved to the IMAP folder)", mc.streamCalls, want)
	}
}

func TestAttachmentFetcherUIDValidityMismatch(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX")
	mc.attachmentByUID[10] = fakeAttachment{part: 1, filename: "x.pdf", body: []byte("pdf-bytes")}
	f := newAttachmentFetcherWithClient(mc, slugs)
	called := false
	err := f.StreamAttachment(context.Background(), uuid.New(), inboxSlug, 99, 10, 1, func(mailclient.AttachmentMeta, io.Reader) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, ErrUIDValidityMismatch) {
		t.Fatalf("err=%v", err)
	}
	if !errors.Is(err, wmhttp.ErrAttachmentNotFound) {
		t.Fatalf("err=%v, want it classed as not found for the download handler", err)
	}
	// No body may reach the caller for a stale id: the UID may now name
	// a different message.
	if called {
		t.Fatal("callback ran for a stale uidvalidity")
	}
}

func TestAttachmentFetcherUnknownMailboxIsNotFound(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	f := newAttachmentFetcherWithClient(mc, buildSlugMap(t, "INBOX"))
	err := f.StreamAttachment(context.Background(), uuid.New(), slugFor("Other"), 42, 10, 1, func(mailclient.AttachmentMeta, io.Reader) error {
		t.Fatal("callback ran for an unknown mailbox")
		return nil
	})
	if !errors.Is(err, ErrUnknownMailbox) || !errors.Is(err, wmhttp.ErrAttachmentNotFound) {
		t.Fatalf("err=%v, want ErrUnknownMailbox classed as not found", err)
	}
	if len(mc.streamCalls) != 0 {
		t.Fatalf("mail client called for an unresolved slug: %+v", mc.streamCalls)
	}
}

func TestAttachmentFetcherMissingPartIsNotFound(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	mc.attachmentByUID[10] = fakeAttachment{part: 3, filename: "x.pdf", body: []byte("pdf-bytes")}
	f := newAttachmentFetcherWithClient(mc, buildSlugMap(t, "INBOX"))
	for _, tc := range []struct {
		uid  uint32
		part int
	}{{uid: 10, part: 1}, {uid: 11, part: 3}} {
		err := f.StreamAttachment(context.Background(), uuid.New(), inboxSlug, 42, tc.uid, tc.part, func(mailclient.AttachmentMeta, io.Reader) error {
			t.Fatalf("callback ran for uid %d part %d", tc.uid, tc.part)
			return nil
		})
		if !errors.Is(err, wmhttp.ErrAttachmentNotFound) || !errors.Is(err, mailclient.ErrAttachmentNotFound) {
			t.Fatalf("uid %d part %d: err=%v, want not found", tc.uid, tc.part, err)
		}
	}
}

// TestAttachmentFetcherPassesCallbackErrorsThrough: a failed write to the
// client is the handler's own error and must not be reclassified as a
// missing attachment.
func TestAttachmentFetcherPassesCallbackErrorsThrough(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	mc.attachmentByUID[10] = fakeAttachment{part: 1, filename: "x.pdf", body: []byte("pdf-bytes")}
	f := newAttachmentFetcherWithClient(mc, buildSlugMap(t, "INBOX"))
	errWrite := errors.New("client went away")
	err := f.StreamAttachment(context.Background(), uuid.New(), inboxSlug, 42, 10, 1, func(mailclient.AttachmentMeta, io.Reader) error {
		return errWrite
	})
	if !errors.Is(err, errWrite) {
		t.Fatalf("err=%v, want the callback error", err)
	}
	if errors.Is(err, wmhttp.ErrAttachmentNotFound) {
		t.Fatalf("err=%v was reclassified as not found", err)
	}
}

func TestAttachmentFetcherRejectsNilAccount(t *testing.T) {
	mc := newFakeMailClient()
	inboxSlug := mc.seedInbox(t)
	f := newAttachmentFetcherWithClient(mc, buildSlugMap(t, "INBOX"))
	err := f.StreamAttachment(context.Background(), uuid.Nil, inboxSlug, 42, 10, 1, func(mailclient.AttachmentMeta, io.Reader) error {
		t.Fatal("callback ran without an account")
		return nil
	})
	if !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("err=%v, want ErrInvalidAccountID", err)
	}
}

// TestMessageToWireAttachmentsCarryDownloadPath pins the Email/get
// attachment contract the SPA renders: the generated EmailAttachment
// shape, and a download_url that is exactly the path the router serves.
func TestMessageToWireAttachmentsCarryDownloadPath(t *testing.T) {
	slug := slugFor("INBOX")
	msg := &mailclient.Message{
		UID: 10,
		Attachments: []mailclient.Attachment{
			{PartPath: "3", Filename: "report.pdf", ContentType: "application/pdf", Size: 1234},
		},
	}
	wire := messageToWire(msg, slug, 42, nil)
	got, ok := wire["attachments"].([]methods.EmailAttachment)
	if !ok {
		t.Fatalf("attachments = %T, want []methods.EmailAttachment", wire["attachments"])
	}
	want := methods.EmailAttachment{
		PartID:      "3",
		Name:        "report.pdf",
		Type:        "application/pdf",
		Size:        1234,
		DownloadURL: wmhttp.AttachmentDownloadPath(slug, 42, 10, "3"),
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("attachments = %+v, want [%+v]", got, want)
	}
	raw, err := json.Marshal(wire["attachments"])
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `[{"part_id":"3","name":"report.pdf","type":"application/pdf","size":1234,"download_url":"/api/attachment/` + slug + `/42/10/3"}]`
	if string(raw) != wantJSON {
		t.Fatalf("attachments JSON = %s\nwant %s", raw, wantJSON)
	}

	empty, err := json.Marshal(messageToWire(&mailclient.Message{UID: 11}, slug, 42, nil)["attachments"])
	if err != nil {
		t.Fatal(err)
	}
	if string(empty) != "[]" {
		t.Fatalf("attachments for a message without any = %s, want []", empty)
	}
}

// --- IdentityGetter ---------------------------------------------------------

func TestIdentityGetterReportsOwnership(t *testing.T) {
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	g := NewIdentityGetter(ids)
	owned, err := g.IdentityGet(context.Background(), uuid.New(), ids.row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !owned {
		t.Fatal("expected owned=true")
	}
}

func TestIdentityGetterMissingReturnsFalse(t *testing.T) {
	ids := &fakeIdentityRepo{err: identity.ErrNotFound}
	g := NewIdentityGetter(ids)
	owned, err := g.IdentityGet(context.Background(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if owned {
		t.Fatal("expected owned=false")
	}
}

func TestIdentityGetterRejectsNilAccountID(t *testing.T) {
	g := NewIdentityGetter(&fakeIdentityRepo{})
	_, err := g.IdentityGet(context.Background(), uuid.Nil, uuid.New())
	if !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("err=%v", err)
	}
}

type fakeAgentBlobFetcher struct {
	bodyBySHA map[string][]byte
	err       error
}

func (f *fakeAgentBlobFetcher) FetchAttachmentBlob(_ context.Context, sha string, _ int64) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	body, ok := f.bodyBySHA[sha]
	if !ok {
		return nil, os.ErrNotExist
	}
	return body, nil
}

// --- MailboxState -----------------------------------------------------------

func TestMailboxStateReflectsMailboxChanges(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX", "Sent")
	st := newMailboxStateWithClient(mc, slugs)
	first, err := st.CurrentState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, "state:") {
		t.Fatalf("token=%q", first)
	}
	mc.folders[0].Messages = 50
	second, err := st.CurrentState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("state did not change: %q", first)
	}
}

func TestMailboxStateReflectsUIDValidityChanges(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	slugs := buildSlugMap(t, "INBOX", "Sent")
	st := newMailboxStateWithClient(mc, slugs)
	first, err := st.CurrentState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mc.uidValidityByName["INBOX"] = 99
	second, err := st.CurrentState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("state did not change after uidvalidity bump: %q", first)
	}
}

func TestMailboxStatePreSessionFallback(t *testing.T) {
	st := newMailboxStateWithClient(nil, newSlugMap())
	tok, err := st.CurrentState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "phase-1" {
		t.Fatalf("token=%q want phase-1", tok)
	}
}

// --- FolderLister -----------------------------------------------------------

func TestFolderListerReturnsSpecialFolderSlugs(t *testing.T) {
	mc := newFakeMailClient()
	mc.seedInbox(t)
	slugs := buildSlugMap(t)
	l := newFolderListerWithClient(mc, slugs)
	out, err := l.ListSpecialFolders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sentEntry, ok := out["sent"].(map[string]any)
	if !ok {
		t.Fatalf("sent entry missing: %+v", out)
	}
	if sentEntry["name"] != "Sent" || sentEntry["id"] != slugFor("Sent") {
		t.Fatalf("sent entry=%+v", sentEntry)
	}
}

// --- AccountLookup (kept from T18) -----------------------------------------

func TestAccountLookupFindByEmailNormalizesAndScopesQuery(t *testing.T) {
	id := uuid.New()
	db := &fakeAccountLookupDB{
		row: fakeAccountLookupRow{id: id, owner: "Alice@Example.COM", authVersion: uuid.New()},
	}
	lookup := NewAccountLookup(db)

	gotID, owner, version, err := lookup.FindByEmail(context.Background(), "  ALICE@Example.COM ")
	if err != nil {
		t.Fatal(err)
	}
	if version != db.row.authVersion {
		t.Fatal("mailbox revocation version was not returned")
	}
	if gotID != id {
		t.Fatalf("id=%s want %s", gotID, id)
	}
	if owner != "alice@example.com" {
		t.Fatalf("owner=%q", owner)
	}
	if len(db.args) != 1 || db.args[0] != "alice@example.com" {
		t.Fatalf("query args=%v", db.args)
	}
	for _, fragment := range []string{"e.status = 'active'", "NOT e.login_suspended", "d.status = 'active'", "a.status = 'active'"} {
		if !strings.Contains(db.sql, fragment) {
			t.Fatalf("query does not scope %s: %s", fragment, db.sql)
		}
	}
}

func TestAccountLookupFindByEmailMissingReturnsNilID(t *testing.T) {
	lookup := NewAccountLookup(&fakeAccountLookupDB{
		row: fakeAccountLookupRow{err: pgx.ErrNoRows},
	})

	gotID, owner, version, err := lookup.FindByEmail(context.Background(), "missing@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if gotID != uuid.Nil || owner != "" || version != uuid.Nil {
		t.Fatalf("got id=%s owner=%q", gotID, owner)
	}
}

func TestAccountLookupFindByEmailWrapsStoreError(t *testing.T) {
	rowErr := errors.New("database unavailable")
	lookup := NewAccountLookup(&fakeAccountLookupDB{
		row: fakeAccountLookupRow{err: rowErr},
	})

	_, _, _, err := lookup.FindByEmail(context.Background(), "alice@example.com")
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, rowErr) {
		t.Fatalf("error does not wrap row error: %v", err)
	}
}

func TestAccountLookupFindByEmailNilDBFailsClosed(t *testing.T) {
	_, _, _, err := NewAccountLookup(nil).FindByEmail(context.Background(), "alice@example.com")
	if !errors.Is(err, ErrAccountLookupNotWired) {
		t.Fatalf("err=%v", err)
	}
}

func TestMailclientFactoryDialClosesVerifyOnlyClient(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "587", false, "")
	dialed := 0
	closed := 0
	factory.dial = func(_ context.Context, cfg mailclient.Config) (*mailclient.MailClient, error) {
		dialed++
		if cfg.Username != "user@example.com" || cfg.Password != "secret" {
			t.Fatalf("unexpected credentials: username=%q password_match=%t", cfg.Username, cfg.Password == "secret")
		}
		return &mailclient.MailClient{}, nil
	}
	factory.closeClient = func(*mailclient.MailClient) error {
		closed++
		return nil
	}

	if err := factory.Dial(context.Background(), "user@example.com", "secret"); err != nil {
		t.Fatalf("dial: %v", err)
	}
	if dialed != 1 {
		t.Fatalf("dialed %d times, want 1", dialed)
	}
	if closed != 1 {
		t.Fatalf("verify-only dial closed %d clients, want 1", closed)
	}
}

func TestMailclientFactoryDialClientUsesTransientPasswordSource(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "587", false, "")
	wantClient := &mailclient.MailClient{}
	var gotSource mailclient.PasswordSource
	factory.dial = func(_ context.Context, cfg mailclient.Config) (*mailclient.MailClient, error) {
		if cfg.Password != "" {
			t.Fatal("DialClient retained a plaintext password in Config")
		}
		gotSource = cfg.PasswordSource
		return wantClient, nil
	}
	source := mailclient.PasswordSource(func(_ context.Context, use func(string) error) error {
		return use("secret")
	})

	gotClient, err := factory.DialClient(context.Background(), "user@example.com", "", source)
	if err != nil {
		t.Fatalf("DialClient: %v", err)
	}
	if gotClient != wantClient {
		t.Fatal("DialClient returned a different client")
	}
	if gotSource == nil {
		t.Fatal("DialClient did not propagate the transient password source")
	}
	if err := gotSource(context.Background(), func(password string) error {
		if password != "secret" {
			t.Fatalf("password = %q, want source value", password)
		}
		return nil
	}); err != nil {
		t.Fatalf("password source: %v", err)
	}
}

func TestMailclientFactoryDialPropagatesImplicitSMTPMode(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "3465", true, "")
	factory.SMTPImplicitTLS = true
	factory.dial = func(_ context.Context, cfg mailclient.Config) (*mailclient.MailClient, error) {
		if !cfg.SMTPImplicitTLS {
			t.Fatalf("SMTPImplicitTLS not propagated: %+v", cfg)
		}
		if !cfg.InsecureTLS {
			t.Fatalf("InsecureTLS not propagated: %+v", cfg)
		}
		return &mailclient.MailClient{}, nil
	}

	if err := factory.Dial(context.Background(), "user@example.com", "secret"); err != nil {
		t.Fatalf("dial: %v", err)
	}
}

func TestMailclientFactoryDialPropagatesRootCAFile(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "587", false, "/etc/phpanel/mail-ca.pem")
	factory.dial = func(_ context.Context, cfg mailclient.Config) (*mailclient.MailClient, error) {
		if cfg.RootCAFile != "/etc/phpanel/mail-ca.pem" {
			t.Fatalf("RootCAFile = %q", cfg.RootCAFile)
		}
		return &mailclient.MailClient{}, nil
	}
	factory.closeClient = func(*mailclient.MailClient) error { return nil }

	if err := factory.Dial(context.Background(), "alice@example.com", "secret"); err != nil {
		t.Fatalf("Dial: %v", err)
	}
}

func TestMailclientFactoryDialPropagatesTLSServerName(t *testing.T) {
	factory := NewMailclientFactory("192.0.2.10", "993", "192.0.2.10", "587", false, "")
	factory.TLSServerName = "mail.example.com"
	factory.dial = func(_ context.Context, cfg mailclient.Config) (*mailclient.MailClient, error) {
		if cfg.TLSServerName != "mail.example.com" {
			t.Fatalf("TLSServerName = %q", cfg.TLSServerName)
		}
		return &mailclient.MailClient{}, nil
	}
	factory.closeClient = func(*mailclient.MailClient) error { return nil }

	if err := factory.Dial(context.Background(), "alice@example.com", "secret"); err != nil {
		t.Fatalf("Dial: %v", err)
	}
}

func TestMailclientFactoryDialDoesNotCloseSuccessfulHandoff(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "587", false, "")
	closed := 0
	factory.dial = func(context.Context, mailclient.Config) (*mailclient.MailClient, error) {
		return &mailclient.MailClient{}, nil
	}
	factory.closeClient = func(*mailclient.MailClient) error {
		closed++
		return nil
	}
	factory.OnDial = func(context.Context, *mailclient.MailClient) error {
		return nil
	}

	if err := factory.Dial(context.Background(), "user@example.com", "secret"); err != nil {
		t.Fatalf("dial: %v", err)
	}
	if closed != 0 {
		t.Fatalf("successful handoff closed %d clients, want 0", closed)
	}
}

func TestMailclientFactoryDialClosesWhenHandoffFails(t *testing.T) {
	factory := NewMailclientFactory("imap.example.com", "993", "smtp.example.com", "587", false, "")
	handoffErr := errors.New("pool closed")
	closed := 0
	factory.dial = func(context.Context, mailclient.Config) (*mailclient.MailClient, error) {
		return &mailclient.MailClient{}, nil
	}
	factory.closeClient = func(*mailclient.MailClient) error {
		closed++
		return nil
	}
	factory.OnDial = func(context.Context, *mailclient.MailClient) error {
		return handoffErr
	}

	err := factory.Dial(context.Background(), "user@example.com", "secret")
	if !errors.Is(err, handoffErr) {
		t.Fatalf("err=%v", err)
	}
	if closed != 1 {
		t.Fatalf("failed handoff closed %d clients, want 1", closed)
	}
}

type fakeAccountLookupDB struct {
	row  fakeAccountLookupRow
	sql  string
	args []any
}

func (f *fakeAccountLookupDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.sql = sql
	f.args = append([]any(nil), args...)
	return f.row
}

type fakeAccountLookupRow struct {
	authVersion uuid.UUID
	id          uuid.UUID
	owner       string
	err         error
}

func (r fakeAccountLookupRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*uuid.UUID) = r.id
	*dest[1].(*string) = r.owner
	*dest[2].(*uuid.UUID) = r.authVersion
	return nil
}

// --- SmimeSigner sign-on-send wiring ---------------------------------------

type fakeSmimeSigner struct {
	calls int
	want  []byte
	err   error
}

func (f *fakeSmimeSigner) Sign(_ context.Context, _, _ uuid.UUID, body []byte) ([]byte, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := make([]byte, 0, len(body)+len(f.want))
	out = append(out, f.want...)
	out = append(out, body...)
	return out, nil
}

func TestSenderHonorsSignSmime(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	signer := &fakeSmimeSigner{want: []byte("--SIGNED--\r\n")}
	s := newSenderWithClient(mc, slugs, ids)
	s.smimeSign = signer
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:        []string{"to@x"},
		Subject:   "hi",
		BodyText:  "body",
		SignSmime: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mc.sentInvocations) != 1 {
		t.Fatalf("sent=%d", len(mc.sentInvocations))
	}
	if mc.sentInvocations[0].PostBuildHook == nil {
		t.Fatal("PostBuildHook should be set when SignSmime=true")
	}
	out, err := mc.sentInvocations[0].PostBuildHook([]byte("RAW"))
	if err != nil {
		t.Fatalf("PostBuildHook returned err: %v", err)
	}
	if string(out) != "--SIGNED--\r\nRAW" {
		t.Fatalf("hook output mismatch: %q", out)
	}
	if signer.calls != 1 {
		t.Fatalf("signer.Sign calls=%d, want 1", signer.calls)
	}
}

func TestSenderRejectsSignSmimeWhenSignerNil(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:        []string{"to@x"},
		Subject:   "hi",
		BodyText:  "body",
		SignSmime: true,
	})
	if !errors.Is(err, methods.ErrSmimeSigningUnavailable) {
		t.Fatalf("err=%v, want ErrSmimeSigningUnavailable", err)
	}
	if len(mc.sentInvocations) != 0 {
		t.Fatalf("message must not be sent when signing is unavailable: sent=%d", len(mc.sentInvocations))
	}
}

func TestSenderMapsMissingSmimeCertToSigningUnavailable(t *testing.T) {
	mc := newFakeMailClient()
	mc.runPostBuildHook = true
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	s.smimeSign = &fakeSmimeSigner{err: smime.ErrNotFound}
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:        []string{"to@x"},
		Subject:   "hi",
		BodyText:  "body",
		SignSmime: true,
	})
	if !errors.Is(err, methods.ErrSmimeSigningUnavailable) {
		t.Fatalf("err=%v, want ErrSmimeSigningUnavailable", err)
	}
	if len(mc.sentInvocations) != 0 {
		t.Fatalf("message must not be sent when the active S/MIME cert is missing: sent=%d", len(mc.sentInvocations))
	}
}

func TestSenderRejectsSignOpenPGPWhenBodyNotArmored(t *testing.T) {
	// Sign-only stays on the inline-armor path: the browser must have
	// produced a cleartext-signed body. (Encrypt-only no longer needs
	// armor, because the server now encrypts the built entity itself.)
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:          []string{"to@x"},
		Subject:     "pgp",
		BodyText:    "this is plain text, not armored",
		SignOpenpgp: true,
	})
	if !errors.Is(err, methods.ErrOpenpgpBodyNotArmored) {
		t.Fatalf("err=%v, want ErrOpenpgpBodyNotArmored", err)
	}
	if len(mc.sentInvocations) != 0 {
		t.Fatalf("cleartext body must not be sent under a signed intent: sent=%d", len(mc.sentInvocations))
	}
}

func TestSenderRejectsOpenPGPWithCleartextHTMLAlternative(t *testing.T) {
	cases := []struct {
		name    string
		msg     methods.SendMessage
		wantErr error
	}{
		{
			// Sign+encrypt stays on the inline path, where a parallel HTML
			// alternative would be unprotected cleartext.
			name: "sign+encrypt",
			msg: methods.SendMessage{
				To:             []string{"to@x"},
				Subject:        "pgp",
				BodyText:       "-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----",
				BodyHTML:       "<p>cleartext secret</p>",
				SignOpenpgp:    true,
				EncryptOpenpgp: true,
			},
			wantErr: methods.ErrOpenpgpBodyNotArmored,
		},
		{
			name: "sign-only",
			msg: methods.SendMessage{
				To:          []string{"to@x"},
				Subject:     "pgp",
				BodyText:    "-----BEGIN PGP SIGNED MESSAGE-----\n...\n-----END PGP SIGNATURE-----",
				BodyHTML:    "<p>unsigned alternative</p>",
				SignOpenpgp: true,
			},
			wantErr: methods.ErrOpenpgpBodyNotArmored,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mc := newFakeMailClient()
			mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
			mc.specialSent = "Sent"
			mc.uidValidityByName["Sent"] = 7
			slugs := buildSlugMap(t, "Sent")
			ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
			s := newSenderWithClient(mc, slugs, ids)
			_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, tc.msg)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v, want %v", err, tc.wantErr)
			}
			if len(mc.sentInvocations) != 0 {
				t.Fatalf("cleartext HTML alternative must not be sent: sent=%d", len(mc.sentInvocations))
			}
		})
	}
}

func TestSenderRejectsSignOnlyWhenBodyNotClearsigned(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	// An encrypted-message armor block is not a cleartext signature, so a
	// sign-only request must still be rejected.
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:          []string{"to@x"},
		Subject:     "pgp",
		BodyText:    "-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----",
		SignOpenpgp: true,
	})
	if !errors.Is(err, methods.ErrOpenpgpBodyNotArmored) {
		t.Fatalf("err=%v, want ErrOpenpgpBodyNotArmored", err)
	}
}

func TestSenderRejectsInlineOpenPGPWithCleartextOutsideArmor(t *testing.T) {
	cases := []struct {
		name string
		msg  methods.SendMessage
	}{
		{
			name: "sign+encrypt prefix cleartext",
			msg: methods.SendMessage{
				To:             []string{"to@x"},
				Subject:        "pgp",
				BodyText:       "cleartext\n-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----",
				SignOpenpgp:    true,
				EncryptOpenpgp: true,
			},
		},
		{
			name: "sign+encrypt suffix cleartext",
			msg: methods.SendMessage{
				To:             []string{"to@x"},
				Subject:        "pgp",
				BodyText:       "-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----\ncleartext",
				SignOpenpgp:    true,
				EncryptOpenpgp: true,
			},
		},
		{
			name: "sign-only suffix cleartext",
			msg: methods.SendMessage{
				To:          []string{"to@x"},
				Subject:     "pgp",
				BodyText:    "-----BEGIN PGP SIGNED MESSAGE-----\n...\n-----END PGP SIGNATURE-----\ncleartext",
				SignOpenpgp: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mc := newFakeMailClient()
			mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
			mc.specialSent = "Sent"
			mc.uidValidityByName["Sent"] = 7
			slugs := buildSlugMap(t, "Sent")
			ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
			s := newSenderWithClient(mc, slugs, ids)
			_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, tc.msg)
			if !errors.Is(err, methods.ErrOpenpgpBodyNotArmored) {
				t.Fatalf("err=%v, want ErrOpenpgpBodyNotArmored", err)
			}
			if len(mc.sentInvocations) != 0 {
				t.Fatalf("cleartext outside armor must not be sent: sent=%d", len(mc.sentInvocations))
			}
		})
	}
}

func TestSenderRejectsSignedEncryptOpenPGPWithAttachments(t *testing.T) {
	// Sign+encrypt uses the inline path, which armors only the body, so
	// attachments would ride in cleartext. Encrypt-only (no sign) takes
	// the server-side PGP/MIME path and DOES carry attachments; that case
	// is covered by TestSenderServerSidePGPMIMEEncryptsWithAttachments.
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	s := newSenderWithClient(mc, slugs, ids)
	_, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:             []string{"to@x"},
		Subject:        "pgp",
		BodyText:       "-----BEGIN PGP MESSAGE-----\n...\n-----END PGP MESSAGE-----",
		SignOpenpgp:    true,
		EncryptOpenpgp: true,
		Attachments:    []methods.SendAttachment{{Filename: "secret.pdf", MIME: "application/pdf"}},
	})
	if !errors.Is(err, methods.ErrOpenpgpEncryptWithAttachments) {
		t.Fatalf("err=%v, want ErrOpenpgpEncryptWithAttachments", err)
	}
	if len(mc.sentInvocations) != 0 {
		t.Fatalf("must not leak cleartext attachments on an encrypted send: sent=%d", len(mc.sentInvocations))
	}
}

// --- Verify-on-read hook wiring -------------------------------------------

type fakeSigVerifier struct {
	calls int
	got   []byte
}

func (f *fakeSigVerifier) Verify(_ context.Context, _ uuid.UUID, _ string, _ uint32, _ uint32, raw []byte) {
	f.calls++
	f.got = append([]byte(nil), raw...)
}

func TestFetcherCallsVerifyHookWithRaw(t *testing.T) {
	mc := newFakeMailClient()
	mc.uidValidityByName["INBOX"] = 11
	mc.messagesByName["INBOX"] = []mailclient.MessageSummary{{UID: 1}}
	if mc.messageByUID == nil {
		mc.messageByUID = map[uint32]*mailclient.Message{}
	}
	mc.messageByUID[1] = &mailclient.Message{UID: 1, Raw: []byte("RAW MIME BODY")}
	slugs := buildSlugMap(t, "INBOX")
	v := &fakeSigVerifier{}
	f := newFetcherWithClient(mc, slugs)
	f.verifier = v
	_, err := f.FetchMessage(context.Background(), uuid.New(), slugFor("INBOX"), 1, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.calls != 1 {
		t.Fatalf("verifier.Verify calls=%d, want 1", v.calls)
	}
	if string(v.got) != "RAW MIME BODY" {
		t.Fatalf("verifier got=%q, want RAW MIME BODY", v.got)
	}
}

// --- TestMain cleans the slug registry between cases ----------------------

func TestMain(m *testing.M) {
	resetSlugRegistryForTest()
	code := m.Run()
	resetSlugRegistryForTest()
	os.Exit(code)
}
