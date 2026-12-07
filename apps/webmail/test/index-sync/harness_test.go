package indexsync

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/index"
)

func newQuietConsumer(store index.Store, resolver index.AccountResolver) *index.Consumer {
	return index.New(store, resolver, slog.New(slog.DiscardHandler))
}

func TestScenarioFromEnv_DefaultsWhenUnset(t *testing.T) {
	t.Parallel()
	s, err := ScenarioFromEnv(func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	require.Equal(t, DefaultScenario(), s)
}

func TestScenarioFromEnv_OverridesAll(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"WEBMAIL_PERF_MAILBOXES":        "5",
		"WEBMAIL_PERF_WRITES_PER_MIN":   "20",
		"WEBMAIL_PERF_DURATION":         "200ms",
		"WEBMAIL_PERF_LOGICAL_DURATION": "2m",
		"WEBMAIL_PERF_SEED":             "42",
	}
	s, err := ScenarioFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	require.NoError(t, err)
	require.Equal(t, 5, s.Mailboxes)
	require.Equal(t, 20, s.WritesPerMinute)
	require.Equal(t, 200*time.Millisecond, s.WallDuration)
	require.Equal(t, 2*time.Minute, s.LogicalDuration)
	require.Equal(t, uint64(42), s.Seed)
}

func TestScenarioFromEnv_RejectsBadValues(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]string{
		"mailboxes":   {"WEBMAIL_PERF_MAILBOXES": "abc"},
		"writes":      {"WEBMAIL_PERF_WRITES_PER_MIN": "x"},
		"duration":    {"WEBMAIL_PERF_DURATION": "wrong"},
		"seed":        {"WEBMAIL_PERF_SEED": "-1"},
		"zeroMailbox": {"WEBMAIL_PERF_MAILBOXES": "0"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ScenarioFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
			require.Error(t, err)
		})
	}
}

func TestScenarioTotalEventsMatchesSpec(t *testing.T) {
	t.Parallel()
	// Default scenario must compute 5000 = 100 mailboxes * 10
	// writes/min * 5 min logical, regardless of wall window. The
	// CI wall compression cuts the inter-event gap, not the count.
	s := DefaultScenario()
	require.Equal(t, 100*10*5, s.TotalEvents())
}

func TestScenarioTotalEventsFloorsAtOnePerMailbox(t *testing.T) {
	t.Parallel()
	// Tiny logical duration would project to 0 events/mailbox;
	// floor at 1 so every account_id is exercised in small unit
	// scenarios.
	s := Scenario{Mailboxes: 3, WritesPerMinute: 1, LogicalDuration: time.Second, WallDuration: time.Second, Seed: 1}
	require.Equal(t, 3, s.TotalEvents())
}

func TestSpecScenarioMatchesSpecBudget(t *testing.T) {
	t.Parallel()
	s := SpecScenario()
	require.Equal(t, 5*time.Minute, s.LogicalDuration)
	require.Equal(t, 5*time.Minute, s.WallDuration)
	require.Equal(t, 100, s.Mailboxes)
	require.Equal(t, 10, s.WritesPerMinute)
	require.Equal(t, 100*10*5, s.TotalEvents())
}

func TestBuildMailboxes_DeterministicGivenSeed(t *testing.T) {
	t.Parallel()
	s := Scenario{Mailboxes: 5, WritesPerMinute: 1, LogicalDuration: time.Second, WallDuration: time.Second, Seed: 7}
	a := BuildMailboxes(s)
	b := BuildMailboxes(s)
	require.Equal(t, a, b)
	require.Equal(t, "user-0@example.test", a[0].Address)
	require.Equal(t, "tenant-0", a[0].TenantID)
	require.NotEqual(t, a[0].AccountID, a[1].AccountID, "AccountID must differ across mailboxes")
}

func TestBuildMailboxes_SeedChangesAccountIDs(t *testing.T) {
	t.Parallel()
	a := BuildMailboxes(Scenario{Mailboxes: 1, WritesPerMinute: 1, LogicalDuration: time.Second, WallDuration: time.Second, Seed: 1})
	b := BuildMailboxes(Scenario{Mailboxes: 1, WritesPerMinute: 1, LogicalDuration: time.Second, WallDuration: time.Second, Seed: 2})
	require.NotEqual(t, a[0].AccountID, b[0].AccountID)
}

