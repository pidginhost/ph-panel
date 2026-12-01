package index

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// ---------- snapshot fake gRPC client ----------

// fakeSnapshotClient implements the package-narrow SnapshotClient
// interface. Each call to Snapshot pops the next program entry from
// the queue and returns it; the puller drains the configured stream
// (records + optional terminal error) through Recv.
type fakeSnapshotClient struct {
	mu      sync.Mutex
	calls   []*SnapshotRequest
	scripts []snapshotProgram
	dialErr error
}

type snapshotProgram struct {
	records []*SnapshotRecord
	// terminalErr is returned by Recv after every record has been
	// delivered. nil terminalErr means the agent closed the stream
	// cleanly (io.EOF).
	terminalErr error
	// openErr fires from Snapshot() itself, before the stream opens.
	openErr error
}

func newFakeSnapshotClient(scripts ...snapshotProgram) *fakeSnapshotClient {
	return &fakeSnapshotClient{scripts: scripts}
}

func (c *fakeSnapshotClient) Snapshot(ctx context.Context, req *SnapshotRequest) (SnapshotStream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dialErr != nil {
		return nil, c.dialErr
	}
	c.calls = append(c.calls, req)
	if len(c.scripts) == 0 {
		return &fakeSnapshotStream{ctx: ctx, terminalErr: io.EOF}, nil
	}
	prog := c.scripts[0]
	c.scripts = c.scripts[1:]
	if prog.openErr != nil {
		return nil, prog.openErr
	}
	return &fakeSnapshotStream{
		ctx:         ctx,
		records:     prog.records,
		terminalErr: prog.terminalErr,
	}, nil
}

func (c *fakeSnapshotClient) seenRequests() []*SnapshotRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*SnapshotRequest, len(c.calls))
	copy(out, c.calls)
	return out
}

type blockingSnapshotClient struct {
	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	started     chan struct{}
	release     chan struct{}
}

func newBlockingSnapshotClient() *blockingSnapshotClient {
	return &blockingSnapshotClient{
		started: make(chan struct{}, 32),
		release: make(chan struct{}),
	}
}

func (c *blockingSnapshotClient) Snapshot(ctx context.Context, _ *SnapshotRequest) (SnapshotStream, error) {
	c.mu.Lock()
	c.inFlight++
	if c.inFlight > c.maxInFlight {
		c.maxInFlight = c.inFlight
	}
	c.mu.Unlock()

	select {
	case c.started <- struct{}{}:
	default:
	}

	return &blockingSnapshotStream{
		ctx:     ctx,
		release: c.release,
		done: func() {
			c.mu.Lock()
			c.inFlight--
			c.mu.Unlock()
		},
	}, nil
}

func (c *blockingSnapshotClient) waitForInFlight(t *testing.T, want int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		if c.currentInFlight() >= want {
			return
		}
		select {
		case <-c.started:
		case <-deadline:
			t.Fatalf("timed out waiting for %d in-flight snapshots; got %d", want, c.currentInFlight())
		}
	}
}

func (c *blockingSnapshotClient) currentInFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight
}

func (c *blockingSnapshotClient) maxObserved() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxInFlight
}

// fakeSnapshotStream is the narrow stream the puller consumes. It
// returns io.EOF when terminalErr is nil and the record queue is
// empty, matching the real grpc.ServerStreamingClient contract.
type fakeSnapshotStream struct {
	ctx         context.Context
	records     []*SnapshotRecord
	terminalErr error
}

func (s *fakeSnapshotStream) Recv() (*SnapshotRecord, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.records) > 0 {
		rec := s.records[0]
		s.records = s.records[1:]
		return rec, nil
	}
	if s.terminalErr != nil {
		return nil, s.terminalErr
	}
	return nil, io.EOF
}

type blockingSnapshotStream struct {
	ctx     context.Context
	release <-chan struct{}
	once    sync.Once
	done    func()
}

func (s *blockingSnapshotStream) Recv() (*SnapshotRecord, error) {
	select {
	case <-s.ctx.Done():
		s.close()
		return nil, s.ctx.Err()
	case <-s.release:
		s.close()
		return nil, io.EOF
	}
}

func (s *blockingSnapshotStream) close() {
	s.once.Do(s.done)
}

// ---------- account lookup fake ----------

type fakeAccountLookup struct {
	mu      sync.Mutex
	byID    map[uuid.UUID]AccountAddress
	lastErr error
}

