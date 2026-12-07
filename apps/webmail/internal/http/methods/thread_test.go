package methods

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeThreadLookup records every LookupByIDs call so the test can
// verify the session's accountID and the requested thread ids reach
// the adapter unchanged. results is consulted in order; ids that do
// not appear in the map are intentionally dropped (the spec contract:
// "no thread => omit from response, never error").
type fakeThreadLookup struct {
	mu      sync.Mutex
	calls   []lookupCall
	results []ThreadLookupResult
	err     error
}

type lookupCall struct {
	AccountID uuid.UUID
	IDs       []string
}

func (f *fakeThreadLookup) LookupByIDs(_ context.Context, accountID uuid.UUID, ids []string) ([]ThreadLookupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, lookupCall{AccountID: accountID, IDs: append([]string(nil), ids...)})
	if f.err != nil {
		return nil, f.err
	}
	return append([]ThreadLookupResult(nil), f.results...), nil
}

func threadSessionContext(t *testing.T) context.Context {
	t.Helper()
	return contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
	})
}

func TestThreadGetHappyPath(t *testing.T) {
	lookup := &fakeThreadLookup{
		results: []ThreadLookupResult{
			{
				ID:          "t-aaa",
				MailboxID:   "mbox-inbox",
				UIDValidity: 42,
				Thread:      thread.Thread{ID: "t-aaa", EmailUIDs: []uint32{1, 2}},
			},
			{
				ID:          "t-bbb",
				MailboxID:   "mbox-sent",
				UIDValidity: 99,
				Thread:      thread.Thread{ID: "t-bbb", EmailUIDs: []uint32{17}},
			},
		},
	}
	h := ThreadGet(lookup)
	raw := json.RawMessage(`{"ids":["t-aaa","t-bbb"]}`)
	out, err := h(threadSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, ok := out.(ThreadGetOut)
	if !ok {
		t.Fatalf("expected ThreadGetOut, got %T", out)
	}
	if len(body.List) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(body.List))
	}
	first := body.List[0]
	if first.ID != "t-aaa" {
		t.Fatalf("expected first id t-aaa, got %q", first.ID)
	}
	if len(first.EmailIDs) != 2 || first.EmailIDs[0] != "m:mbox-inbox:42:1" {
		t.Fatalf("email_ids not formatted with mailbox + uidvalidity: %v", first.EmailIDs)
	}
	if body.List[1].EmailIDs[0] != "m:mbox-sent:99:17" {
		t.Fatalf("second email_ids not formatted: %v", body.List[1].EmailIDs)
	}
	if len(lookup.calls) != 1 || lookup.calls[0].AccountID == uuid.Nil {
		t.Fatalf("expected one lookup call with non-nil accountID, got %+v", lookup.calls)
	}
}

