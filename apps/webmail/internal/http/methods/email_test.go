package methods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	maildom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeEmailQuerier is the EmailQuerier double the tests share. The
// recorded call lists let the assertion path verify that the handler
// forwards the session's accountID and the requested mailbox into
// every collaborator method.
type fakeEmailQuerier struct {
	mu sync.Mutex

	queryOut     EmailQueryOut
	queryErr     error
	queryCalls   []EmailQueryIn
	queryAccount uuid.UUID

	searchMatches    []uint32
	searchMatchesErr error
	searchCalls      []EmailQueryIn

	headers       []maildom.Header
	headersErr    error
	headersCalls  int
	headersAcct   uuid.UUID
	headersMbox   string
	uidvalidity   uint32
	uidvalidErr   error
	uidvalidCalls int
	state         string
	stateErr      error
	stateCalls    int
}

func (f *fakeEmailQuerier) Query(_ context.Context, accountID uuid.UUID, in EmailQueryIn) (EmailQueryOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queryCalls = append(f.queryCalls, in)
	f.queryAccount = accountID
	return f.queryOut, f.queryErr
}

func (f *fakeEmailQuerier) SearchMatches(_ context.Context, _ uuid.UUID, in EmailQueryIn) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchCalls = append(f.searchCalls, in)
	return f.searchMatches, f.searchMatchesErr
}

func (f *fakeEmailQuerier) ListHeadersForThreading(_ context.Context, accountID uuid.UUID, mailboxID string) ([]maildom.Header, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headersCalls++
	f.headersAcct = accountID
	f.headersMbox = mailboxID
	return f.headers, f.headersErr
}

func (f *fakeEmailQuerier) MailboxUIDValidity(_ context.Context, _ uuid.UUID, _ string) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uidvalidCalls++
	return f.uidvalidity, f.uidvalidErr
}

func (f *fakeEmailQuerier) StateToken(_ context.Context, _ uuid.UUID, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateCalls++
	return f.state, f.stateErr
}

// emailSessionContext returns a context stamped with a session whose
// EmailAccountID is non-nil. Tests that exercise the unauthenticated
// or uuid.Nil branch use context.Background() / a custom session
// instead.
func emailSessionContext(t *testing.T) context.Context {
	t.Helper()
	return emailSessionContextForAccount(t, uuid.New())
}

func emailSessionContextForAccount(t *testing.T, accountID uuid.UUID) context.Context {
	t.Helper()
	return contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: accountID,
		OwnerEmail:     "user@example.com",
	})
}

func TestEmailQueryHappyPathFlat(t *testing.T) {
	q := &fakeEmailQuerier{
		queryOut: EmailQueryOut{
			IDs:   []string{"m:mbox-aaa:42:1", "m:mbox-aaa:42:2"},
			Total: 2,
		},
		state: "state-xyz",
	}
	cache := thread.NewCache(4)
	h := EmailQuery(q, cache)
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"limit":50}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body, ok := out.(EmailQueryOut)
	if !ok {
		t.Fatalf("expected EmailQueryOut, got %T", out)
	}
	if body.State != "state-xyz" {
		t.Fatalf("state mismatch: %q", body.State)
	}
	if len(body.IDs) != 2 {
		t.Fatalf("expected 2 ids, got %v", body.IDs)
	}
	if len(q.queryCalls) != 1 || q.queryCalls[0].Filter.InMailbox != "mbox-aaa" {
		t.Fatalf("query forwarding broken: %+v", q.queryCalls)
	}
	if q.queryAccount == uuid.Nil {
		t.Fatal("expected non-nil accountID forwarded to Query")
	}
	if q.headersCalls != 0 {
		t.Fatalf("flat query should not fetch headers, got %d calls", q.headersCalls)
	}
}

func TestEmailQueryPhase1FilterJSONCompatibility(t *testing.T) {
	attachmentFalse := false
	cases := []struct {
		name          string
		raw           json.RawMessage
		wantHasAttach *bool
	}{
		{
			name: "legacy fields omitted",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`),
		},
		{
			name: "legacy string fields explicitly empty",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","text":"","from":"","subject":""}}`),
		},
		{
			name:          "legacy attachment field explicitly false",
			raw:           json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","has_attachment":false}}`),
			wantHasAttach: &attachmentFalse,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var in EmailQueryIn
			if err := json.Unmarshal(tc.raw, &in); err != nil {
				t.Fatalf("unmarshal legacy Email/query payload: %v", err)
			}
			if in.Filter.InMailbox != "mbox-aaa" {
				t.Fatalf("in_mailbox = %q", in.Filter.InMailbox)
			}
			if in.Filter.Text != "" || in.Filter.From != "" || in.Filter.Subject != "" {
				t.Fatalf("legacy zero-value strings changed: %+v", in.Filter)
			}
			if tc.wantHasAttach == nil {
				if in.Filter.HasAttachment != nil {
					t.Fatalf("has_attachment = %v, want nil", *in.Filter.HasAttachment)
				}
			} else if in.Filter.HasAttachment == nil || *in.Filter.HasAttachment != *tc.wantHasAttach {
				t.Fatalf("has_attachment = %v, want %v", in.Filter.HasAttachment, *tc.wantHasAttach)
			}
			if in.Filter.To != "" || in.Filter.Cc != "" || in.Filter.Bcc != "" || in.Filter.Body != "" ||
				in.Filter.Before != nil || in.Filter.After != nil || in.Filter.Operator != "" || len(in.Filter.Conditions) != 0 {
				t.Fatalf("Phase 2 fields should stay zero for Phase 1 payload: %+v", in.Filter)
			}
			encoded, err := json.Marshal(in.Filter)
			if err != nil {
				t.Fatalf("marshal legacy filter: %v", err)
			}
			if strings.Contains(string(encoded), `"text"`) ||
				strings.Contains(string(encoded), `"from"`) ||
				strings.Contains(string(encoded), `"subject"`) {
				t.Fatalf("empty legacy strings should be omitted from JSON, got %s", encoded)
			}
			if tc.wantHasAttach == nil && strings.Contains(string(encoded), `"has_attachment"`) {
				t.Fatalf("omitted has_attachment should stay omitted in JSON, got %s", encoded)
			}
			if tc.wantHasAttach != nil && !strings.Contains(string(encoded), `"has_attachment":false`) {
				t.Fatalf("explicit false has_attachment should be preserved, got %s", encoded)
			}
		})
	}
}

func TestFilterDateFieldsDecodeRFC3339MidnightUTC(t *testing.T) {
	var in EmailQueryIn
	raw := json.RawMessage(`{
		"filter": {
			"in_mailbox": "mbox-aaa",
			"before": "2026-05-23T00:00:00Z",
			"after": "2026-05-23T00:00:00Z"
		}
	}`)
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatalf("unmarshal RFC3339 dates: %v", err)
	}
	want := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	if in.Filter.Before == nil || !in.Filter.Before.Equal(want) || in.Filter.Before.Nanosecond() != 0 {
		t.Fatalf("before = %v, want %v without sub-second precision", in.Filter.Before, want)
	}
	if in.Filter.After == nil || !in.Filter.After.Equal(want) || in.Filter.After.Nanosecond() != 0 {
		t.Fatalf("after = %v, want %v without sub-second precision", in.Filter.After, want)
	}
	out, err := json.Marshal(in.Filter)
	if err != nil {
		t.Fatalf("marshal filter dates: %v", err)
	}
	if !strings.Contains(string(out), `"before":"2026-05-23T00:00:00Z"`) ||
		!strings.Contains(string(out), `"after":"2026-05-23T00:00:00Z"`) {
		t.Fatalf("dates should round-trip as RFC3339 midnight UTC, got %s", out)
	}
}