func TestMailboxResolver_FoundAndNotFound(t *testing.T) {
	t.Parallel()
	mbs := []Mailbox{
		{Address: "alice@example.test", TenantID: "tenant-a"},
		{Address: "bob@example.test", TenantID: "tenant-b"},
	}
	r := NewMailboxResolver(mbs)
	a, err := r.ResolveByMailbox(t.Context(), "alice@example.test")
	require.NoError(t, err)
	require.Equal(t, "tenant-a", a.TenantID)
	require.Equal(t, AgentNodeID, a.NodeID)

	_, err = r.ResolveByMailbox(t.Context(), "ghost@example.test")
	require.ErrorIs(t, err, index.ErrAccountNotFound)
}

func TestMemStore_UpsertRecipientReplacesByEmail(t *testing.T) {
	t.Parallel()
	store := NewMemStore()
	mbs := BuildMailboxes(Scenario{Mailboxes: 1, WritesPerMinute: 1, LogicalDuration: time.Second, WallDuration: time.Second, Seed: 1})
	resolver := NewMailboxResolver(mbs)
	c := newQuietConsumer(store, resolver)

	ev := index.Event{
		NodeID:     AgentNodeID,
		EventID:    "evt-1",
		Type:       index.TypeRecipientChanged,
		ResourceID: mbs[0].Address,
		OccurredAt: time.Now(),
		Metadata: map[string]string{
			"tenant_id":    mbs[0].TenantID,
			"kind":         string(index.KindRecipient),
			"seq":          "1",
			"email_lower":  "rcp-1@example.test",
			"hit_count":    "1",
			"last_seen_at": time.Now().UTC().Format(time.RFC3339Nano),
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []index.Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	// Re-apply with higher seq; the unique (account, email) row
	// must update in place (count stays at 1).
	ev.EventID = "evt-2"
	ev.Metadata["seq"] = "2"
	ev.Metadata["hit_count"] = "5"
	stats, err = c.ApplyBatch(t.Context(), []index.Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)
	require.Equal(t, 1, store.RecipientCount(mbs[0].AccountID), "recipient row must be replaced, not duplicated")
}

func TestRecipientEventGen_ProducesValidEvents(t *testing.T) {
	t.Parallel()
	s := Scenario{Mailboxes: 3, WritesPerMinute: 2, LogicalDuration: 30 * time.Second, WallDuration: 30 * time.Millisecond, Seed: 99}
	mbs := BuildMailboxes(s)
	gen := RecipientEventGen(s, mbs)
	// At 2/min for 30s = 1 event/mailbox, floored: 1 per mailbox -> total 3.
	require.Equal(t, 3, s.TotalEvents())
	for i := 0; i < s.TotalEvents(); i++ {
		ev := gen(i)
		require.Equal(t, index.TypeRecipientChanged, ev.Type)
		require.Equal(t, AgentNodeID, ev.NodeID)
		require.Contains(t, mbs[i%len(mbs)].Address, "user-")
		require.Equal(t, mbs[i%len(mbs)].Address, ev.ResourceID)
		require.NotEmpty(t, ev.Metadata["email_lower"])
		require.NotEmpty(t, ev.Metadata["seq"])
	}
}

func TestFakeAgentAndTailer_EndToEndCarriesEvents(t *testing.T) {
	t.Parallel()
	// 4 mailboxes x 60 writes/min x 1 minute logical -> 240 events.
	// Compressed to 100ms wall window = ~0.4ms inter-event gap.
	s := Scenario{Mailboxes: 4, WritesPerMinute: 60, LogicalDuration: time.Minute, WallDuration: 100 * time.Millisecond, Seed: 3}
	mbs := BuildMailboxes(s)
	resolver := NewMailboxResolver(mbs)
	store := NewMemStore()
	c := newQuietConsumer(store, resolver)
	hist := NewHistogram(defaultBuckets)

	agent := NewFakeAgent(s)
	defer agent.Close()

	tailer := NewTailer(agent.URL(), c, hist)
	tailer.client = agent.Client()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Run generator and tailer concurrently; both end when the
	// scenario exhausts.
	var (
		applied int
		runErr  error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		applied, runErr = tailer.Run(ctx)
	}()

	require.NoError(t, agent.EmitAll(ctx, RecipientEventGen(s, mbs)))
	<-done
	require.NoError(t, runErr)
	require.Equal(t, s.TotalEvents(), applied, "tailer must apply every emitted event")
	require.Equal(t, s.TotalEvents(), store.TotalRecipients(),
		"every emitted recipient must land in the projection table (one row per (account, email))")

	snap := hist.Snapshot()
	require.Equal(t, uint64(s.TotalEvents()), snap.TotalCount)
	// Sanity: end-to-end lag observations are non-negative finite
	// numbers; under the harness's localhost http path, every
	// observation falls comfortably below the 5s budget.
	assert.Less(t, hist.Percentile(0.99), 5*time.Second,
		"localhost loopback should never blow the 5s budget; got %s", hist.Percentile(0.99))
}

func TestMemStore_SeqLastAppliedAtAdvancesOnCommit(t *testing.T) {
	t.Parallel()
	store := NewMemStore()
	key := index.SeqKey{NodeID: AgentNodeID, AccountID: deterministicAccountID(7, 0), Kind: index.KindRecipient}
	stamp := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, store.WithSeqLock(t.Context(), key, func(_ index.SeqTx, _ int64) (index.SeqDecision, error) {
		return index.SeqDecision{NewSeq: 1, AppliedTimestamp: stamp}, nil
	}))
	require.Equal(t, stamp, store.SeqLastAppliedAt(key))
}

func TestMemStore_WithSeqLockHonoursPerKeyMutex(t *testing.T) {
	t.Parallel()
	store := NewMemStore()
	key := index.SeqKey{
		NodeID:    AgentNodeID,
		AccountID: deterministicAccountID(1, 0),
		Kind:      index.KindRecipient,
	}
	gate := make(chan struct{})
	lockedA := make(chan struct{})
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		err := store.WithSeqLock(t.Context(), key, func(_ index.SeqTx, lastSeq int64) (index.SeqDecision, error) {
			close(lockedA)
			<-gate
			require.Equal(t, int64(0), lastSeq)
			return index.SeqDecision{NewSeq: 5, AppliedTimestamp: time.Now()}, nil
		})
		require.NoError(t, err)
	}()
	select {
	case <-lockedA:
	case <-time.After(time.Second):
		t.Fatal("goroutine A did not acquire seq lock")
	}

	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		err := store.WithSeqLock(t.Context(), key, func(_ index.SeqTx, lastSeq int64) (index.SeqDecision, error) {
			// Must see A's advance because the per-row mutex
			// serialises the two calls.
			require.Equal(t, int64(5), lastSeq)
			return index.SeqDecision{NewSeq: 6, AppliedTimestamp: time.Now()}, nil
		})
		require.NoError(t, err)
	}()
	close(gate)
	<-doneA
	<-doneB
	require.Equal(t, int64(6), store.SeqValue(key))
}