func (l *fakeAccountLookup) LoadByAccountID(_ context.Context, id uuid.UUID) (AccountAddress, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastErr != nil {
		return AccountAddress{}, l.lastErr
	}
	addr, ok := l.byID[id]
	if !ok {
		return AccountAddress{}, ErrAccountNotFound
	}
	return addr, nil
}

// ---------- helpers ----------

func snapshotContactRecord(seq uint64, uid string) *SnapshotRecord {
	return &SnapshotRecord{
		Kind: SnapshotKindContact,
		Seq:  seq,
		Metadata: map[string]string{
			"addressbook_slug": "contacts",
			"resource_name":    uid + ".vcf",
			"uid":              uid,
			"etag":             `"etag-` + uid + `"`,
			"formatted_name":   "Snap " + uid,
			"primary_email":    "snap+" + uid + "@example.org",
		},
	}
}

func snapshotRecipientRecord(seq uint64, email string, hits int64) *SnapshotRecord {
	return &SnapshotRecord{
		Kind: SnapshotKindRecipient,
		Seq:  seq,
		Metadata: map[string]string{
			"email":     email,
			"hit_count": intToString(hits),
		},
	}
}

func newTestSnapshotter(client SnapshotClient) (*Snapshotter, *fakeStore, *fakeAccountLookup) {
	store := newFakeStore()
	lookup := &fakeAccountLookup{byID: map[uuid.UUID]AccountAddress{
		testAccountID: {
			AccountID: testAccountID,
			NodeID:    testNodeID,
			TenantID:  testTenantID,
			Mailbox:   testMailbox,
		},
	}}
	s := NewSnapshotter(store, lookup, func(_ context.Context, _ uuid.UUID) (SnapshotClient, error) {
		return client, nil
	}, nil)
	now := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	return s, store, lookup
}

// ---------- tests ----------

func TestSnapshotter_RequestResyncStampsAllKinds(t *testing.T) {
	t.Parallel()
	s, store, _ := newTestSnapshotter(newFakeSnapshotClient())

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, nil))

	for _, k := range []EventKind{KindContact, KindAddressbook, KindRecipient} {
		require.NotNil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: k}))
	}
}

func TestSnapshotter_RequestResyncHonoursKindFilter(t *testing.T) {
	t.Parallel()
	s, store, _ := newTestSnapshotter(newFakeSnapshotClient())

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindRecipient}))

	require.NotNil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindContact}))
}

func TestSnapshotter_RequestResyncRejectsUnsupportedDraftSnapshot(t *testing.T) {
	t.Parallel()
	s, store, _ := newTestSnapshotter(newFakeSnapshotClient())

	err := s.RequestResync(t.Context(), testAccountID, []EventKind{KindDraft})
	require.Error(t, err)
	require.Contains(t, err.Error(), "snapshot unsupported")
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
}

func TestSnapshotter_RequestResyncUnknownAccount(t *testing.T) {
	t.Parallel()
	s, _, _ := newTestSnapshotter(newFakeSnapshotClient())

	other := uuid.MustParse("00000000-0000-0000-0000-0000000000ff")
	err := s.RequestResync(t.Context(), other, nil)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrAccountNotFound)
}

func TestSnapshotter_RunOnceAppliesContactRecordsAndAdvancesSeq(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotContactRecord(42, "uid-snap-1"),
			snapshotContactRecord(42, "uid-snap-2"),
		},
	})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsAttempted)
	require.Equal(t, 1, res.PullsCommitted)
	require.Equal(t, 2, res.RecordsApplied)
	require.Equal(t, 0, res.RecordsDroppedTenant)

	for _, uid := range []string{"uid-snap-1", "uid-snap-2"} {
		row, ok := store.contact(contactRowKey{
			AccountID: testAccountID, AddressbookSlug: "contacts",
			ResourceName: uid + ".vcf", UID: uid,
		})
		require.True(t, ok, "uid %s must exist after snapshot apply", uid)
		require.Equal(t, "Snap "+uid, row.FormattedName)
	}
	require.Equal(t, int64(42), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))

	calls := client.seenRequests()
	require.Len(t, calls, 1)
	require.Equal(t, SnapshotKindContact, calls[0].Kind)
	require.Equal(t, testTenantID, calls[0].TenantID)
	require.Equal(t, testMailbox, calls[0].MailboxAddress)
}