func TestEmailQueryClampsLimit(t *testing.T) {
	q := &fakeEmailQuerier{state: "s"}
	h := EmailQuery(q, thread.NewCache(2))
	// Limit=0 collapses to the default of 50.
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if q.queryCalls[0].Limit != 50 {
		t.Fatalf("expected default 50, got %d", q.queryCalls[0].Limit)
	}
	// Limit above the ceiling collapses to the default too.
	_, err = h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"limit":9001}`))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if q.queryCalls[1].Limit != 50 {
		t.Fatalf("expected ceiling clamp to 50, got %d", q.queryCalls[1].Limit)
	}
}

func TestEmailQueryTooManySearchMatchesReturnsInvalidArguments(t *testing.T) {
	q := &fakeEmailQuerier{
		state:    "s",
		queryErr: ErrTooManySearchMatches,
	}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","subject":"invoice"},"limit":50}`))
	if err == nil {
		t.Fatal("expected too-many-search-matches error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalidArguments, got %v", err)
	}
	if p.Detail != SearchErrorTooManyMatches {
		t.Fatalf("detail=%q want %q", p.Detail, SearchErrorTooManyMatches)
	}
}

func TestEmailQueryCollapseThreadsUsesCache(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s1",
		uidvalidity: 99,
		headers: []maildom.Header{
			maildom.NewHeader(1, "<a@x>", "", nil, "Hello", "", "a@x"),
			maildom.NewHeader(2, "<b@x>", "<a@x>", []string{"<a@x>"}, "Re: Hello", "", "b@x"),
			maildom.NewHeader(3, "<c@x>", "", nil, "Other", "", "c@x"),
		},
	}
	cache := thread.NewCache(4)
	h := EmailQuery(q, cache)
	ctx := emailSessionContext(t)
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"collapse_threads":true,"limit":50}`)
	out1, err := h(ctx, raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body1 := out1.(EmailQueryOut)
	if body1.Total < 1 {
		t.Fatalf("expected at least one thread, got %d", body1.Total)
	}
	if len(body1.ThreadIDs) != int(body1.Total) {
		t.Fatalf("expected one thread_id per total, got %d ids vs %d total", len(body1.ThreadIDs), body1.Total)
	}
	for _, id := range body1.IDs {
		mb, uv, _, ok := parseFullEmailID(id)
		if !ok || mb != "mbox-aaa" || uv != 99 {
			t.Fatalf("malformed id %q (mb=%q uv=%d ok=%v)", id, mb, uv, ok)
		}
	}
	if q.headersCalls != 1 {
		t.Fatalf("expected 1 header fetch, got %d", q.headersCalls)
	}
	// Second call with the same state must hit the cache and skip
	// ListHeadersForThreading entirely.
	_, err = h(ctx, raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if q.headersCalls != 1 {
		t.Fatalf("expected cache hit on second call, got %d header fetches", q.headersCalls)
	}
	if q.uidvalidCalls != 2 {
		t.Fatalf("expected one uidvalidity lookup per request, got %d", q.uidvalidCalls)
	}
}

func TestEmailQueryCollapseThreadsSortsByNewestRepresentative(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s1",
		uidvalidity: 99,
		headers: []maildom.Header{
			maildom.NewHeader(1, "<old-root@x>", "", nil, "Old root", "Mon, 05 Jan 2026 10:00:00 +0000", "old@x"),
			maildom.NewHeader(2, "<old-reply@x>", "<old-root@x>", []string{"<old-root@x>"}, "Re: Old root", "Mon, 12 Jan 2026 10:00:00 +0000", "old@x"),
			maildom.NewHeader(3, "<middle@x>", "", nil, "Middle", "Sat, 10 Jan 2026 10:00:00 +0000", "middle@x"),
			maildom.NewHeader(4, "<older@x>", "", nil, "Older", "Thu, 08 Jan 2026 10:00:00 +0000", "older@x"),
		},
	}
	h := EmailQuery(q, thread.NewCache(4))
	raw := json.RawMessage(`{
		"filter":{"in_mailbox":"mbox-aaa"},
		"collapse_threads":true,
		"sort":[{"property":"received_at","is_ascending":false}],
		"limit":50
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body := out.(EmailQueryOut)
	if len(body.IDs) != 3 {
		t.Fatalf("expected 3 representative ids, got %v", body.IDs)
	}
	if got, want := body.IDs[0], "m:mbox-aaa:99:2"; got != want {
		t.Fatalf("newest collapsed thread first: got %q, want %q (all ids %v)", got, want, body.IDs)
	}
}

func TestEmailQueryCollapseThreadsWithFilterThreadsMatches(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s1",
		uidvalidity: 99,
		// Thread A = {1,2}; thread B = {3}. Only the reply (uid 2)
		// matches the search, so its thread collapses to uid 2 and the
		// unmatched standalone thread (uid 3) is dropped.
		searchMatches: []uint32{2},
		headers: []maildom.Header{
			maildom.NewHeader(1, "<a@x>", "", nil, "Hello", "", "a@x"),
			maildom.NewHeader(2, "<b@x>", "<a@x>", []string{"<a@x>"}, "Re: Hello", "", "b@x"),
			maildom.NewHeader(3, "<c@x>", "", nil, "Other", "", "c@x"),
		},
	}
	h := EmailQuery(q, thread.NewCache(4))
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","text":"needle"},"collapse_threads":true,"limit":50}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body := out.(EmailQueryOut)
	if body.Total != 1 {
		t.Fatalf("expected exactly the matching thread, got total=%d ids=%v", body.Total, body.IDs)
	}
	if len(body.IDs) != 1 || body.IDs[0] != "m:mbox-aaa:99:2" {
		t.Fatalf("representative must be the matched message uid 2, got %v", body.IDs)
	}
	if len(body.ThreadIDs) != 1 {
		t.Fatalf("expected one thread id, got %v", body.ThreadIDs)
	}
	if len(q.searchCalls) != 1 || q.searchCalls[0].Filter.Text != "needle" {
		t.Fatalf("filter not forwarded to SearchMatches: %+v", q.searchCalls)
	}
	if q.headersCalls != 1 {
		t.Fatalf("expected one threading header fetch, got %d", q.headersCalls)
	}
}

func TestEmailQueryCollapseThreadsWithFilterEmptyMatchesReturnsEmpty(t *testing.T) {
	q := &fakeEmailQuerier{state: "s1", uidvalidity: 99, searchMatches: []uint32{}}
	h := EmailQuery(q, thread.NewCache(4))
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","from":"nobody@example.com"},"collapse_threads":true,"limit":50}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body := out.(EmailQueryOut)
	if body.Total != 0 || len(body.IDs) != 0 {
		t.Fatalf("empty match set must yield no threads, got %+v", body)
	}
	if body.State != "s1" {
		t.Fatalf("state must still be returned, got %q", body.State)
	}
	if q.headersCalls != 0 {
		t.Fatalf("no match means no threading work, got %d header fetches", q.headersCalls)
	}
}

func TestEmailQueryCollapseThreadsWithFilterTooManyMatchesIsProblem(t *testing.T) {
	q := &fakeEmailQuerier{state: "s1", uidvalidity: 99, searchMatchesErr: ErrTooManySearchMatches}
	h := EmailQuery(q, thread.NewCache(4))
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","text":"a"},"collapse_threads":true}`)
	_, err := h(emailSessionContext(t), raw)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalidArguments, got %v", err)
	}
	if p.Detail != SearchErrorTooManyMatches {
		t.Fatalf("detail=%q want %q", p.Detail, SearchErrorTooManyMatches)
	}
}

