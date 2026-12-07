package thread

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
)

// timeLimit scales a wall-clock bound for the race detector. The bounds
// are set well above the linear builder's cost and far below the
// quadratic cost the tests guard against.
func timeLimit(d time.Duration) time.Duration {
	if raceEnabled {
		return 10 * d
	}
	return d
}

// buildWithin runs BuildThreadsContext and fails the test if it does
// not return within limit (scaled by timeLimit). The build keeps
// running in the background after a failure; the test binary exits
// soon after.
func buildWithin(t *testing.T, ctx context.Context, limit time.Duration, headers []mail.Header) ([]Thread, error) {
	t.Helper()
	limit = timeLimit(limit)
	type result struct {
		threads []Thread
		err     error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		threads, err := BuildThreadsContext(ctx, "mbox", 7, headers)
		done <- result{threads, err}
	}()
	select {
	case r := <-done:
		t.Logf("build of %d headers took %s", len(headers), time.Since(start))
		return r.threads, r.err
	case <-time.After(limit):
		t.Fatalf("BuildThreadsContext did not return within %s", limit)
		return nil, nil
	}
}

func uniqueRefs(prefix string, n int) []string {
	refs := make([]string, n)
	for i := range refs {
		refs[i] = fmt.Sprintf("%s%d@attacker.example", prefix, i)
	}
	return refs
}

func threadUIDs(threads []Thread) [][]uint32 {
	out := make([][]uint32, 0, len(threads))
	for _, th := range threads {
		out = append(out, th.EmailUIDs)
	}
	return out
}

// TestBuildThreads_HugeReferencesListIsBounded is the single hostile
// message: one inbound mail carrying 100k unique References tokens must
// not stall the mailbox's thread build.
func TestBuildThreads_HugeReferencesListIsBounded(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "root@x", "", nil, "Hello", "2026-01-01T10:00:00Z"),
		mkHeader(2, "reply@x", "root@x", []string{"root@x"}, "Re: Hello", "2026-01-01T10:05:00Z"),
		mkHeader(3, "bomb@attacker.example", "", uniqueRefs("r", 100_000), "Bomb", "2026-01-01T11:00:00Z"),
	}
	got, err := buildWithin(t, context.Background(), 2*time.Second, hs)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if want := [][]uint32{{1, 2}, {3}}; !reflect.DeepEqual(threadUIDs(got), want) {
		t.Fatalf("threads: got %v, want %v", threadUIDs(got), want)
	}
}

// TestBuildThreads_KeepsLastReferences pins which references survive the
// per-message cap: the last ones, which name the closest ancestors.
func TestBuildThreads_KeepsLastReferences(t *testing.T) {
	refs := append([]string{"alpha@x"}, uniqueRefs("filler", 2*mail.MaxReferences)...)
	refs = append(refs, "parent@x")
	hs := []mail.Header{
		mkHeader(1, "alpha@x", "", nil, "Alpha", "2026-01-01T10:00:00Z"),
		mkHeader(2, "parent@x", "", nil, "Beta", "2026-01-01T10:01:00Z"),
		mkHeader(3, "child@x", "", refs, "Re: Beta", "2026-01-01T10:02:00Z"),
	}
	got := BuildThreads("mbox", hs)
	if want := [][]uint32{{1}, {2, 3}}; !reflect.DeepEqual(threadUIDs(got), want) {
		t.Fatalf("threads: got %v, want %v", threadUIDs(got), want)
	}
}

// TestBuildThreads_DeepReferenceChainIsLinear chains 100k messages, each
// naming only its predecessor. Checking every new link for a cycle by
// walking to the root makes this quadratic.
func TestBuildThreads_DeepReferenceChainIsLinear(t *testing.T) {
	const n = 100_000
	ids := uniqueRefs("m", n)
	hs := make([]mail.Header, n)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range hs {
		hs[i] = mail.Header{UID: uint32(i + 1), MessageID: ids[i], Subject: "Chain", Date: base.Add(time.Duration(i) * time.Second)}
		if i > 0 {
			hs[i].References = ids[i-1 : i]
		}
	}
	got, err := buildWithin(t, context.Background(), 3*time.Second, hs)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(got) != 1 || len(got[0].EmailUIDs) != n {
		t.Fatalf("expected one thread of %d messages, got %d threads", n, len(got))
	}
}