func TestSnapshotter_RunOnceAppliesRecipientRecords(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotRecipientRecord(7, "snap-bob@example.org", 5),
			snapshotRecipientRecord(7, "snap-carol@example.org", 2),
		},
	})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindRecipient}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, res.RecordsApplied)

	for _, addr := range []string{"snap-bob@example.org", "snap-carol@example.org"} {
		row, ok := store.recipient(recipientRowKey{AccountID: testAccountID, EmailLower: addr})
		require.True(t, ok, "recipient %s must exist", addr)
		require.True(t, row.HitCount >= 2)
	}
	require.Equal(t, int64(7), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}))
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}))

	calls := client.seenRequests()
	require.Len(t, calls, 1)
	require.Equal(t, SnapshotKindRecipient, calls[0].Kind)
}

func TestSnapshotter_RunOnceReplacesContactProjectionWhenSeqUnchanged(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotContactRecord(9, "uid-current"),
		},
	})
	s, store, _ := newTestSnapshotter(client)
	c := New(store, &fakeResolver{accounts: map[string]Account{
		testMailbox: {AccountID: testAccountID, NodeID: testNodeID, TenantID: testTenantID},
	}}, nil)
	c.now = func() time.Time { return time.Date(2026, 5, 25, 11, 0, 0, 0, time.UTC) }
	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(9, "uid-stale")})
	require.NoError(t, err)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsCommitted)
	require.Equal(t, 1, res.RecordsApplied)
	require.Equal(t, 0, res.RecordsSkippedStale)

	_, ok := store.contact(testContactKey("uid-stale"))
	require.False(t, ok, "full snapshot must remove contacts absent from the agent")
	_, ok = store.contact(contactRowKey{
		AccountID: testAccountID, AddressbookSlug: "contacts",
		ResourceName: "uid-current.vcf", UID: "uid-current",
	})
	require.True(t, ok)
	require.Equal(t, int64(9), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))

	calls := client.seenRequests()
	require.Len(t, calls, 1)
	require.Equal(t, uint64(0), calls[0].SinceSeq)
}

func TestSnapshotter_RunOnceEmptyContactSnapshotClearsProjection(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{})
	s, store, _ := newTestSnapshotter(client)
	c := New(store, &fakeResolver{accounts: map[string]Account{
		testMailbox: {AccountID: testAccountID, NodeID: testNodeID, TenantID: testTenantID},
	}}, nil)
	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(9, "uid-stale-empty")})
	require.NoError(t, err)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsCommitted)
	require.Equal(t, 0, res.RecordsApplied)
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))

	_, ok := store.contact(testContactKey("uid-stale-empty"))
	require.False(t, ok, "empty full snapshot must remove stale contact rows")
}

func TestSnapshotter_RunOnceEmptySnapshotPreservesResyncSeqFloor(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{})
	s, store, _ := newTestSnapshotter(client)
	c := New(store, &fakeResolver{accounts: map[string]Account{
		testMailbox: {AccountID: testAccountID, NodeID: testNodeID, TenantID: testTenantID},
	}}, nil)
	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(5, "uid-resync-empty")})
	require.NoError(t, err)

	_, err = c.ApplyBatch(t.Context(), []Event{{
		NodeID:     testNodeID,
		EventID:    "evt-resync-empty",
		Type:       TypeDavResyncRequired,
		ResourceID: testMailbox,
		Metadata: map[string]string{
			"tenant_id": testTenantID,
			"kind":      string(KindContact),
			"seq":       "6",
		},
	}})
	require.NoError(t, err)

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsCommitted)
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	require.Equal(t, int64(6), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))

	_, ok := store.contact(testContactKey("uid-resync-empty"))
	require.False(t, ok, "empty full snapshot must remove rows covered by the resync marker")
}

func TestSnapshotter_RunOnceReplacesRecipientProjection(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotRecipientRecord(6, "current@example.org", 3),
		},
	})
	s, store, _ := newTestSnapshotter(client)
	require.NoError(t, store.WithSeqLock(t.Context(), SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}, func(tx SeqTx, _ int64) (SeqDecision, error) {
		err := tx.UpsertRecipient(t.Context(), RecipientRow{
			AccountID:   testAccountID,
			EmailLower:  "stale@example.org",
			DisplayName: "Stale",
			HitCount:    7,
			LastSeenAt:  time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC),
		})
		return SeqDecision{
			NewSeq:           5,
			AppliedTimestamp: time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC),
		}, err
	}))

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindRecipient}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.RecordsApplied)
	_, ok := store.recipient(recipientRowKey{AccountID: testAccountID, EmailLower: "stale@example.org"})
	require.False(t, ok, "full snapshot must remove stale recipients absent from the agent")
	_, ok = store.recipient(recipientRowKey{AccountID: testAccountID, EmailLower: "current@example.org"})
	require.True(t, ok)
	require.Equal(t, int64(6), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}))
}