func TestEmailQueryCollapseThreadsWithFilterSortsMatchedRepresentatives(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s1",
		uidvalidity: 99,
		// Two standalone threads both match; newest-first sort must put
		// the later-dated representative (uid 3) ahead of uid 1.
		searchMatches: []uint32{1, 3},
		headers: []maildom.Header{
			maildom.NewHeader(1, "<old@x>", "", nil, "Old", "Thu, 08 Jan 2026 10:00:00 +0000", "old@x"),
			maildom.NewHeader(2, "<mid@x>", "", nil, "Mid", "Sat, 10 Jan 2026 10:00:00 +0000", "mid@x"),
			maildom.NewHeader(3, "<new@x>", "", nil, "New", "Mon, 12 Jan 2026 10:00:00 +0000", "new@x"),
		},
	}
	h := EmailQuery(q, thread.NewCache(4))
	raw := json.RawMessage(`{
		"filter":{"in_mailbox":"mbox-aaa","text":"needle"},
		"collapse_threads":true,
		"sort":[{"property":"received_at","is_ascending":false}],
		"limit":50
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	body := out.(EmailQueryOut)
	if len(body.IDs) != 2 {
		t.Fatalf("expected 2 matched threads, got %v", body.IDs)
	}
	if body.IDs[0] != "m:mbox-aaa:99:3" || body.IDs[1] != "m:mbox-aaa:99:1" {
		t.Fatalf("newest matched representative must sort first, got %v", body.IDs)
	}
}

func TestEmailQueryCollapseCacheIsAccountScoped(t *testing.T) {
	accountA := uuid.New()
	accountB := uuid.New()
	q := &fakeEmailQuerier{
		state:       "same-state-token",
		uidvalidity: 99,
		headers: []maildom.Header{
			maildom.NewHeader(1, "<a@x>", "", nil, "Hello", "", "a@x"),
		},
	}
	cache := thread.NewCache(4)
	h := EmailQuery(q, cache)
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"collapse_threads":true}`)

	outA, err := h(emailSessionContextForAccount(t, accountA), raw)
	if err != nil {
		t.Fatalf("first account query: %v", err)
	}
	if got := outA.(EmailQueryOut).IDs[0]; got != "m:mbox-aaa:99:1" {
		t.Fatalf("first account id: got %q", got)
	}

	q.mu.Lock()
	q.headers = []maildom.Header{
		maildom.NewHeader(2, "<b@x>", "", nil, "Other", "", "b@x"),
	}
	q.mu.Unlock()
	outB, err := h(emailSessionContextForAccount(t, accountB), raw)
	if err != nil {
		t.Fatalf("second account query: %v", err)
	}
	if got := outB.(EmailQueryOut).IDs[0]; got != "m:mbox-aaa:99:2" {
		t.Fatalf("cache leaked first account result: got %q", got)
	}
	if q.headersCalls != 2 {
		t.Fatalf("expected separate header builds per account, got %d", q.headersCalls)
	}
}

func TestEmailQueryRejectsZeroUIDValidityForCollapse(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s",
		uidvalidity: 0, // server returned an unknown mailbox state token
		headers: []maildom.Header{
			maildom.NewHeader(1, "<a@x>", "", nil, "Hello", "", "a@x"),
		},
	}
	h := EmailQuery(q, thread.NewCache(2))
	raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"collapse_threads":true}`)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected error when uidvalidity is zero on collapse path")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailQueryMissingMailbox(t *testing.T) {
	q := &fakeEmailQuerier{}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{}}`))
	if err == nil {
		t.Fatal("expected error for missing mailbox")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
	if !strings.Contains(p.Detail, FilterErrorRootMailbox) {
		t.Fatalf("expected root mailbox filter code, got detail %q", p.Detail)
	}
	if q.stateCalls != 0 || len(q.queryCalls) != 0 {
		t.Fatalf("invalid filter should not reach querier, got state=%d query=%d", q.stateCalls, len(q.queryCalls))
	}
}

func TestEmailQueryRejectsInvalidFilterBeforeQuerier(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		code string
	}{
		{
			name: "nested mailbox",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","operator":"OR","conditions":[{"subject":"a"},{"in_mailbox":"mbox-other"}]}}`),
			code: FilterErrorNestedMailbox,
		},
		{
			name: "blank terminal",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","subject":"   "}}`),
			code: FilterErrorBlankTerm,
		},
		{
			name: "empty and",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","operator":"AND","conditions":[]}}`),
			code: FilterErrorAndChildren,
		},
		{
			name: "oversized term",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","subject":"` + strings.Repeat("a", MaxSearchTermBytes+1) + `"}}`),
			code: FilterErrorTermTooLong,
		},
		{
			name: "nested has attachment",
			raw:  json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa","operator":"AND","conditions":[{"subject":"a"},{"has_attachment":true}]}}`),
			code: FilterErrorNestedHasAttachment,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeEmailQuerier{state: "s"}
			h := EmailQuery(q, thread.NewCache(2))
			_, err := h(emailSessionContext(t), tc.raw)
			if err == nil {
				t.Fatal("expected invalid filter error")
			}
			var p *wmhttp.Problem
			if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
				t.Fatalf("expected 400 invalidArguments, got %v", err)
			}
			if !strings.Contains(p.Detail, tc.code) {
				t.Fatalf("expected filter code %q in detail %q", tc.code, p.Detail)
			}
			if q.stateCalls != 0 || len(q.queryCalls) != 0 || q.headersCalls != 0 {
				t.Fatalf("invalid filter should not reach querier, got state=%d query=%d headers=%d", q.stateCalls, len(q.queryCalls), q.headersCalls)
			}
		})
	}
}

// TestEmailQueryRejectsInvalidSortBeforeQuerier closes the cache-variant
// flood: an unknown property or an oversized comparator list used to
// pass through into the collapsed-thread cache key.
func TestEmailQueryRejectsInvalidSortBeforeQuerier(t *testing.T) {
	tooMany := `[` + strings.Repeat(`{"property":"subject"},`, maxEmailSortComparators) + `{"property":"from"}]`
	cases := []struct {
		name string
		sort string
		code string
	}{
		{name: "unknown property", sort: `[{"property":"x-random-1"}]`, code: sortErrorUnsupportedProperty},
		{name: "unknown secondary", sort: `[{"property":"received_at"},{"property":"size"}]`, code: sortErrorUnsupportedProperty},
		{name: "too many comparators", sort: tooMany, code: sortErrorTooManyComparators},
	}
	for _, tc := range cases {
		for _, collapse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/collapse=%t", tc.name, collapse), func(t *testing.T) {
				q := &fakeEmailQuerier{state: "s", uidvalidity: 99}
				h := EmailQuery(q, thread.NewCache(2))
				raw := json.RawMessage(fmt.Sprintf(`{"filter":{"in_mailbox":"mbox-aaa"},"collapse_threads":%t,"sort":%s}`, collapse, tc.sort))
				_, err := h(emailSessionContext(t), raw)
				var p *wmhttp.Problem
				if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
					t.Fatalf("expected 400 invalidArguments, got %v", err)
				}
				if p.Detail != tc.code {
					t.Fatalf("detail=%q want %q", p.Detail, tc.code)
				}
				if q.stateCalls != 0 || len(q.queryCalls) != 0 || q.headersCalls != 0 {
					t.Fatalf("invalid sort reached querier: state=%d query=%d headers=%d", q.stateCalls, len(q.queryCalls), q.headersCalls)
				}
			})
		}
	}
}

func TestEmailQueryAcceptsSupportedSortSpellings(t *testing.T) {
	for _, prop := range []string{"received_at", "receivedAt", "date", "from", "Subject"} {
		q := &fakeEmailQuerier{state: "s"}
		h := EmailQuery(q, thread.NewCache(2))
		raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"sort":[{"property":"` + prop + `"}]}`)
		if _, err := h(emailSessionContext(t), raw); err != nil {
			t.Fatalf("%s: %v", prop, err)
		}
	}
}

// TestEmailQueryCollapseCacheKeyIgnoresSecondarySort proves only the
// comparator that orders threads reaches the cache key, so varying the
// tail of the sort list cannot mint new cache entries.
func TestEmailQueryCollapseCacheKeyIgnoresSecondarySort(t *testing.T) {
	q := &fakeEmailQuerier{
		state:       "s1",
		uidvalidity: 99,
		headers: []maildom.Header{
			maildom.NewHeader(1, "<a@x>", "", nil, "Hello", "", "a@x"),
		},
	}
	h := EmailQuery(q, thread.NewCache(4))
	ctx := emailSessionContext(t)
	for _, tail := range []string{`{"property":"from"}`, `{"property":"subject","is_ascending":true}`} {
		raw := json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"},"collapse_threads":true,"sort":[{"property":"received_at"},` + tail + `]}`)
		if _, err := h(ctx, raw); err != nil {
			t.Fatalf("query: %v", err)
		}
	}
	if q.headersCalls != 1 {
		t.Fatalf("secondary comparators split the cache: %d header builds", q.headersCalls)
	}
}