// TestBuildThreads_DuplicateIDsAlongDeepChainAreLinear gives every
// message of a deep chain a standalone duplicate. Merging each duplicate
// must not rescan the whole chain above it.
func TestBuildThreads_DuplicateIDsAlongDeepChainAreLinear(t *testing.T) {
	const n = 30_000
	ids := uniqueRefs("d", n)
	hs := make([]mail.Header, 0, 2*n)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		h := mail.Header{UID: uint32(i + 1), MessageID: ids[i], Subject: "Chain", Date: base.Add(time.Duration(i) * time.Second)}
		if i > 0 {
			h.References = ids[i-1 : i]
		}
		hs = append(hs, h)
	}
	for i := 0; i < n; i++ {
		hs = append(hs, mail.Header{UID: uint32(n + i + 1), MessageID: ids[i], Subject: "Copy", Date: base.Add(-time.Duration(i+1) * time.Second)})
	}
	got, err := buildWithin(t, context.Background(), 3*time.Second, hs)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var total int
	for _, th := range got {
		total += len(th.EmailUIDs)
	}
	if total != 2*n {
		t.Fatalf("threads cover %d messages, want %d", total, 2*n)
	}
}

// TestBuildThreads_ManyReferenceHeavyMessagesStayBounded fills a mailbox
// with messages that each carry more unique references than the
// per-message cap. The cap keeps the placeholder count proportional
// to the mailbox without letting earlier mail consume later mail's
// ancestry allowance.
func TestBuildThreads_ManyReferenceHeavyMessagesStayBounded(t *testing.T) {
	const n = 5_000
	hs := make([]mail.Header, 0, n+2)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	hs = append(hs, mkHeader(1, "root@x", "", nil, "Hello", "2025-12-31T10:00:00Z"))
	heavyRefs := make([][]string, n)
	for i := 0; i < n; i++ {
		heavyRefs[i] = uniqueRefs(fmt.Sprintf("h%d-", i), 4*mail.MaxReferences)
		hs = append(hs, mail.Header{UID: uint32(i + 2), MessageID: fmt.Sprintf("heavy%d@attacker.example", i), References: heavyRefs[i], Subject: fmt.Sprintf("Heavy %d", i), Date: base.Add(time.Duration(i) * time.Second)})
	}
	hs = append(hs, mail.Header{
		UID:        uint32(n + 2),
		MessageID:  "reply@x",
		References: append(uniqueRefs("late", 3), "root@x"),
		Subject:    "Re: Hello",
		Date:       base.Add(time.Duration(n+1) * time.Second),
	})
	got, err := buildWithin(t, context.Background(), 3*time.Second, hs)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	byUID := map[uint32]Thread{}
	for _, th := range got {
		for _, uid := range th.EmailUIDs {
			byUID[uid] = th
		}
	}
	if th := byUID[1]; !reflect.DeepEqual(th.EmailUIDs, []uint32{1, uint32(n + 2)}) {
		t.Fatalf("root thread: got %v, want the late reply linked to its parent", th.EmailUIDs)
	}
	if len(byUID) != len(hs) {
		t.Fatalf("threads cover %d messages, want %d", len(byUID), len(hs))
	}
	// The same cap applies regardless of a message's position in the
	// mailbox, so unrelated mail cannot change its oldest retained ancestor.
	first := heavyRefs[0]
	if want := threadIDForMessageID("mbox", first[len(first)-mail.MaxReferences]); byUID[2].ID != want {
		t.Fatalf("first heavy message kept an unexpected reference window: id %s, want %s", byUID[2].ID, want)
	}
	last := heavyRefs[n-1]
	if want := threadIDForMessageID("mbox", last[len(last)-mail.MaxReferences]); byUID[n+1].ID != want {
		t.Fatalf("last heavy message kept an unexpected reference window: id %s, want %s", byUID[n+1].ID, want)
	}
}

// cancelAfterContext reports cancellation once Err has been consulted
// more than limit times, so a test can cancel a build partway through
// deterministically.
type cancelAfterContext struct {
	context.Context
	limit int64
	calls atomic.Int64
}

func (c *cancelAfterContext) Err() error {
	if c.calls.Add(1) > c.limit {
		return context.Canceled
	}
	return nil
}

// TestBuildThreadsContext_CancelBeforeRootPromotion cancels after the
// header and reference passes, before the resulting roots are promoted.
func TestBuildThreadsContext_CancelBeforeRootPromotion(t *testing.T) {
	hs := []mail.Header{
		mkHeader(1, "bomb@attacker.example", "", uniqueRefs("r", 100_000), "Bomb", "2026-01-01T11:00:00Z"),
	}
	ctx := &cancelAfterContext{Context: context.Background(), limit: 3}
	_, err := buildWithin(t, ctx, 2*time.Second, hs)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error: got %v, want context.Canceled", err)
	}
}