func TestThreadGetDropsThreadsWithoutMailboxState(t *testing.T) {
	// A buggy adapter that returns an entry without a mailbox or with
	// a zero uidvalidity would otherwise produce stale m:<...>:0:<uid>
	// ids. The handler must silently drop these so the SPA never sees
	// an ID that downstream Email/get cannot disambiguate.
	lookup := &fakeThreadLookup{
		results: []ThreadLookupResult{
			{ID: "t-bad-empty", MailboxID: "", UIDValidity: 42, Thread: thread.Thread{ID: "t-bad-empty", EmailUIDs: []uint32{1}}},
			{ID: "t-bad-uv", MailboxID: "mbox-a", UIDValidity: 0, Thread: thread.Thread{ID: "t-bad-uv", EmailUIDs: []uint32{2}}},
			{ID: "t-good", MailboxID: "mbox-a", UIDValidity: 42, Thread: thread.Thread{ID: "t-good", EmailUIDs: []uint32{3}}},
		},
	}
	h := ThreadGet(lookup)
	raw := json.RawMessage(`{"ids":["t-bad-empty","t-bad-uv","t-good"]}`)
	out, err := h(threadSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(ThreadGetOut)
	if len(body.List) != 1 || body.List[0].ID != "t-good" {
		t.Fatalf("expected only good entry, got %+v", body.List)
	}
}

func TestThreadGetMissingIdsReturnsEmptyList(t *testing.T) {
	// Adapter returns nothing for unknown ids; the handler must echo
	// an empty list rather than failing the call. The lookup is still
	// invoked so the adapter can log the unknown ids for diagnostics.
	lookup := &fakeThreadLookup{results: nil}
	h := ThreadGet(lookup)
	out, err := h(threadSessionContext(t), json.RawMessage(`{"ids":["t-unknown"]}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(ThreadGetOut)
	if len(body.List) != 0 {
		t.Fatalf("expected empty list for unknown ids, got %+v", body.List)
	}
	if len(lookup.calls) != 1 {
		t.Fatalf("expected one lookup call even for unknown ids, got %d", len(lookup.calls))
	}
}

func TestThreadGetDropsLookupResultsOutsideRequest(t *testing.T) {
	lookup := &fakeThreadLookup{
		results: []ThreadLookupResult{
			{
				ID:          "t-requested",
				MailboxID:   "mbox-inbox",
				UIDValidity: 42,
				Thread:      thread.Thread{ID: "t-requested", EmailUIDs: []uint32{1}},
			},
			{
				ID:          "t-extra",
				MailboxID:   "mbox-inbox",
				UIDValidity: 42,
				Thread:      thread.Thread{ID: "t-extra", EmailUIDs: []uint32{2}},
			},
		},
	}
	h := ThreadGet(lookup)
	out, err := h(threadSessionContext(t), json.RawMessage(`{"ids":["t-requested"]}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(ThreadGetOut)
	if len(body.List) != 1 || body.List[0].ID != "t-requested" {
		t.Fatalf("expected only requested thread, got %+v", body.List)
	}
}

func TestThreadGetEmptyIDsSkipsLookup(t *testing.T) {
	lookup := &fakeThreadLookup{}
	h := ThreadGet(lookup)
	out, err := h(threadSessionContext(t), json.RawMessage(`{"ids":[]}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(out.(ThreadGetOut).List) != 0 {
		t.Fatalf("expected empty list, got %+v", out)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("expected lookup skipped for empty ids, got %d calls", len(lookup.calls))
	}
}

func TestThreadGetUsesThreadIDWhenResultIDEmpty(t *testing.T) {
	lookup := &fakeThreadLookup{
		results: []ThreadLookupResult{
			{ID: "", MailboxID: "mbox-inbox", UIDValidity: 42, Thread: thread.Thread{ID: "t-fallback", EmailUIDs: []uint32{1}}},
		},
	}
	h := ThreadGet(lookup)
	out, err := h(threadSessionContext(t), json.RawMessage(`{"ids":["t-fallback"]}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(ThreadGetOut)
	if len(body.List) != 1 || body.List[0].ID != "t-fallback" {
		t.Fatalf("expected fallback to Thread.ID, got %+v", body.List)
	}
}

func TestThreadGetMissingSessionReturnsUnauthenticated(t *testing.T) {
	lookup := &fakeThreadLookup{}
	h := ThreadGet(lookup)
	_, err := h(context.Background(), json.RawMessage(`{"ids":["t-a"]}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("missing session must not reach the lookup, got %d calls", len(lookup.calls))
	}
}

func TestThreadGetRejectsNilAccountID(t *testing.T) {
	lookup := &fakeThreadLookup{}
	h := ThreadGet(lookup)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{"ids":["t-a"]}`))
	if err == nil {
		t.Fatal("expected uuid.Nil rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if len(lookup.calls) != 0 {
		t.Fatalf("nil accountID must not reach the lookup, got %d calls", len(lookup.calls))
	}
}

func TestThreadGetLookupErrorReturnsProblem(t *testing.T) {
	lookup := &fakeThreadLookup{err: errors.New("imap down")}
	h := ThreadGet(lookup)
	_, err := h(threadSessionContext(t), json.RawMessage(`{"ids":["t-a"]}`))
	if err == nil {
		t.Fatal("expected lookup error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestThreadGetMissingLookup(t *testing.T) {
	h := ThreadGet(nil)
	_, err := h(threadSessionContext(t), json.RawMessage(`{"ids":["t-a"]}`))
	if err == nil {
		t.Fatal("expected wiring error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestThreadGetBadJSON(t *testing.T) {
	h := ThreadGet(&fakeThreadLookup{})
	_, err := h(threadSessionContext(t), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}