func TestEmailQueryMissingSessionReturnsUnauthenticated(t *testing.T) {
	q := &fakeEmailQuerier{}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(context.Background(), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
	if q.stateCalls != 0 {
		t.Fatalf("missing session should not reach querier, got %d state calls", q.stateCalls)
	}
}

func TestEmailQueryRejectsNilAccountID(t *testing.T) {
	q := &fakeEmailQuerier{}
	h := EmailQuery(q, thread.NewCache(2))
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err == nil {
		t.Fatal("expected uuid.Nil rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if q.stateCalls != 0 {
		t.Fatalf("nil accountID should not reach querier, got %d state calls", q.stateCalls)
	}
}

func TestEmailQueryStateError(t *testing.T) {
	q := &fakeEmailQuerier{stateErr: errors.New("imap select failed")}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err == nil {
		t.Fatal("expected state error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailQueryRejectsEmptyStateToken(t *testing.T) {
	q := &fakeEmailQuerier{}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err == nil {
		t.Fatal("expected empty state token error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailQueryRejectsMalformedAdapterIDs(t *testing.T) {
	q := &fakeEmailQuerier{
		state: "s",
		queryOut: EmailQueryOut{
			IDs: []string{"m:mbox-aaa:42:1", "m:mbox-other:42:2"},
		},
	}
	h := EmailQuery(q, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`{"filter":{"in_mailbox":"mbox-aaa"}}`))
	if err == nil {
		t.Fatal("expected malformed adapter id error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailQueryBadJSON(t *testing.T) {
	h := EmailQuery(&fakeEmailQuerier{}, thread.NewCache(2))
	_, err := h(emailSessionContext(t), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

// fakeEmailFetcher records every FetchMessage call so the test can
// verify that parsed (mailbox, uid, uidvalidity) triples reach the
// production fetcher unchanged. fetchErrIDs simulates per-id failures
// by returning an error when the (mailbox,uid) combination matches.
type fakeEmailFetcher struct {
	mu         sync.Mutex
	state      string
	stateErr   error
	calls      []fetchCall
	respByUID  map[uint32]map[string]any
	errByUID   map[uint32]error
	stateCalls int
	acct       uuid.UUID
}

type fetchCall struct {
	Mailbox     string
	UID         uint32
	UIDValidity uint32
	Properties  []string
}

func (f *fakeEmailFetcher) FetchMessage(_ context.Context, accountID uuid.UUID, mb string, uid, uv uint32, props []string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acct = accountID
	f.calls = append(f.calls, fetchCall{Mailbox: mb, UID: uid, UIDValidity: uv, Properties: append([]string(nil), props...)})
	if err, ok := f.errByUID[uid]; ok {
		return nil, err
	}
	if resp, ok := f.respByUID[uid]; ok {
		return resp, nil
	}
	return map[string]any{"id": "m:" + mb + ":" + uintToStr(uv) + ":" + uintToStr(uid)}, nil
}

func (f *fakeEmailFetcher) StateToken(_ context.Context, _ uuid.UUID, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateCalls++
	return f.state, f.stateErr
}

func TestEmailGetHappyPath(t *testing.T) {
	f := &fakeEmailFetcher{
		state:     "state-2",
		respByUID: map[uint32]map[string]any{1: {"id": "m:mbox-a:42:1", "subject": "hi"}},
	}
	h := EmailGet(f)
	raw := json.RawMessage(`{"ids":["m:mbox-a:42:1"],"properties":["subject"]}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, ok := out.(EmailGetOut)
	if !ok {
		t.Fatalf("expected EmailGetOut, got %T", out)
	}
	if len(body.List) != 1 || body.List[0]["subject"] != "hi" {
		t.Fatalf("unexpected list: %+v", body.List)
	}
	if len(body.NotFound) != 0 {
		t.Fatalf("expected empty NotFound, got %v", body.NotFound)
	}
	if body.State != "state-2" {
		t.Fatalf("expected state in response, got %q", body.State)
	}
	if len(f.calls) != 1 || f.calls[0].UID != 1 || f.calls[0].UIDValidity != 42 || f.calls[0].Mailbox != "mbox-a" {
		t.Fatalf("fetcher call shape broken: %+v", f.calls)
	}
}

func TestEmailGetInvalidIDLandsInNotFound(t *testing.T) {
	f := &fakeEmailFetcher{state: "s"}
	h := EmailGet(f)
	raw := json.RawMessage(`{"ids":["not-an-id","m:mbox-a:0:1","m:mbox-b:42:7"]}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(EmailGetOut)
	if len(body.NotFound) != 2 {
		t.Fatalf("expected 2 not_found entries (bad prefix + zero uidvalidity), got %v", body.NotFound)
	}
	if len(body.List) != 1 {
		t.Fatalf("expected 1 fetched message, got %d", len(body.List))
	}
	if len(f.calls) != 1 {
		t.Fatalf("expected fetcher called once for the valid id, got %d", len(f.calls))
	}
}

func TestEmailGetFetchFailureLandsInNotFound(t *testing.T) {
	f := &fakeEmailFetcher{
		errByUID: map[uint32]error{7: errors.New("imap EXPUNGE removed message")},
		state:    "s",
	}
	h := EmailGet(f)
	out, err := h(emailSessionContext(t), json.RawMessage(`{"ids":["m:mbox-b:42:7"]}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(EmailGetOut)
	if len(body.NotFound) != 1 || body.NotFound[0] != "m:mbox-b:42:7" {
		t.Fatalf("expected single not_found entry, got %v", body.NotFound)
	}
}

func TestEmailGetStateErrorReturnsProblem(t *testing.T) {
	f := &fakeEmailFetcher{
		respByUID: map[uint32]map[string]any{1: {"id": "m:mbox-a:42:1"}},
		stateErr:  errors.New("state unavailable"),
	}
	h := EmailGet(f)
	_, err := h(emailSessionContext(t), json.RawMessage(`{"ids":["m:mbox-a:42:1"]}`))
	if err == nil {
		t.Fatal("expected state-token error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailGetMissingSession(t *testing.T) {
	h := EmailGet(&fakeEmailFetcher{})
	_, err := h(context.Background(), json.RawMessage(`{"ids":["m:mbox-a:1:1"]}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

// fakeFlagger records every flag/move/delete call. errByOp lets a test
// inject failures for a specific op so the not_updated / not_destroyed
// branches can be covered. panicOnUID triggers an intentional panic
// inside SetFlag to verify EmailSet's defer/recover guard.
type fakeFlagger struct {
	mu          sync.Mutex
	flagCalls   []flagCall
	moveCalls   []moveCall
	deleteCalls []deleteCall
	errByOp     map[string]error
	panicOnUID  uint32
}

type flagCall struct {
	Mailbox     string
	UID         uint32
	UIDValidity uint32
	Flag        string
	Value       bool
}

type moveCall struct {
	From        string
	UID         uint32
	UIDValidity uint32
	To          string
}

type deleteCall struct {
	Mailbox     string
	UID         uint32
	UIDValidity uint32
	Permanent   bool
}

func (f *fakeFlagger) SetFlag(_ context.Context, _ uuid.UUID, mb string, uid, uidvalidity uint32, flag string, value bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicOnUID == uid {
		panic("test panic in SetFlag")
	}
	f.flagCalls = append(f.flagCalls, flagCall{Mailbox: mb, UID: uid, UIDValidity: uidvalidity, Flag: flag, Value: value})
	if err, ok := f.errByOp["flag:"+flag]; ok {
		return err
	}
	return nil
}

func (f *fakeFlagger) Move(_ context.Context, _ uuid.UUID, from string, uid, uidvalidity uint32, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moveCalls = append(f.moveCalls, moveCall{From: from, UID: uid, UIDValidity: uidvalidity, To: to})
	if err, ok := f.errByOp["move"]; ok {
		return err
	}
	return nil
}

func (f *fakeFlagger) Delete(_ context.Context, _ uuid.UUID, mb string, uid, uidvalidity uint32, permanent bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, deleteCall{Mailbox: mb, UID: uid, UIDValidity: uidvalidity, Permanent: permanent})
	if err, ok := f.errByOp["delete"]; ok {
		return err
	}
	return nil
}

func TestEmailSetUpdateAndDestroyHappyPath(t *testing.T) {
	f := &fakeFlagger{}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": true}}
		},
		"destroy": ["m:mbox-a:42:2"]
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body, ok := out.(EmailSetOut)
	if !ok {
		t.Fatalf("expected EmailSetOut, got %T", out)
	}
	if len(body.Updated) != 1 || body.Updated[0] != "m:mbox-a:42:1" {
		t.Fatalf("expected updated[0]=m:mbox-a:42:1, got %v", body.Updated)
	}
	if len(body.Destroyed) != 1 || body.Destroyed[0] != "m:mbox-a:42:2" {
		t.Fatalf("expected destroyed[0]=m:mbox-a:42:2, got %v", body.Destroyed)
	}
	if len(body.NotUpdated) != 0 || len(body.NotDestroyed) != 0 {
		t.Fatalf("expected empty failure maps, got %+v / %+v", body.NotUpdated, body.NotDestroyed)
	}
	if len(f.flagCalls) != 1 || f.flagCalls[0].Flag != `\Seen` || !f.flagCalls[0].Value || f.flagCalls[0].UIDValidity != 42 {
		t.Fatalf("flag call shape broken: %+v", f.flagCalls)
	}
	if len(f.deleteCalls) != 1 || f.deleteCalls[0].UID != 2 || f.deleteCalls[0].UIDValidity != 42 {
		t.Fatalf("delete call shape broken: %+v", f.deleteCalls)
	}
}

func TestEmailSetInvalidIDRoutesToNotUpdated(t *testing.T) {
	f := &fakeFlagger{}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {"bogus": {"keywords": {"\\Seen": true}}},
		"destroy": ["also-bogus"]
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 0 || len(body.Destroyed) != 0 {
		t.Fatalf("expected nothing applied, got updated=%v destroyed=%v", body.Updated, body.Destroyed)
	}
	if got := body.NotUpdated["bogus"]; got["type"] != "invalidId" {
		t.Fatalf("expected invalidId problem, got %+v", got)
	}
	if got := body.NotDestroyed["also-bogus"]; got["type"] != "invalidId" {
		t.Fatalf("expected invalidId destroy problem, got %+v", got)
	}
}

func TestEmailSetPartialFailureIsolated(t *testing.T) {
	// One id flips a flag cleanly; another flips a flag that the flagger
	// rejects. Only the failing id should land in not_updated.
	f := &fakeFlagger{errByOp: map[string]error{"flag:\\Flagged": errors.New("imap rejected")}}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": true}},
			"m:mbox-a:42:2": {"keywords": {"\\Flagged": true}}
		}
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 1 || body.Updated[0] != "m:mbox-a:42:1" {
		t.Fatalf("expected only the seen-flag id to succeed, got %v", body.Updated)
	}
	got, ok := body.NotUpdated["m:mbox-a:42:2"]
	if !ok || got["type"] != "imapError" || !strings.Contains(got["detail"].(string), "rejected") {
		t.Fatalf("expected imapError on flagged id, got %+v", body.NotUpdated)
	}
}

func TestEmailSetRecoversFromFlaggerPanic(t *testing.T) {
	// A flagger panic on one id must not tear down the rest of the
	// batch -- the panicking id lands in not_updated and the next id
	// keeps going.
	f := &fakeFlagger{panicOnUID: 1}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": true}},
			"m:mbox-a:42:2": {"keywords": {"\\Seen": true}}
		}
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 1 || body.Updated[0] != "m:mbox-a:42:2" {
		t.Fatalf("expected the non-panicking id to succeed, got updated=%v", body.Updated)
	}
	got, ok := body.NotUpdated["m:mbox-a:42:1"]
	if !ok || got["type"] != "internalError" {
		t.Fatalf("expected internalError on panicking id, got %+v", body.NotUpdated)
	}
}

func TestEmailSetMoveAppliedAfterFlags(t *testing.T) {
	f := &fakeFlagger{}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": true}, "mailbox_ids": "mbox-b"}
		}
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 1 {
		t.Fatalf("expected id updated, got %v not_updated=%v", body.Updated, body.NotUpdated)
	}
	if len(f.moveCalls) != 1 || f.moveCalls[0].To != "mbox-b" || f.moveCalls[0].From != "mbox-a" || f.moveCalls[0].UIDValidity != 42 {
		t.Fatalf("expected move from mbox-a to mbox-b, got %+v", f.moveCalls)
	}
}

func TestEmailSetRejectsMalformedPatchValues(t *testing.T) {
	f := &fakeFlagger{}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": "true"}},
			"m:mbox-a:42:2": {"keywords": {"\\Deleted": true}},
			"m:mbox-a:42:3": {"mailbox_ids": "raw/inbox"}
		}
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 0 {
		t.Fatalf("expected malformed patches to fail, got updated=%v", body.Updated)
	}
	for _, id := range []string{"m:mbox-a:42:1", "m:mbox-a:42:2", "m:mbox-a:42:3"} {
		if got := body.NotUpdated[id]; got["type"] != "invalidPatch" {
			t.Fatalf("expected invalidPatch for %s, got %+v", id, got)
		}
	}
	if len(f.flagCalls) != 0 || len(f.moveCalls) != 0 {
		t.Fatalf("malformed patches must not reach flagger, got flags=%+v moves=%+v", f.flagCalls, f.moveCalls)
	}
}

func TestEmailSetValidatesWholePatchBeforeApplying(t *testing.T) {
	f := &fakeFlagger{}
	h := EmailSet(f)
	raw := json.RawMessage(`{
		"update": {
			"m:mbox-a:42:1": {"keywords": {"\\Seen": true}, "mailbox_ids": "raw/inbox"}
		}
	}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(EmailSetOut)
	if len(body.Updated) != 0 {
		t.Fatalf("expected invalid patch to reject the whole update, got updated=%v", body.Updated)
	}
	got := body.NotUpdated["m:mbox-a:42:1"]
	if got["type"] != "invalidPatch" {
		t.Fatalf("expected invalidPatch, got %+v", got)
	}
	if len(f.flagCalls) != 0 || len(f.moveCalls) != 0 {
		t.Fatalf("invalid mailbox_ids must reject before mutation, got flags=%+v moves=%+v", f.flagCalls, f.moveCalls)
	}
}

func TestEmailSetRejectsUnsupportedPatchKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
	}{
		{
			name: "valid operation with unsupported key",
			raw:  json.RawMessage(`{"update":{"m:mbox-a:42:1":{"keywords":{"\\Seen":true},"mailboxIds":"mbox-b"}}}`),
		},
		{
			name: "only unsupported key",
			raw:  json.RawMessage(`{"update":{"m:mbox-a:42:1":{"mailboxIds":"mbox-b"}}}`),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeFlagger{}
			h := EmailSet(f)
			out, err := h(emailSessionContext(t), tc.raw)
			if err != nil {
				t.Fatalf("set: %v", err)
			}
			body := out.(EmailSetOut)
			if len(body.Updated) != 0 {
				t.Fatalf("expected unsupported key to reject update, got updated=%v", body.Updated)
			}
			got := body.NotUpdated["m:mbox-a:42:1"]
			if got["type"] != "invalidPatch" {
				t.Fatalf("expected invalidPatch, got %+v", got)
			}
			detail, ok := got["detail"].(string)
			if !ok || !strings.Contains(detail, "mailboxIds") {
				t.Fatalf("expected detail to name mailboxIds, got %+v", got)
			}
			if len(f.flagCalls) != 0 || len(f.moveCalls) != 0 {
				t.Fatalf("unsupported key must reject before mutation, got flags=%+v moves=%+v", f.flagCalls, f.moveCalls)
			}
		})
	}
}

func TestEmailSetRejectsPatchWithoutSupportedOperation(t *testing.T) {
	cases := []struct {
		name  string
		patch string
	}{
		{name: "empty object", patch: `{}`},
		{name: "null", patch: `null`},
		{name: "unknown key", patch: `{"colors":{"red":true}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeFlagger{}
			h := EmailSet(f)
			raw := json.RawMessage(`{"update":{"m:mbox-a:42:1":` + tc.patch + `}}`)
			out, err := h(emailSessionContext(t), raw)
			if err != nil {
				t.Fatalf("set: %v", err)
			}
			body := out.(EmailSetOut)
			if len(body.Updated) != 0 {
				t.Fatalf("expected unsupported patch to fail, got updated=%v", body.Updated)
			}
			got := body.NotUpdated["m:mbox-a:42:1"]
			if got["type"] != "invalidPatch" {
				t.Fatalf("expected invalidPatch, got %+v", got)
			}
			if len(f.flagCalls) != 0 || len(f.moveCalls) != 0 {
				t.Fatalf("unsupported patch must not mutate, got flags=%+v moves=%+v", f.flagCalls, f.moveCalls)
			}
		})
	}
}

func TestEmailSetMissingSession(t *testing.T) {
	h := EmailSet(&fakeFlagger{})
	_, err := h(context.Background(), json.RawMessage(`{"update":{}}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

// fakeSender records every send and lets a test inject an error to
// exercise the failure branch. The returned email_id mirrors what a
// production Sender would emit after the Sent-folder APPEND.
type fakeSender struct {
	mu      sync.Mutex
	calls   []sendCall
	err     error
	sentAt  int64
	emailID string
}

type sendCall struct {
	AccountID  uuid.UUID
	IdentityID uuid.UUID
	Msg        SendMessage
}

func (f *fakeSender) Send(_ context.Context, accountID, identityID uuid.UUID, msg SendMessage) (int64, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sendCall{AccountID: accountID, IdentityID: identityID, Msg: msg})
	if f.err != nil {
		return f.sentAt, "", f.err
	}
	return f.sentAt, f.emailID, nil
}

type mutatingSender struct{}

func (*mutatingSender) Send(_ context.Context, _, _ uuid.UUID, msg SendMessage) (int64, string, error) {
	if len(msg.Bcc) > 0 {
		if len(msg.To) > 0 {
			msg.To[0] = msg.Bcc[0]
		}
		if len(msg.Cc) > 0 {
			msg.Cc[0] = msg.Bcc[0]
		}
	}
	return 1, "m:mbox-sent:1:1", nil
}

// fakeIdentityGetter answers IdentityGet with a fixed boolean. The
// production adapter wraps identity.Service.Get; the boolean is the
// only thing Email/send actually consumes.
type fakeIdentityGetter struct {
	mu    sync.Mutex
	calls []uuid.UUID
	owned bool
	err   error
}

func (f *fakeIdentityGetter) IdentityGet(_ context.Context, _ uuid.UUID, id uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, id)
	return f.owned, f.err
}

// fakeAttachOwnership answers BlobOwnedBy with a per-blob boolean.
// Tests can mark a specific blob as not-owned to exercise the reject
// branch without breaking the rest of the payload.
type fakeAttachOwnership struct {
	mu    sync.Mutex
	owned map[uuid.UUID]bool
	err   error
	calls []uuid.UUID
}

func (f *fakeAttachOwnership) BlobOwnedBy(_ context.Context, _ uuid.UUID, blob uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, blob)
	if f.err != nil {
		return false, f.err
	}
	v, ok := f.owned[blob]
	return v && ok, nil
}

func TestEmailSendHappyPath(t *testing.T) {
	identityID := uuid.New()
	blob := uuid.New()
	deps := EmailSendDeps{
		Sender:      &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{owned: map[uuid.UUID]bool{blob: true}},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"cc":          []string{"\"Bob\" <bob@example.com>"},
		"subject":     "hi",
		"body_text":   "hello",
		"attachments": []map[string]any{{"blob_id": blob.String(), "filename": "f.txt", "mime": "text/plain"}},
	}
	raw, _ := json.Marshal(payload)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	body, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("expected map response, got %T", out)
	}
	if body["email_id"] != "m:mbox-sent:99:5" {
		t.Fatalf("expected email_id forwarded, got %v", body["email_id"])
	}
	if sender := deps.Sender.(*fakeSender); len(sender.calls) != 1 || sender.calls[0].IdentityID != identityID {
		t.Fatalf("sender call shape broken: %+v", sender.calls)
	}
}

// The message is out when only its Sent copy failed. An error here would make
// the user send it again.
func TestEmailSendReportsMissingSentCopy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		saved bool
	}{
		{"copy not saved", ErrSentCopyNotSaved, false},
		{"copy saved without a known id", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fakeRecipientRecorder{}
			h := EmailSend(EmailSendDeps{
				Sender:     &fakeSender{sentAt: 1234567890, err: tc.err},
				Identities: &fakeIdentityGetter{owned: true},
				Recorder:   rec,
			})
			out, err := h(emailSessionContext(t), json.RawMessage(
				`{"identity_id":"`+uuid.NewString()+`","to":["alice@example.com"],"subject":"hi"}`))
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			body := out.(map[string]any)
			if body["sent_copy_saved"] != tc.saved || body["sent_at"] != int64(1234567890) || body["email_id"] != "" {
				t.Fatalf("response = %v", body)
			}
			if len(rec.calls) != 1 {
				t.Fatalf("recipients recorded %d times, want 1", len(rec.calls))
			}
		})
	}
}

func TestEmailSendForwardsOpenPGPFlagsAndEmptyHTML(t *testing.T) {
	identityID := uuid.New()
	sender := &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"}
	deps := EmailSendDeps{
		Sender:     sender,
		Identities: &fakeIdentityGetter{owned: true},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id":     identityID.String(),
		"to":              []string{"alice@example.com"},
		"subject":         "pgp",
		"body_html":       "",
		"body_text":       "-----BEGIN PGP MESSAGE-----\n...",
		"sign_openpgp":    true,
		"encrypt_openpgp": true,
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("sender calls=%d", len(sender.calls))
	}
	msg := sender.calls[0].Msg
	if msg.BodyHTML != "" || msg.BodyText != "-----BEGIN PGP MESSAGE-----\n..." {
		t.Fatalf("body forwarded incorrectly: html=%q text=%q", msg.BodyHTML, msg.BodyText)
	}
	if !msg.SignOpenpgp || !msg.EncryptOpenpgp {
		t.Fatalf("openpgp flags not forwarded: %+v", msg)
	}
}

func TestEmailSendMapsCryptoRefusalsToProblems(t *testing.T) {
	cases := []struct {
		name       string
		senderErr  error
		wantDetail string
	}{
		{"smime unavailable", ErrSmimeSigningUnavailable, "smime_signing_unavailable"},
		{"body not armored", ErrOpenpgpBodyNotArmored, "openpgp_body_not_armored"},
		{"encrypt with attachments", ErrOpenpgpEncryptWithAttachments, "openpgp_encrypt_attachments_unsupported"},
		{"encrypt unavailable", ErrOpenpgpEncryptUnavailable, "openpgp_encrypt_unavailable"},
		{"no recipient key", ErrOpenpgpNoRecipientKey, "openpgp_no_recipient_key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := EmailSendDeps{
				Sender:     &fakeSender{err: tc.senderErr},
				Identities: &fakeIdentityGetter{owned: true},
			}
			h := EmailSend(deps)
			payload := map[string]any{
				"identity_id": uuid.New().String(),
				"to":          []string{"alice@example.com"},
				"subject":     "x",
				"body_text":   "y",
			}
			raw, _ := json.Marshal(payload)
			_, err := h(emailSessionContext(t), raw)
			var p *wmhttp.Problem
			if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
				t.Fatalf("want 400 invalidArguments problem, got %#v", err)
			}
			if p.Detail != tc.wantDetail {
				t.Fatalf("detail=%q, want %q", p.Detail, tc.wantDetail)
			}
		})
	}
}

func TestEmailSendForwardsRequestReceipt(t *testing.T) {
	identityID := uuid.New()
	sender := &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"}
	deps := EmailSendDeps{
		Sender:     sender,
		Identities: &fakeIdentityGetter{owned: true},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id":     identityID.String(),
		"to":              []string{"alice@example.com"},
		"subject":         "please confirm",
		"body_text":       "did you read this?",
		"request_receipt": true,
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("sender calls=%d", len(sender.calls))
	}
	if !sender.calls[0].Msg.RequestReceipt {
		t.Fatalf("request_receipt not forwarded: %+v", sender.calls[0].Msg)
	}
}

func TestEmailSendDefaultsRequestReceiptOff(t *testing.T) {
	identityID := uuid.New()
	sender := &fakeSender{sentAt: 1, emailID: "m:mbox-sent:99:5"}
	h := EmailSend(EmailSendDeps{Sender: sender, Identities: &fakeIdentityGetter{owned: true}})
	raw, _ := json.Marshal(map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"subject":     "hi",
		"body_text":   "no receipt",
	})
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	if sender.calls[0].Msg.RequestReceipt {
		t.Fatal("request_receipt should default to false")
	}
}

func TestEmailSendAcceptsAgentHashAttachment(t *testing.T) {
	identityID := uuid.New()
	sha := strings.Repeat("a", 64)
	deps := EmailSendDeps{
		Sender:          &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
		Identities:      &fakeIdentityGetter{owned: true},
		HashAttachments: true,
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
		"attachments": []map[string]any{{
			"sha256":   strings.ToUpper(sha),
			"filename": "f.txt",
			"mime":     "text/plain",
			"size":     3,
		}},
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	sender := deps.Sender.(*fakeSender)
	if len(sender.calls) != 1 || len(sender.calls[0].Msg.Attachments) != 1 {
		t.Fatalf("sender call shape broken: %+v", sender.calls)
	}
	got := sender.calls[0].Msg.Attachments[0]
	if got.SHA256 != sha || got.BlobID != uuid.Nil || got.Size != 3 {
		t.Fatalf("attachment = %+v", got)
	}
}

func TestEmailSendRejectsBlobAttachmentWhenHashAttachmentsEnabled(t *testing.T) {
	identityID := uuid.New()
	deps := EmailSendDeps{
		Sender:          &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
		Identities:      &fakeIdentityGetter{owned: true},
		HashAttachments: true,
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
		"attachments": []map[string]any{{"blob_id": uuid.New().String()}},
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected blob attachment rejection")
	}
	var problem *wmhttp.Problem
	if !errors.As(err, &problem) || problem.Title != "blob attachments are not enabled" {
		t.Fatalf("problem=%+v err=%v", problem, err)
	}
}

func TestEmailSendRejectsHashAttachmentWhenDisabled(t *testing.T) {
	identityID := uuid.New()
	deps := EmailSendDeps{
		Sender:      &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{owned: map[uuid.UUID]bool{}},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
		"attachments": []map[string]any{{
			"sha256":   strings.Repeat("a", 64),
			"filename": "f.txt",
			"mime":     "text/plain",
		}},
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected hash attachment rejection")
	}
	var problem *wmhttp.Problem
	if !errors.As(err, &problem) || problem.Title != "hash attachments are not enabled" {
		t.Fatalf("err=%v", err)
	}
}

type fakeRecipientRecorder struct {
	calls [][]string
}

func (f *fakeRecipientRecorder) RecordSentRecipients(_ context.Context, _ uuid.UUID, addresses []string) {
	f.calls = append(f.calls, append([]string{}, addresses...))
}

func TestEmailSendRecordsToCcButNeverBcc(t *testing.T) {
	identityID := uuid.New()
	rec := &fakeRecipientRecorder{}
	deps := EmailSendDeps{
		Sender:      &fakeSender{sentAt: 1, emailID: "m:mbox-sent:1:1"},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{},
		Recorder:    rec,
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"cc":          []string{"Bob <bob@example.com>"},
		"bcc":         []string{"hidden@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("recorder calls: %+v", rec.calls)
	}
	got := rec.calls[0]
	want := []string{"alice@example.com", "Bob <bob@example.com>"}
	if len(got) != len(want) {
		t.Fatalf("recorder addresses len=%d want %d (%v)", len(got), len(want), got)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("recorder addresses[%d]=%q want %q", i, got[i], want[i])
		}
	}
	for _, addr := range got {
		if addr == "hidden@example.com" {
			t.Fatal("bcc must never be recorded")
		}
	}
}

func TestEmailSendRecorderUsesPreSendToCcSnapshot(t *testing.T) {
	identityID := uuid.New()
	rec := &fakeRecipientRecorder{}
	deps := EmailSendDeps{
		Sender:      &mutatingSender{},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{},
		Recorder:    rec,
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"cc":          []string{"copy@example.com"},
		"bcc":         []string{"hidden@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("recorder calls: %+v", rec.calls)
	}
	want := []string{"alice@example.com", "copy@example.com"}
	got := rec.calls[0]
	if len(got) != len(want) {
		t.Fatalf("recorder addresses len=%d want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("recorder addresses[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

func TestEmailSendDoesNotRecordOnSenderError(t *testing.T) {
	identityID := uuid.New()
	rec := &fakeRecipientRecorder{}
	deps := EmailSendDeps{
		Sender:      &fakeSender{err: errors.New("smtp dropped")},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{},
		Recorder:    rec,
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"subject":     "hi",
		"body_text":   "hello",
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err == nil {
		t.Fatal("expected sender error to propagate")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("recorder must not fire on failed send: %+v", rec.calls)
	}
}

func TestEmailSendAllowsCcAndBccOnlyRecipients(t *testing.T) {
	cases := []struct {
		name string
		cc   []string
		bcc  []string
	}{
		{name: "cc only", cc: []string{"copy@example.com"}},
		{name: "bcc only", bcc: []string{"blind@example.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := EmailSendDeps{
				Sender:      &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
				Identities:  &fakeIdentityGetter{owned: true},
				Attachments: &fakeAttachOwnership{},
			}
			h := EmailSend(deps)
			payload := map[string]any{
				"identity_id": uuid.New().String(),
				"cc":          tc.cc,
				"bcc":         tc.bcc,
				"subject":     "hi",
			}
			raw, _ := json.Marshal(payload)
			if _, err := h(emailSessionContext(t), raw); err != nil {
				t.Fatalf("send: %v", err)
			}
			calls := deps.Sender.(*fakeSender).calls
			if len(calls) != 1 {
				t.Fatalf("expected one send, got %d", len(calls))
			}
			if len(calls[0].Msg.To) != 0 || len(calls[0].Msg.Cc) != len(tc.cc) || len(calls[0].Msg.Bcc) != len(tc.bcc) {
				t.Fatalf("recipient forwarding broken: %+v", calls[0].Msg)
			}
		})
	}
}

func TestEmailSendRejectsInvalidAddress(t *testing.T) {
	cases := []struct {
		name string
		addr string
	}{
		{name: "parse failure", addr: "not-an-email"},
		{name: "empty", addr: ""},
		{name: "control only", addr: "\r\n"},
		{name: "header injection", addr: "alice@example.com\r\nBcc: evil@x"},
		{name: "whitespace only", addr: "   "},
		{name: "address group with multiple recipients", addr: "List: alice@example.com, bob@example.com;"},
		{name: "address group with one recipient", addr: "List: alice@example.com;"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := EmailSendDeps{
				Sender:      &fakeSender{},
				Identities:  &fakeIdentityGetter{owned: true},
				Attachments: &fakeAttachOwnership{},
			}
			h := EmailSend(deps)
			payload := map[string]any{
				"identity_id": uuid.New().String(),
				"to":          []string{tc.addr},
				"subject":     "hi",
			}
			raw, _ := json.Marshal(payload)
			_, err := h(emailSessionContext(t), raw)
			if err == nil {
				t.Fatal("expected invalid-address error")
			}
			var p *wmhttp.Problem
			if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
				t.Fatalf("expected 400 invalidArguments, got %v", err)
			}
			if calls := deps.Sender.(*fakeSender).calls; len(calls) != 0 {
				t.Fatalf("sender must not run on invalid address, got %d calls", len(calls))
			}
		})
	}
}

func TestEmailSendRejectsUnsafeHeaderInputs(t *testing.T) {
	deps := EmailSendDeps{
		Sender:      &fakeSender{},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": uuid.New().String(),
		"to":          []string{"alice@example.com"},
		"in_reply_to": "<a@example.com>\r\nBcc: victim@example.com",
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected unsafe-header error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalidArguments, got %v", err)
	}
	if calls := deps.Sender.(*fakeSender).calls; len(calls) != 0 {
		t.Fatalf("sender must not run on unsafe header input, got %d calls", len(calls))
	}
}

func TestEmailSendRejectsUnsafeAttachmentMIME(t *testing.T) {
	cases := []struct {
		name string
		mime string
	}{
		{name: "header injection", mime: "text/plain\r\nX-Injected: yes"},
		{name: "control only", mime: "\r\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blob := uuid.New()
			deps := EmailSendDeps{
				Sender:      &fakeSender{},
				Identities:  &fakeIdentityGetter{owned: true},
				Attachments: &fakeAttachOwnership{owned: map[uuid.UUID]bool{blob: true}},
			}
			h := EmailSend(deps)
			payload := map[string]any{
				"identity_id": uuid.New().String(),
				"to":          []string{"alice@example.com"},
				"attachments": []map[string]any{{
					"blob_id":  blob.String(),
					"filename": "invoice.txt",
					"mime":     tc.mime,
				}},
			}
			raw, _ := json.Marshal(payload)
			_, err := h(emailSessionContext(t), raw)
			if err == nil {
				t.Fatal("expected invalid-mime error")
			}
			var p *wmhttp.Problem
			if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
				t.Fatalf("expected 400 invalidArguments, got %v", err)
			}
			if calls := deps.Attachments.(*fakeAttachOwnership).calls; len(calls) != 0 {
				t.Fatalf("attachment ownership must not run on malformed MIME, got %d calls", len(calls))
			}
		})
	}
}

func TestEmailSendNormalizesWhitespaceOnlyAttachmentMIME(t *testing.T) {
	identityID := uuid.New()
	blob := uuid.New()
	deps := EmailSendDeps{
		Sender:      &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:99:5"},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{owned: map[uuid.UUID]bool{blob: true}},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": identityID.String(),
		"to":          []string{"alice@example.com"},
		"attachments": []map[string]any{{
			"blob_id":  blob.String(),
			"filename": "invoice.txt",
			"mime":     "   ",
		}},
	}
	raw, _ := json.Marshal(payload)
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("send: %v", err)
	}
	calls := deps.Sender.(*fakeSender).calls
	if len(calls) != 1 {
		t.Fatalf("expected one send, got %d", len(calls))
	}
	if got := calls[0].Msg.Attachments[0].MIME; got != "" {
		t.Fatalf("expected whitespace-only MIME to normalize empty, got %q", got)
	}
}

func TestEmailSendRejectsUnownedIdentity(t *testing.T) {
	deps := EmailSendDeps{
		Sender:      &fakeSender{},
		Identities:  &fakeIdentityGetter{owned: false},
		Attachments: &fakeAttachOwnership{},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": uuid.New().String(),
		"to":          []string{"alice@example.com"},
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected unowned-identity error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestEmailSendRejectsUnownedAttachment(t *testing.T) {
	blob := uuid.New()
	deps := EmailSendDeps{
		Sender:      &fakeSender{},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{owned: map[uuid.UUID]bool{blob: false}},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": uuid.New().String(),
		"to":          []string{"alice@example.com"},
		"attachments": []map[string]any{{"blob_id": blob.String()}},
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected unowned-attachment error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestEmailSendRejectsMalformedSenderEmailID(t *testing.T) {
	deps := EmailSendDeps{
		Sender:      &fakeSender{sentAt: 1234567890, emailID: "m:mbox-sent:0:5"},
		Identities:  &fakeIdentityGetter{owned: true},
		Attachments: &fakeAttachOwnership{},
	}
	h := EmailSend(deps)
	payload := map[string]any{
		"identity_id": uuid.New().String(),
		"to":          []string{"alice@example.com"},
	}
	raw, _ := json.Marshal(payload)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected malformed sender email id error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestEmailSendMissingSession(t *testing.T) {
	h := EmailSend(EmailSendDeps{Sender: &fakeSender{}, Identities: &fakeIdentityGetter{}, Attachments: &fakeAttachOwnership{}})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

func TestEmailImportReturnsNotImplemented(t *testing.T) {
	h := EmailImport()
	_, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected notImplemented error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 501 {
		t.Fatalf("expected 501 problem, got %v", err)
	}
}

func TestEmailImportMissingSession(t *testing.T) {
	h := EmailImport()
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

func TestEmailImportRejectsNilAccountID(t *testing.T) {
	h := EmailImport()
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected uuid.Nil rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestParseFullEmailIDHappyPath(t *testing.T) {
	mb, uv, uid, ok := parseFullEmailID("m:mbox-inbox:42:12345")
	if !ok || mb != "mbox-inbox" || uv != 42 || uid != 12345 {
		t.Fatalf("parse mismatch: mb=%q uv=%d uid=%d ok=%v", mb, uv, uid, ok)
	}
}

func TestParseFullEmailIDRejectsMalformed(t *testing.T) {
	cases := []string{
		"bad",
		"m:",
		"m:mbox:",
		"m:mbox:42",
		"m:mbox:42:abc",
		"m:mbox:abc:1",
		"m:mbox-a:0:1",           // zero uidvalidity is rejected on purpose
		"m:mbox-a:42:0",          // zero UID is not a valid IMAP UID
		"m::42:1",                // empty mailbox slug
		"m:INBOX:42:1",           // raw mailbox name instead of canonical slug
		"x:mbox-a:42:1",          // wrong prefix
		"m:mbox-a:-1:1",          // negative uidvalidity
		"m:mbox-a:4294967296:1",  // uidvalidity overflows uint32
		"m:mbox-a:42:9999999999", // UID overflows uint32 without wrapping
	}
	for _, c := range cases {
		if _, _, _, ok := parseFullEmailID(c); ok {
			t.Errorf("expected %q to be rejected", c)
		}
	}
}

func TestFormatEmailIDRoundTrips(t *testing.T) {
	id := formatEmailID("mbox-aaa", 42, 12345)
	mb, uv, uid, ok := parseFullEmailID(id)
	if !ok || mb != "mbox-aaa" || uv != 42 || uid != 12345 {
		t.Fatalf("round trip mismatch on %q: mb=%q uv=%d uid=%d ok=%v", id, mb, uv, uid, ok)
	}
}