func TestSnapshotter_RunOnceUsesHighestSeqAcrossStream(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotContactRecord(10, "uid-a"),
			snapshotContactRecord(13, "uid-b"),
			snapshotContactRecord(11, "uid-c"),
		},
	})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 3, res.RecordsApplied)

	// Highest seq in stream wins so a live event at seq <= 13 won't
	// overwrite the snapshot. last_seq must be the max across all
	// records, not 0 or the last one received.
	require.Equal(t, int64(13), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_RunOncePartialStreamFailurePreservesSeqAndResync(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			snapshotContactRecord(5, "uid-pf-1"),
		},
		terminalErr: errors.New("agent: transient stream reset"),
	})
	s, store, _ := newTestSnapshotter(client)

	// Seed a prior cursor so the test can verify it stays unchanged.
	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsAttempted)
	require.Equal(t, 0, res.PullsCommitted)
	require.Equal(t, 1, res.PullsFailed)
	require.Equal(t, 0, res.RecordsApplied)

	// No projection rows must have been written because the txn rolled back.
	_, ok := store.contact(contactRowKey{
		AccountID: testAccountID, AddressbookSlug: "contacts",
		ResourceName: "uid-pf-1.vcf", UID: "uid-pf-1",
	})
	require.False(t, ok, "partial stream must roll back projection writes")

	// last_seq must NOT advance and resync_requested_at must remain
	// set so the next poll retries.
	require.Equal(t, int64(0), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	require.NotNil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_RunOnceTenantMismatchDropsRecord(t *testing.T) {
	t.Parallel()
	good := snapshotContactRecord(9, "uid-good")
	good.Metadata["tenant_id"] = testTenantID
	bad := snapshotContactRecord(9, "uid-bad-tenant")
	bad.Metadata["tenant_id"] = "tenant-other"

	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{good, bad},
	})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.RecordsApplied)
	require.Equal(t, 1, res.RecordsDroppedTenant)

	_, ok := store.contact(contactRowKey{
		AccountID: testAccountID, AddressbookSlug: "contacts",
		ResourceName: "uid-good.vcf", UID: "uid-good",
	})
	require.True(t, ok)
	_, ok = store.contact(contactRowKey{
		AccountID: testAccountID, AddressbookSlug: "contacts",
		ResourceName: "uid-bad-tenant.vcf", UID: "uid-bad-tenant",
	})
	require.False(t, ok, "tenant-mismatched record must not be applied")

	// Cursor still bumps to the highest seq the agent reported.
	require.Equal(t, int64(9), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_RunOnceRejectsSnapshotBehindCursor(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{
			// A full snapshot reporting a seq behind the panel cursor
			// means the agent is stale or rolled back. Do not replace
			// the projection with older state.
			snapshotContactRecord(3, "uid-old"),
		},
	})
	s, store, _ := newTestSnapshotter(client)

	// Force the cursor past the snapshot seq via a live event.
	c := New(store, &fakeResolver{accounts: map[string]Account{
		testMailbox: {AccountID: testAccountID, NodeID: testNodeID, TenantID: testTenantID},
	}}, nil)
	c.now = func() time.Time { return time.Date(2026, 5, 25, 11, 0, 0, 0, time.UTC) }
	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(20, "uid-live")})
	require.NoError(t, err)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, res.PullsCommitted)
	require.Equal(t, 1, res.PullsFailed)
	require.Equal(t, 0, res.RecordsApplied)
	require.Equal(t, 1, res.RecordsSkippedStale)

	// Cursor stays at the live-event seq.
	require.Equal(t, int64(20), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	_, ok := store.contact(testContactKey("uid-live"))
	require.True(t, ok)
	_, ok = store.contact(testContactKey("uid-old"))
	require.False(t, ok)
	require.NotNil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_RunOnceEmptyStreamClearsResync(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindRecipient}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsCommitted)
	require.Equal(t, 0, res.RecordsApplied)
	require.Nil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}))
}

func TestSnapshotter_RunOnceMalformedRecordDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	bad := &SnapshotRecord{
		Kind: SnapshotKindContact,
		Seq:  6,
		Metadata: map[string]string{
			"addressbook_slug": "contacts",
			// missing uid + resource_name → malformed
		},
	}
	good := snapshotContactRecord(6, "uid-after-bad")
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{bad, good},
	})
	s, store, _ := newTestSnapshotter(client)

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.RecordsApplied)
	require.Equal(t, 1, res.RecordsDroppedMalformed)

	_, ok := store.contact(contactRowKey{
		AccountID: testAccountID, AddressbookSlug: "contacts",
		ResourceName: "uid-after-bad.vcf", UID: "uid-after-bad",
	})
	require.True(t, ok)
}