func TestMemStore_SeqReadersAreRaceFree(t *testing.T) {
	t.Parallel()
	store := NewMemStore()
	key := index.SeqKey{
		NodeID:    AgentNodeID,
		AccountID: deterministicAccountID(2, 0),
		Kind:      index.KindRecipient,
	}
	stop := make(chan struct{})
	errs := make(chan error, 1)

	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = store.SeqValue(key)
				_ = store.SeqLastAppliedAt(key)
				if _, err := store.ListPendingResync(t.Context()); err != nil {
					select {
					case errs <- err:
					default:
					}
					return
				}
			}
		}()
	}

	for i := 1; i <= 500; i++ {
		seq := int64(i)
		stamp := time.Unix(0, seq).UTC()
		err := store.WithSeqLock(t.Context(), key, func(_ index.SeqTx, _ int64) (index.SeqDecision, error) {
			return index.SeqDecision{
				NewSeq:           seq,
				AppliedTimestamp: stamp,
				ResyncRequested:  i%2 == 0,
				ResyncCleared:    i%2 == 1,
			}, nil
		})
		require.NoError(t, err)
	}
	close(stop)
	readers.Wait()

	select {
	case err := <-errs:
		require.NoError(t, err)
	default:
	}
	require.Equal(t, int64(500), store.SeqValue(key))
}
