package thread

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
)

func mkHeader(uid uint32, msgID, inReplyTo string, refs []string, subject string, date string) mail.Header {
	t, _ := time.Parse(time.RFC3339, date)
	return mail.Header{
		UID:        uid,
		MessageID:  msgID,
		InReplyTo:  inReplyTo,
		References: refs,
		Subject:    subject,
		Date:       t,
	}
}

func TestBuildThreads_LinearChain(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "<a@x>", []string{"<a@x>"}, "Re: Hello", "2026-01-01T10:05:00Z"),
		mkHeader(3, "<c@x>", "<b@x>", []string{"<a@x>", "<b@x>"}, "Re: Hello", "2026-01-01T10:10:00Z"),
	}
	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("threads: %+v", got)
	}
	if len(got[0].EmailUIDs) != 3 {
		t.Fatalf("emails in thread: %+v", got[0].EmailUIDs)
	}
}

func TestBuildThreads_FullReferencesChainKeepsDanglingChildUnderKnownRoot(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<root@x>", "", nil, "Root topic", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<reply@x>", "", []string{"<root@x>", "<missing@x>"}, "changed subject", "2026-01-01T10:01:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("expected dangling reference chain under known root, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1, 2}) {
		t.Fatalf("uids: got %+v, want [1 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_InReplyToUsesLastIDFromMultipleIDs(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "First parent", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "", nil, "Second parent", "2026-01-01T10:01:00Z"),
		mkHeader(3, "<reply@x>", "<a@x> <b@x>", nil, "Changed topic", "2026-01-01T10:02:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 2 {
		t.Fatalf("expected reply to link to the last In-Reply-To ID, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1}) {
		t.Fatalf("first thread uids: got %+v, want [1]", got[0].EmailUIDs)
	}
	if !reflect.DeepEqual(got[1].EmailUIDs, []uint32{2, 3}) {
		t.Fatalf("second thread uids: got %+v, want [2 3]", got[1].EmailUIDs)
	}
}

func TestBuildThreads_MissingParentWithMultipleChildrenStaysOneThread(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<first@x>", "<missing@x>", nil, "First topic", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<second@x>", "<missing@x>", nil, "Second topic", "2026-01-01T10:01:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("messages sharing a missing parent should stay in one thread, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1, 2}) {
		t.Fatalf("uids: got %+v, want [1 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_MissingParentThreadIDStaysStableWhenSiblingArrives(t *testing.T) {
	first := mkHeader(1, "<first@x>", "<missing@x>", nil, "First topic", "2026-01-01T10:00:00Z")
	second := mkHeader(2, "<second@x>", "<missing@x>", nil, "Second topic", "2026-01-01T10:01:00Z")

	oneChild := BuildThreads("mbox", []mail.Header{first})
	if len(oneChild) != 1 {
		t.Fatalf("single orphan should build one thread, got %+v", oneChild)
	}
	t1 := oneChild[0].ID

	twoChildren := BuildThreads("mbox", []mail.Header{first, second})
	if len(twoChildren) != 1 {
		t.Fatalf("siblings sharing a missing parent should build one thread, got %+v", twoChildren)
	}
	t2 := twoChildren[0].ID

	if t1 != t2 {
		t.Fatalf("thread ID changed after sibling arrived: %q vs %q", t1, t2)
	}
}

func TestBuildThreads_PromotesNestedDanglingReferences(t *testing.T) {
	hs := []mail.Header{
		mkHeader(9, "<reply@x>", "", []string{"<missing-root@x>", "<missing-parent@x>"}, "orphan branch", "2026-01-01T10:00:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("expected one promoted real root, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{9}) {
		t.Fatalf("uids: got %+v, want [9]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_MultiLevelPromotionKeepsTopMissingAncestor(t *testing.T) {
	child := mkHeader(1, "<child@x>", "", []string{"<root@x>", "<parent@x>", "<leaf@x>"}, "Re: Topic", "2026-01-01T10:00:00Z")

	first := BuildThreads("mbox", []mail.Header{child})
	if len(first) != 1 {
		t.Fatalf("expected one promoted thread, got %+v", first)
	}

	wantID := threadIDForMessageID("mbox", "<root@x>")
	if first[0].ID != wantID {
		t.Fatalf("thread ID: got %q, want ID derived from <root@x> %q", first[0].ID, wantID)
	}

	sibling := mkHeader(2, "<sibling@x>", "<parent@x>", nil, "Re: Topic", "2026-01-01T10:05:00Z")
	withSibling := BuildThreads("mbox", []mail.Header{child, sibling})
	if len(withSibling) != 1 {
		t.Fatalf("expected sibling under the same promoted thread, got %+v", withSibling)
	}
	if withSibling[0].ID != wantID {
		t.Fatalf("thread ID after sibling: got %q, want stable ID %q", withSibling[0].ID, wantID)
	}
	if !reflect.DeepEqual(withSibling[0].EmailUIDs, []uint32{1, 2}) {
		t.Fatalf("uids: got %+v, want [1 2]", withSibling[0].EmailUIDs)
	}
}

func TestBuildThreads_OrphanBySubject(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "<missing@x>", []string{"<missing@x>"}, "Re: Hello", "2026-01-01T10:05:00Z"),
	}
	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("expected single subject-grouped thread, got %d", len(got))
	}
}

func TestBuildThreads_SubjectGroupsRetainedDummyRoot(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<reply-1@x>", "<missing@x>", nil, "Re: Topic", "2026-01-01T10:05:00Z"),
		mkHeader(2, "<reply-2@x>", "<missing@x>", nil, "Re: Topic", "2026-01-01T10:10:00Z"),
		mkHeader(3, "<topic@x>", "", nil, "Topic", "2026-01-01T10:00:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("expected retained dummy root to subject-group with real root, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{3, 1, 2}) {
		t.Fatalf("uids: got %+v, want [3 1 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_SubjectGroupingRequiresNonReplyAnchor(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<reply-1@x>", "", nil, "Re: Topic", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<reply-2@x>", "", nil, "Fwd: Topic", "2026-01-01T10:05:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 2 {
		t.Fatalf("reply roots without a non-reply anchor should remain separate, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1}) {
		t.Fatalf("first thread uids: got %+v, want [1]", got[0].EmailUIDs)
	}
	if !reflect.DeepEqual(got[1].EmailUIDs, []uint32{2}) {
		t.Fatalf("second thread uids: got %+v, want [2]", got[1].EmailUIDs)
	}
}

func TestBuildThreads_ReferencesOnlySelfFallsBackToInReplyTo(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<parent@x>", "", nil, "Parent topic", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<self@x>", "<parent@x>", []string{"<self@x>"}, "Changed topic", "2026-01-01T10:05:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("expected self-only References to fall back to In-Reply-To, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1, 2}) {
		t.Fatalf("uids: got %+v, want [1 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_SelfOnlyParentIDsDoNotSubjectGroup(t *testing.T) {
	tests := []struct {
		name    string
		headers []mail.Header
	}{
		{
			name: "references different subjects",
			headers: []mail.Header{
				mkHeader(1, "<one@x>", "", []string{"<one@x>"}, "Topic", "2026-01-01T10:00:00Z"),
				mkHeader(2, "<two@x>", "", []string{"<two@x>"}, "Other Topic", "2026-01-01T10:05:00Z"),
			},
		},
		{
			name: "references same subject",
			headers: []mail.Header{
				mkHeader(1, "<one@x>", "", []string{"<one@x>"}, "Topic", "2026-01-01T10:00:00Z"),
				mkHeader(2, "<two@x>", "", []string{"<two@x>"}, "Topic", "2026-01-01T10:05:00Z"),
			},
		},
		{
			name: "in reply to same subject",
			headers: []mail.Header{
				mkHeader(1, "<one@x>", "<one@x>", nil, "Topic", "2026-01-01T10:00:00Z"),
				mkHeader(2, "<two@x>", "<two@x>", nil, "Topic", "2026-01-01T10:05:00Z"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildThreads("mbox", tt.headers)
			if len(got) != 2 {
				t.Fatalf("self-only parent IDs should not subject-group roots, got %+v", got)
			}
			if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1}) {
				t.Fatalf("first thread uids: got %+v, want [1]", got[0].EmailUIDs)
			}
			if !reflect.DeepEqual(got[1].EmailUIDs, []uint32{2}) {
				t.Fatalf("second thread uids: got %+v, want [2]", got[1].EmailUIDs)
			}
		})
	}
}

func TestBuildThreads_DoesNotMergeIndependentSameSubjectRoots(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Status", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "", nil, "Status", "2026-01-01T10:05:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 2 {
		t.Fatalf("independent roots with same subject should remain separate, got %+v", got)
	}
}

func TestBuildThreads_DeterministicID(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
	}
	a := BuildThreads("mbox", hs)[0].ID
	b := BuildThreads("mbox", hs)[0].ID
	if a != b || a == "" {
		t.Fatalf("thread id not deterministic: %q vs %q", a, b)
	}
}

func TestBuildThreads_DistinctMailboxesDistinctIDs(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
	}
	a := BuildThreads("mbox-A", hs)[0].ID
	b := BuildThreads("mbox-B", hs)[0].ID
	if a == b {
		t.Fatalf("thread id should depend on mailbox, got %q for both", a)
	}
}

func TestBuildThreads_EmptyMessageIDFallback(t *testing.T) {
	// Root has no Message-ID. The fallback identifier must include
	// the UID so two such roots in the same mailbox don't collide.
	hs1 := []mail.Header{
		mkHeader(7, "", "", nil, "no id here", "2026-01-01T10:00:00Z"),
	}
	hs2 := []mail.Header{
		mkHeader(8, "", "", nil, "no id here", "2026-01-01T10:00:00Z"),
	}
	a := BuildThreads("mbox", hs1)[0].ID
	b := BuildThreads("mbox", hs2)[0].ID
	if a == b {
		t.Fatalf("empty-Message-ID roots with different UIDs must produce different thread IDs, got %q", a)
	}
	// Same input twice still produces the same ID.
	c := BuildThreads("mbox", hs1)[0].ID
	if a != c {
		t.Fatalf("empty-Message-ID fallback not deterministic: %q vs %q", a, c)
	}
}

func TestBuildThreads_EmptyMessageIDFallbackUsesUIDValidityWhenAvailable(t *testing.T) {
	hs := []mail.Header{
		mkHeader(7, "", "", nil, "no id here", "2026-01-01T10:00:00Z"),
	}

	a := BuildThreadsWithUIDValidity("mbox", 11, hs)[0].ID
	b := BuildThreadsWithUIDValidity("mbox", 12, hs)[0].ID
	if a == b {
		t.Fatalf("empty-Message-ID roots should include UIDVALIDITY in the fallback ID, got %q", a)
	}
}

func TestBuildThreads_EmptyMessageIDSubjectGroupedChildDoesNotChangeFallbackID(t *testing.T) {
	root := mkHeader(42, "", "", nil, "Status", "2026-01-01T10:00:00Z")
	child := mkHeader(41, "<child@x>", "<missing@x>", nil, "Re: Status", "2026-01-01T09:00:00Z")

	got := BuildThreadsWithUIDValidity("mbox", 77, []mail.Header{root, child})
	if len(got) != 1 {
		t.Fatalf("threads: %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{41, 42}) {
		t.Fatalf("uids: got %+v, want date order [41 42]", got[0].EmailUIDs)
	}

	want := BuildThreadsWithUIDValidity("mbox", 77, []mail.Header{root})[0].ID
	if got[0].ID != want {
		t.Fatalf("thread ID: got %q, want ID derived from root UID 42 %q", got[0].ID, want)
	}

	childUIDFallback := BuildThreadsWithUIDValidity("mbox", 77, []mail.Header{
		mkHeader(41, "", "", nil, "Status", "2026-01-01T09:00:00Z"),
	})[0].ID
	if got[0].ID == childUIDFallback {
		t.Fatalf("thread ID %q was derived from subject-grouped child UID 41", got[0].ID)
	}
}

func TestBuildThreads_TwoSeparateConversations(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "", nil, "Lunch?", "2026-01-01T11:00:00Z"),
	}
	got := BuildThreads("mbox", hs)
	if len(got) != 2 {
		t.Fatalf("expected two threads, got %d (%+v)", len(got), got)
	}
}

func TestBuildThreads_EmailUIDsAreDateOrdered(t *testing.T) {
	hs := []mail.Header{
		mkHeader(50, "<root@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<late@x>", "<root@x>", []string{"<root@x>"}, "Re: Hello", "2026-01-01T10:10:00Z"),
		mkHeader(99, "<middle@x>", "<root@x>", []string{"<root@x>"}, "Re: Hello", "2026-01-01T10:05:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("threads: %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{50, 99, 2}) {
		t.Fatalf("uids: got %+v, want date order [50 99 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_DuplicateMessageIDsDoNotDropMessages(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<dup@x>", "", nil, "Duplicate", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<dup@x>", "", nil, "Duplicate", "2026-01-01T10:01:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("duplicate Message-ID roots should merge into one thread, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1, 2}) {
		t.Fatalf("duplicate Message-ID thread uids: got %+v, want [1 2]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_DuplicateMessageIDRootMergesIntoLinkedCopyThread(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "<root@x>", "", nil, "Root", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<a@x>", "", []string{"<root@x>"}, "Linked copy", "2026-01-01T10:01:00Z"),
		mkHeader(3, "<a@x>", "", nil, "Standalone copy", "2026-01-01T10:02:00Z"),
	}

	got := BuildThreads("mbox", hs)
	if len(got) != 1 {
		t.Fatalf("duplicate Message-ID root should merge into linked copy thread, got %+v", got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, []uint32{1, 2, 3}) {
		t.Fatalf("duplicate Message-ID thread uids: got %+v, want [1 2 3]", got[0].EmailUIDs)
	}
}

func TestBuildThreads_Empty(t *testing.T) {
	if got := BuildThreads("mbox", nil); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
	if got := BuildThreads("mbox", []mail.Header{}); got != nil {
		t.Fatalf("expected nil for empty slice, got %+v", got)
	}
}

func TestBuildThreads_CycleDoesNotHang(t *testing.T) {
	// Two messages each pointing at the other via References. JWZ
	// must drop the back-edge that would create a cycle. The test
	// just needs to return.
	hs := []mail.Header{
		mkHeader(1, "<a@x>", "<b@x>", []string{"<b@x>"}, "Cycle", "2026-01-01T10:00:00Z"),
		mkHeader(2, "<b@x>", "<a@x>", []string{"<a@x>"}, "Cycle", "2026-01-01T10:01:00Z"),
	}
	done := make(chan struct{})
	go func() {
		BuildThreads("mbox", hs)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("BuildThreads hung on a cycle")
	}
}

func TestBuildThreadsContextHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := BuildThreadsContext(ctx, "mbox", 42, []mail.Header{
		mkHeader(1, "<a@x>", "", nil, "Hello", "2026-01-01T10:00:00Z"),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error: got %v, want context.Canceled", err)
	}
}

func threadIDForMessageID(mailboxID, messageID string) string {
	sum := sha256.Sum256([]byte(mailboxID + "\x00" + messageID))
	return "t-" + hex.EncodeToString(sum[:8])
}

// TestBuildThreads_JWZCanonicalFixture loads the shared JWZ canonical
// fixture from test/fixtures/threads/jwz-canonical.json and asserts
// that BuildThreads reproduces the expected thread count and the
// expected flat UID order. The fixture is the contract the wider test
// suite (Go + future TS) shares; this test fails fast if anyone edits
// the JSON without also updating the algorithm.
func TestBuildThreads_JWZCanonicalFixture(t *testing.T) {
	type fixtureMessage struct {
		UID        uint32   `json:"uid"`
		MessageID  string   `json:"message_id"`
		InReplyTo  string   `json:"in_reply_to"`
		References []string `json:"references"`
		Subject    string   `json:"subject"`
		Date       string   `json:"date"`
	}
	type fixture struct {
		Messages            []fixtureMessage `json:"messages"`
		ExpectedThreadCount int              `json:"expected_thread_count"`
		ExpectedOrder       []uint32         `json:"expected_order"`
	}

	path := filepath.Join("..", "..", "..", "test", "fixtures", "threads", "jwz-canonical.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(fx.Messages) == 0 {
		t.Fatalf("fixture has no messages")
	}

	headers := make([]mail.Header, 0, len(fx.Messages))
	for _, m := range fx.Messages {
		date, err := time.Parse(time.RFC3339, m.Date)
		if err != nil {
			t.Fatalf("parse date %q: %v", m.Date, err)
		}
		headers = append(headers, mail.Header{
			UID:        m.UID,
			MessageID:  m.MessageID,
			InReplyTo:  m.InReplyTo,
			References: m.References,
			Subject:    m.Subject,
			Date:       date,
		})
	}

	got := BuildThreads("mbox", headers)
	if len(got) != fx.ExpectedThreadCount {
		t.Fatalf("thread count: got %d, want %d (threads=%+v)", len(got), fx.ExpectedThreadCount, got)
	}
	if !reflect.DeepEqual(got[0].EmailUIDs, fx.ExpectedOrder) {
		t.Fatalf("uid order: got %+v, want %+v", got[0].EmailUIDs, fx.ExpectedOrder)
	}
}