func TestSnapshotter_RunOnceDialErrorLeavesResyncSet(t *testing.T) {
	t.Parallel()
	s, store, _ := newTestSnapshotter(nil)
	s.dialFn = func(_ context.Context, _ uuid.UUID) (SnapshotClient, error) {
		return nil, errors.New("dial: connection refused")
	}

	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsFailed)
	require.NotNil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_RunOnceMultiplePendingRowsProcessed(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(
		// First call: addressbook snapshot (older resync stamp).
		snapshotProgram{records: []*SnapshotRecord{snapshotContactRecord(3, "uid-1")}},
		// Second call: recipient snapshot (newer resync stamp).
		snapshotProgram{records: []*SnapshotRecord{snapshotRecipientRecord(4, "snap@example.org", 1)}},
	)
	s, store, _ := newTestSnapshotter(client)

	// Advance the clock between RequestResync calls so the pending
	// resync queue has a deterministic oldest-first ordering;
	// otherwise both rows share a timestamp and the apply order is
	// non-deterministic.
	calls := 0
	base := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time {
		t := base.Add(time.Duration(calls) * time.Second)
		calls++
		return t
	}
	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))
	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindRecipient}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, res.PullsAttempted)
	require.Equal(t, 2, res.PullsCommitted)
	require.Equal(t, 2, res.RecordsApplied)

	require.Equal(t, int64(3), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
	require.Equal(t, int64(4), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient,
	}))
}

func TestSnapshotter_RunOnceHonoursConcurrencyCap(t *testing.T) {
	t.Parallel()
	client := newBlockingSnapshotClient()
	store := newFakeStore()
	lookup := &fakeAccountLookup{byID: map[uuid.UUID]AccountAddress{}}
	s := NewSnapshotter(store, lookup, func(_ context.Context, _ uuid.UUID) (SnapshotClient, error) {
		return client, nil
	}, nil)
	s.concurrency = 2

	for i := 0; i < 5; i++ {
		accountID := uuid.New()
		lookup.byID[accountID] = AccountAddress{
			AccountID: accountID,
			NodeID:    testNodeID,
			TenantID:  testTenantID,
			Mailbox:   "user-" + intToString(int64(i)) + "@example.org",
		}
		require.NoError(t, s.RequestResync(t.Context(), accountID, []EventKind{KindRecipient}))
	}

	done := make(chan struct{})
	var (
		stats PullStats
		err   error
	)
	go func() {
		stats, err = s.RunOnce(t.Context())
		close(done)
	}()

	client.waitForInFlight(t, 2)
	require.Equal(t, 2, client.currentInFlight())
	close(client.release)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunOnce did not finish after releasing snapshot streams")
	}

	require.NoError(t, err)
	require.Equal(t, 5, stats.PullsAttempted)
	require.Equal(t, 5, stats.PullsCommitted)
	require.LessOrEqual(t, client.maxObserved(), 2)
}

func TestSnapshotter_RunOnceContactSeqRecordedOnAddressbookCursor(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{snapshotContactRecord(11, "uid-only")},
	})
	s, store, _ := newTestSnapshotter(client)

	// RequestResync with KindContact must still pull under the
	// agent's SnapshotKindContact and write the seq to the
	// addressbook cursor (the agent's CardDAV sequence is
	// collection-scoped, matching the consumer's mapping).
	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindContact}))

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.RecordsApplied)

	require.Equal(t, int64(11), store.seqValue(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}

func TestSnapshotter_PollLoopExitsOnContextCancel(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient()
	s, _, _ := newTestSnapshotter(client)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, time.Millisecond)
	}()

	// Let a few poll ticks happen then cancel.
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit after context cancel")
	}
}

func TestSnapshotter_AccountLookupErrorPropagates(t *testing.T) {
	t.Parallel()
	client := newFakeSnapshotClient(snapshotProgram{
		records: []*SnapshotRecord{snapshotContactRecord(1, "uid-z")},
	})
	s, store, lookup := newTestSnapshotter(client)
	require.NoError(t, s.RequestResync(t.Context(), testAccountID, []EventKind{KindAddressbook}))

	// Flip the lookup to a transient error before RunOnce runs.
	lookup.lastErr = errors.New("lookup: db unreachable")

	res, err := s.RunOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.PullsFailed)
	require.NotNil(t, store.resyncStamp(SeqKey{
		NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook,
	}))
}
