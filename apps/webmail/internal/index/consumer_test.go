package index

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// fakeStore mirrors the C0 unique-key constraints on the three
// projection tables and serialises seq-row access with a per-key
// mutex so the consumer's locking contract is exercised the same way
// as Postgres' SELECT ... FOR UPDATE.
type fakeStore struct {
	mu sync.Mutex

	seqRows    map[seqRowKey]*seqRow
	contacts   map[contactRowKey]ContactRow
	recipients map[recipientRowKey]RecipientRow
	drafts     map[DraftKey]DraftRow
	failNextTx bool
}

// seqRowKey is a struct alias of SeqKey so the test fake can use
// SeqKey values directly as map keys without re-typing fields.
type seqRowKey = SeqKey

type seqRow struct {
	LastSeq           int64
	LastAppliedAt     time.Time
	ResyncRequestedAt *time.Time
	mu                sync.Mutex
}

// contactRowKey + recipientRowKey are struct aliases so test helpers
// can construct map keys from the public ContactKey / RecipientRow
// types without re-typing fields.
type contactRowKey = ContactKey

type recipientRowKey struct {
	AccountID  uuid.UUID
	EmailLower string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		seqRows:    make(map[seqRowKey]*seqRow),
		contacts:   make(map[contactRowKey]ContactRow),
		recipients: make(map[recipientRowKey]RecipientRow),
		drafts:     make(map[DraftKey]DraftRow),
	}
}

func (f *fakeStore) WithSeqLock(ctx context.Context, key SeqKey, fn func(tx SeqTx, lastSeq int64) (SeqDecision, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.failNextTx {
		f.failNextTx = false
		return errors.New("fake: transient db error")
	}
	f.mu.Lock()
	row, ok := f.seqRows[key]
	if !ok {
		row = &seqRow{}
		f.seqRows[key] = row
	}
	f.mu.Unlock()

	row.mu.Lock()
	defer row.mu.Unlock()

	tx := &fakeTx{store: f, key: key}
	decision, err := fn(tx, row.LastSeq)
	if err != nil {
		tx.rollback()
		return err
	}
	if decision.Skip {
		tx.rollback()
		return nil
	}
	if decision.ResyncRequested && decision.ResyncCleared {
		tx.rollback()
		return errors.New("fake: SeqDecision cannot both request and clear resync")
	}
	if decision.NewSeq > 0 && decision.NewSeq > row.LastSeq {
		row.LastSeq = decision.NewSeq
		row.LastAppliedAt = decision.AppliedTimestamp
	}
	if decision.ResyncRequested {
		t := decision.AppliedTimestamp
		row.ResyncRequestedAt = &t
	}
	if decision.ResyncCleared {
		row.ResyncRequestedAt = nil
	}
	tx.commit()
	return nil
}

func (f *fakeStore) ListPendingResync(ctx context.Context) ([]PendingResync, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []PendingResync
	for key, row := range f.seqRows {
		if row.ResyncRequestedAt == nil {
			continue
		}
		out = append(out, PendingResync{
			NodeID:            key.NodeID,
			AccountID:         key.AccountID,
			Kind:              key.Kind,
			LastSeq:           row.LastSeq,
			ResyncRequestedAt: *row.ResyncRequestedAt,
		})
	}
	// Sort oldest-first to mirror the production store contract.
	sort.Slice(out, func(i, j int) bool {
		return out[i].ResyncRequestedAt.Before(out[j].ResyncRequestedAt)
	})
	return out, nil
}

func (f *fakeStore) seqValue(key SeqKey) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row, ok := f.seqRows[key]; ok {
		return row.LastSeq
	}
	return 0
}

func (f *fakeStore) resyncStamp(key SeqKey) *time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.seqRows[key]
	if !ok || row.ResyncRequestedAt == nil {
		return nil
	}
	t := *row.ResyncRequestedAt
	return &t
}

func (f *fakeStore) contact(key contactRowKey) (ContactRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.contacts[key]
	return row, ok
}

func (f *fakeStore) recipient(key recipientRowKey) (RecipientRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.recipients[key]
	return row, ok
}

func (f *fakeStore) draft(key DraftKey) (DraftRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.drafts[key]
	return row, ok
}

// fakeTx buffers writes and applies them at commit so a rollback or
// a transient error inside fn leaves the store untouched — same
// transactional contract a real pgx.Tx provides.
type fakeTx struct {
	store *fakeStore
	key   SeqKey

	clearContacts     bool
	upsertContacts    []ContactRow
	deleteContacts    []ContactKey
	deleteAddressbook []AddressbookKey
	clearRecipients   bool
	upsertRecipients  []RecipientRow
	upsertDrafts      []DraftRow
	deleteDrafts      []DraftKey
}

func (t *fakeTx) ClearContacts(_ context.Context, accountID uuid.UUID) error {
	if accountID != t.key.AccountID || t.key.Kind != KindAddressbook {
		return errors.New("fake: contact clear outside locked tuple")
	}
	t.clearContacts = true
	return nil
}

func (t *fakeTx) UpsertContact(_ context.Context, row ContactRow) error {
	t.upsertContacts = append(t.upsertContacts, row)
	return nil
}

func (t *fakeTx) DeleteContact(_ context.Context, key ContactKey) error {
	t.deleteContacts = append(t.deleteContacts, key)
	return nil
}

func (t *fakeTx) DeleteAddressbook(_ context.Context, key AddressbookKey) error {
	t.deleteAddressbook = append(t.deleteAddressbook, key)
	return nil
}

func (t *fakeTx) ClearRecipients(_ context.Context, accountID uuid.UUID) error {
	if accountID != t.key.AccountID || t.key.Kind != KindRecipient {
		return errors.New("fake: recipient clear outside locked tuple")
	}
	t.clearRecipients = true
	return nil
}

func (t *fakeTx) UpsertRecipient(_ context.Context, row RecipientRow) error {
	t.upsertRecipients = append(t.upsertRecipients, row)
	return nil
}

func (t *fakeTx) ApplyDraftChanged(_ context.Context, row DraftRow) error {
	if row.AccountID != t.key.AccountID || t.key.Kind != KindDraft {
		return errors.New("fake: draft write outside locked tuple")
	}
	t.upsertDrafts = append(t.upsertDrafts, row)
	return nil
}

func (t *fakeTx) ApplyDraftDeleted(_ context.Context, key DraftKey) error {
	if key.AccountID != t.key.AccountID || t.key.Kind != KindDraft {
		return errors.New("fake: draft delete outside locked tuple")
	}
	t.deleteDrafts = append(t.deleteDrafts, key)
	return nil
}

func (t *fakeTx) commit() {
	t.store.mu.Lock()
	defer t.store.mu.Unlock()
	if t.clearContacts {
		for k := range t.store.contacts {
			if k.AccountID == t.key.AccountID {
				delete(t.store.contacts, k)
			}
		}
	}
	for _, row := range t.upsertContacts {
		for k := range t.store.contacts {
			if k.AccountID == row.AccountID &&
				k.AddressbookSlug == row.AddressbookSlug &&
				(k.ResourceName == row.ResourceName || k.UID == row.UID) {
				delete(t.store.contacts, k)
			}
		}
		k := contactRowKey{
			AccountID:       row.AccountID,
			AddressbookSlug: row.AddressbookSlug,
			ResourceName:    row.ResourceName,
			UID:             row.UID,
		}
		t.store.contacts[k] = row
	}
	for _, key := range t.deleteContacts {
		for k := range t.store.contacts {
			if k.AccountID == key.AccountID &&
				k.AddressbookSlug == key.AddressbookSlug &&
				((key.ResourceName != "" && k.ResourceName == key.ResourceName) ||
					(key.UID != "" && k.UID == key.UID)) {
				delete(t.store.contacts, k)
			}
		}
	}
	for _, key := range t.deleteAddressbook {
		for k := range t.store.contacts {
			if k.AccountID == key.AccountID && k.AddressbookSlug == key.AddressbookSlug {
				delete(t.store.contacts, k)
			}
		}
	}
	if t.clearRecipients {
		for k := range t.store.recipients {
			if k.AccountID == t.key.AccountID {
				delete(t.store.recipients, k)
			}
		}
	}
	for _, row := range t.upsertRecipients {
		k := recipientRowKey{AccountID: row.AccountID, EmailLower: row.EmailLower}
		t.store.recipients[k] = row
	}
	for _, row := range t.upsertDrafts {
		k := DraftKey{AccountID: row.AccountID, DraftID: row.DraftID}
		t.store.drafts[k] = row
	}
	for _, key := range t.deleteDrafts {
		delete(t.store.drafts, key)
	}
}

func (t *fakeTx) rollback() {
	t.clearContacts = false
	t.upsertContacts = nil
	t.deleteContacts = nil
	t.deleteAddressbook = nil
	t.clearRecipients = false
	t.upsertRecipients = nil
	t.upsertDrafts = nil
	t.deleteDrafts = nil
}

// fakeResolver returns a fixed (account, node) for every known
// mailbox and ErrAccountNotFound for everything else.
type fakeResolver struct {
	accounts map[string]Account
}

func (r *fakeResolver) ResolveByMailbox(_ context.Context, mailbox string) (Account, error) {
	if a, ok := r.accounts[mailbox]; ok {
		return a, nil
	}
	return Account{}, ErrAccountNotFound
}

// ---------- helpers ----------

var (
	testNodeID    = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	testAccountID = uuid.MustParse("00000000-0000-0000-0000-000000000002")
	testMailbox   = "alice@example.org"
	testTenantID  = "tenant-alice"
)

func newTestConsumer() (*Consumer, *fakeStore, *fakeResolver) {
	store := newFakeStore()
	resolver := &fakeResolver{accounts: map[string]Account{
		testMailbox: {AccountID: testAccountID, NodeID: testNodeID, TenantID: testTenantID},
	}}
	c := New(store, resolver, nil)
	c.now = func() time.Time { return time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC) }
	return c, store, resolver
}

func contactChangedEvent(seq int64, uidStr string) Event {
	return Event{
		NodeID:     testNodeID,
		EventID:    "evt-" + uidStr + "-" + intToString(seq),
		Type:       TypeContactChanged,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 9, 59, 59, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":        testTenantID,
			"kind":             string(KindContact),
			"seq":              intToString(seq),
			"addressbook_slug": "contacts",
			"uid":              uidStr,
			"etag":             `"etag-` + uidStr + `"`,
			"resource_name":    uidStr + ".vcf",
			"formatted_name":   "Alice " + uidStr,
			"primary_email":    "alice+" + uidStr + "@example.org",
		},
	}
}

func contactDeletedEvent(seq int64, uidStr string) Event {
	return Event{
		NodeID:     testNodeID,
		EventID:    "evt-del-" + uidStr,
		Type:       TypeContactDeleted,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 9, 59, 59, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":        testTenantID,
			"kind":             string(KindContact),
			"seq":              intToString(seq),
			"addressbook_slug": "contacts",
			"resource_name":    uidStr + ".vcf",
		},
	}
}

func testContactKey(uidStr string) contactRowKey {
	return contactRowKey{
		AccountID:       testAccountID,
		AddressbookSlug: "contacts",
		ResourceName:    uidStr + ".vcf",
		UID:             uidStr,
	}
}

func intToString(n int64) string {
	return strconv.FormatInt(n, 10)
}

// ---------- tests ----------

func TestConsumer_AppliesContactChangedFirstSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(7, "uid-A")

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)
	require.Equal(t, 0, stats.CountSkippedStale)
	require.Equal(t, 0, stats.CountFailed)

	row, ok := store.contact(testContactKey("uid-A"))
	require.True(t, ok)
	require.Equal(t, "uid-A.vcf", row.ResourceName)
	require.Equal(t, "Alice uid-A", row.FormattedName)
	require.Equal(t, "alice+uid-a@example.org", row.PrimaryEmail)
	require.Equal(t, []string{"alice+uid-a@example.org"}, row.EmailsLower)

	require.Equal(t, int64(7), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_SkipsStaleContactEvent(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev1 := contactChangedEvent(10, "uid-B")
	ev2 := contactChangedEvent(5, "uid-B")
	ev2.Metadata["formatted_name"] = "Replay overwrites should not happen"

	stats, err := c.ApplyBatch(t.Context(), []Event{ev1, ev2})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)
	require.Equal(t, 1, stats.CountSkippedStale)

	row, ok := store.contact(testContactKey("uid-B"))
	require.True(t, ok)
	require.Equal(t, "Alice uid-B", row.FormattedName, "stale event must not overwrite")
	require.Equal(t, int64(10), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_SkipsEqualSeqAsStale(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	ev := contactChangedEvent(3, "uid-C")
	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	// Same seq: must be classified as stale, not re-applied.
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountSkippedStale)
	require.Equal(t, 0, stats.CountApplied)
}

func TestConsumer_AppliesContactDeletedAndAdvancesSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	_, err := c.ApplyBatch(t.Context(), []Event{
		contactChangedEvent(1, "uid-D"),
		contactDeletedEvent(2, "uid-D"),
	})
	require.NoError(t, err)

	_, ok := store.contact(testContactKey("uid-D"))
	require.False(t, ok, "row must be deleted")
	require.Equal(t, int64(2), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_AddressbookChangedIsNoOpButAdvancesSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-abk",
		Type:       TypeAddressbookChanged,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 9, 59, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":        testTenantID,
			"kind":             string(KindAddressbook),
			"seq":              "12",
			"addressbook_slug": "contacts",
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)
	require.Equal(t, int64(12), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_AddressbookDeletedCascadesContacts(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	_, err := c.ApplyBatch(t.Context(), []Event{
		contactChangedEvent(1, "uid-E1"),
		contactChangedEvent(2, "uid-E2"),
	})
	require.NoError(t, err)

	del := Event{
		NodeID:     testNodeID,
		EventID:    "evt-abk-del",
		Type:       TypeAddressbookDeleted,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":        testTenantID,
			"kind":             string(KindAddressbook),
			"seq":              "5",
			"addressbook_slug": "contacts",
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{del})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	_, ok1 := store.contact(testContactKey("uid-E1"))
	_, ok2 := store.contact(testContactKey("uid-E2"))
	require.False(t, ok1)
	require.False(t, ok2)
	require.Equal(t, int64(5), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_AddressbookDeleteSeqSuppressesOlderContactChange(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	del := Event{
		NodeID:     testNodeID,
		EventID:    "evt-abk-del-order",
		Type:       TypeAddressbookDeleted,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":        testTenantID,
			"kind":             string(KindAddressbook),
			"seq":              "5",
			"addressbook_slug": "contacts",
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{del, contactChangedEvent(4, "uid-old")})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)
	require.Equal(t, 1, stats.CountSkippedStale)

	_, ok := store.contact(testContactKey("uid-old"))
	require.False(t, ok, "older contact event must not resurrect a deleted addressbook")
	require.Equal(t, int64(5), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_RecipientChangedTakesEventValues(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-rcp",
		Type:       TypeRecipientChanged,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 9, 30, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":    testTenantID,
			"kind":         string(KindRecipient),
			"seq":          "1",
			"email_lower":  "bob@example.com",
			"display_name": "Bob Smith",
			"hit_count":    "42",
			"last_seen_at": "2026-05-25T09:30:00Z",
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	row, ok := store.recipient(recipientRowKey{AccountID: testAccountID, EmailLower: "bob@example.com"})
	require.True(t, ok)
	require.Equal(t, int64(42), row.HitCount)
	require.Equal(t, "Bob Smith", row.DisplayName)
	require.True(t, row.LastSeenAt.Equal(time.Date(2026, 5, 25, 9, 30, 0, 0, time.UTC)))
}

func TestConsumer_ResyncRequiredStampsAllKinds(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	// Seed a contact so the seq cursor is non-zero — resync must
	// NOT clear it.
	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(9, "uid-R")})
	require.NoError(t, err)
	priorSeq := store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook})

	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-resync",
		Type:       TypeDavResyncRequired,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 25, 9, 45, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":   testTenantID,
			"seq":         "0",
			"occurred_at": "2026-05-25T09:45:00Z",
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	for _, k := range []EventKind{KindContact, KindAddressbook, KindRecipient} {
		stamp := store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: k})
		require.NotNil(t, stamp, "kind %s should be marked for resync", k)
	}
	// KindDraft is intentionally NOT in the blanket-resync set yet —
	// there's no draft snapshot story on the agent, so a blanket
	// resync stamp for draft would queue snapshot requests the
	// agent rejects.
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
	// last_seq must not be cleared by resync.
	require.Equal(t, priorSeq, store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_ResyncRequiredKindScopedHonoursMetadata(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-resync-rec",
		Type:       TypeDavResyncRequired,
		ResourceID: testMailbox,
		Metadata: map[string]string{
			"tenant_id": testTenantID,
			"kind":      string(KindRecipient),
		},
	}
	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	require.NotNil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindContact}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_ResyncRequiredDraftKindDoesNotStampUnsupportedSnapshot(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-resync-draft",
		Type:       TypeDavResyncRequired,
		ResourceID: testMailbox,
		Metadata: map[string]string{
			"tenant_id": testTenantID,
			"kind":      string(KindDraft),
		},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountFailed)

	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindContact}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient}))
}

func TestConsumer_ResyncRequiredContactKindUsesAddressbookSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-resync-contact",
		Type:       TypeDavResyncRequired,
		ResourceID: testMailbox,
		Metadata: map[string]string{
			"tenant_id": testTenantID,
			"kind":      string(KindContact),
		},
	}
	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	require.NotNil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindContact}))
	require.Nil(t, store.resyncStamp(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindRecipient}))
}

func TestConsumer_NodeIDMismatchIsPermanentDropAndAdvancesSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	wrongNode := uuid.MustParse("00000000-0000-0000-0000-00000000ffff")
	ev := contactChangedEvent(4, "uid-Z")
	ev.NodeID = wrongNode

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)

	// Projection row must not exist.
	_, ok := store.contact(testContactKey("uid-Z"))
	require.False(t, ok)
	// Seq cursor under the wrong-node tuple must have advanced so
	// the agent stops re-sending the same event id.
	require.Equal(t, int64(4), store.seqValue(SeqKey{NodeID: wrongNode, AccountID: testAccountID, Kind: KindAddressbook}))
	// Seq cursor under the correct-node tuple must NOT be touched.
	require.Equal(t, int64(0), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_TenantIDMismatchIsPermanentDropAndAdvancesSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(6, "uid-tenant")
	ev.Metadata["tenant_id"] = "tenant-other"

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)

	_, ok := store.contact(testContactKey("uid-tenant"))
	require.False(t, ok)
	require.Equal(t, int64(6), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_MissingTenantIDIsPermanentDropAndAdvancesSeq(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(6, "uid-no-tenant")
	delete(ev.Metadata, "tenant_id")

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)

	_, ok := store.contact(testContactKey("uid-no-tenant"))
	require.False(t, ok)
	require.Equal(t, int64(6), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_UnknownMailboxIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	ev := contactChangedEvent(1, "uid-X")
	ev.ResourceID = "ghost@example.org"

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountFailed)
	require.Equal(t, 0, stats.CountApplied)
}

func TestConsumer_MalformedSeqIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(1, "uid-Y")
	ev.Metadata["seq"] = "not-a-number"

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountFailed)
	_, ok := store.contact(testContactKey("uid-Y"))
	require.False(t, ok)
}

func TestConsumer_MalformedPayloadAdvancesSeqAndLogsPermanent(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(8, "uid-mal")
	delete(ev.Metadata, "uid") // contact event without uid is malformed

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)
	// The seq cursor must still advance so the broken event does
	// not loop forever.
	require.Equal(t, int64(8), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_UnsubscribedEventsAreIgnored(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := Event{
		NodeID:     testNodeID,
		EventID:    "evt-other",
		Type:       "webmail.unrelated.event",
		ResourceID: testMailbox,
		Metadata:   map[string]string{"seq": "99"},
	}
	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 0, stats.CountFailed)
	require.Equal(t, 0, stats.CountSkippedStale)
	require.Equal(t, int64(0), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindAddressbook}))
}

func TestConsumer_TransientStoreErrorPropagates(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	store.failNextTx = true
	ev := contactChangedEvent(1, "uid-T")

	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.Error(t, err)
}

func TestConsumer_TransientResolverErrorPropagates(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	c.resolver = &erroringResolver{err: errors.New("boom")}

	_, err := c.ApplyBatch(t.Context(), []Event{contactChangedEvent(1, "uid-A")})
	require.Error(t, err)
}

type erroringResolver struct{ err error }

func (r *erroringResolver) ResolveByMailbox(_ context.Context, _ string) (Account, error) {
	return Account{}, r.err
}

func TestConsumer_BatchStatsTracksMaxLag(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	now := time.Date(2026, 5, 25, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	ev1 := contactChangedEvent(1, "uid-lag-A")
	ev1.OccurredAt = now.Add(-1 * time.Second)
	ev2 := contactChangedEvent(2, "uid-lag-B")
	ev2.OccurredAt = now.Add(-3 * time.Second)
	ev3 := contactChangedEvent(3, "uid-lag-C")
	ev3.OccurredAt = now.Add(-2 * time.Second)

	stats, err := c.ApplyBatch(t.Context(), []Event{ev1, ev2, ev3})
	require.NoError(t, err)
	require.Equal(t, 3, stats.CountApplied)
	require.Equal(t, int64(3000), stats.MaxLagMillis)
}

func TestConsumer_EmailsLowerJSONArrayDeduped(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(1, "uid-multi")
	ev.Metadata["emails_lower"] = `["Alice@Example.org", "alice@example.org", "BOB@example.org"]`

	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	row, ok := store.contact(testContactKey("uid-multi"))
	require.True(t, ok)
	require.Equal(t, []string{"alice@example.org", "bob@example.org"}, row.EmailsLower)
}

func TestConsumer_EmailsLowerJSONMetadataKeyDeduped(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(1, "uid-json-key")
	delete(ev.Metadata, "primary_email")
	ev.Metadata["emails_lower_json"] = `["Alice@Example.org", "alice@example.org"]`

	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	row, ok := store.contact(testContactKey("uid-json-key"))
	require.True(t, ok)
	require.Equal(t, "alice@example.org", row.PrimaryEmail)
	require.Equal(t, []string{"alice@example.org"}, row.EmailsLower)
}

func TestConsumer_ContactWithoutEmailWritesEmptyJSONArray(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := contactChangedEvent(1, "uid-no-email")
	delete(ev.Metadata, "primary_email")

	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	row, ok := store.contact(testContactKey("uid-no-email"))
	require.True(t, ok)
	require.Empty(t, row.PrimaryEmail)
	require.Equal(t, []string{}, row.EmailsLower)
}

func TestEncodeEmailsLowerNilWritesJSONArray(t *testing.T) {
	t.Parallel()
	got, err := encodeEmailsLower(nil)
	require.NoError(t, err)
	require.Equal(t, "[]", got)
}

// --- D3 draft event consumer ---

var testDraftID = uuid.MustParse("00000000-0000-0000-0000-00000000d041")

func draftChangedEvent(seq int64, draftID uuid.UUID, revision string, hashes []string) Event {
	hashJSON, _ := jsonMarshalString(hashes)
	return Event{
		NodeID:     testNodeID,
		EventID:    "evt-draft-" + intToString(seq),
		Type:       TypeDraftChanged,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id":              testTenantID,
			"kind":                   string(KindDraft),
			"seq":                    intToString(seq),
			"draft_id":               draftID.String(),
			"revision":               revision,
			"subject":                "Hello",
			"to_preview":             "alice@example.org",
			"cc_preview":             "",
			"attachment_count":       intToString(int64(len(hashes))),
			"attachment_hashes_json": hashJSON,
			"updated_at":             "2026-05-26T12:00:00Z",
		},
	}
}

func draftDeletedEvent(seq int64, draftID uuid.UUID) Event {
	return Event{
		NodeID:     testNodeID,
		EventID:    "evt-draft-del-" + intToString(seq),
		Type:       TypeDraftDeleted,
		ResourceID: testMailbox,
		OccurredAt: time.Date(2026, 5, 26, 12, 1, 0, 0, time.UTC),
		Metadata: map[string]string{
			"tenant_id": testTenantID,
			"kind":      string(KindDraft),
			"seq":       intToString(seq),
			"draft_id":  draftID.String(),
		},
	}
}

func jsonMarshalString(v any) (string, error) {
	body, err := json.Marshal(v)
	return string(body), err
}

func TestConsumer_DraftChangedUpsertsIndexRow(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	hashes := []string{
		"0000000000000000000000000000000000000000000000000000000000000001",
		"0000000000000000000000000000000000000000000000000000000000000002",
	}
	ev := draftChangedEvent(7, testDraftID, "11:42", hashes)

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	row, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.True(t, ok)
	require.Equal(t, "11:42", row.Revision)
	require.Equal(t, "Hello", row.Subject)
	require.Equal(t, "alice@example.org", row.ToPreview)
	require.Equal(t, time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC), row.UpdatedAt)
	require.Equal(t, 2, row.AttachmentCount)
	require.Equal(t, hashes, row.AttachmentHashes)
	require.Equal(t, int64(7), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
}

func TestConsumer_DraftChangedUsesUpdatedAtMetadata(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := draftChangedEvent(8, testDraftID, "11:42", nil)
	ev.OccurredAt = time.Date(2026, 5, 26, 13, 0, 0, 0, time.UTC)
	ev.Metadata["occurred_at"] = "2026-05-26T13:00:00Z"
	ev.Metadata["updated_at"] = "2026-05-26T12:34:56Z"

	_, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)

	row, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.True(t, ok)
	require.Equal(t, time.Date(2026, 5, 26, 12, 34, 56, 0, time.UTC), row.UpdatedAt)
}

func TestConsumer_DraftDeletedRemovesIndexRow(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	_, err := c.ApplyBatch(t.Context(), []Event{
		draftChangedEvent(1, testDraftID, "11:42", nil),
		draftDeletedEvent(2, testDraftID),
	})
	require.NoError(t, err)

	_, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.False(t, ok, "draft row must be deleted")
	require.Equal(t, int64(2), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
}

func TestConsumer_DraftIsIdempotentUnderSeqReplay(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := draftChangedEvent(3, testDraftID, "9:17", nil)

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountApplied)

	// Same seq replayed must classify as stale and leave the row
	// untouched. A second-different-content event at the same seq
	// must not overwrite.
	ev2 := draftChangedEvent(3, testDraftID, "9:99", nil)
	ev2.Metadata["subject"] = "MUTATED"
	stats, err = c.ApplyBatch(t.Context(), []Event{ev2})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountSkippedStale)
	require.Equal(t, 0, stats.CountApplied)

	row, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.True(t, ok)
	require.Equal(t, "9:17", row.Revision, "stale replay must not overwrite revision")
	require.Equal(t, "Hello", row.Subject, "stale replay must not overwrite subject")
}

func TestConsumer_DraftMalformedRevisionIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := draftChangedEvent(4, testDraftID, "not-a-revision", nil)

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)

	_, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.False(t, ok)
	// Seq advances on permanent payload drop so the agent stops
	// resending the same event id.
	require.Equal(t, int64(4), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
}

func TestConsumer_DraftZeroRevisionIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, store, _ := newTestConsumer()
	ev := draftChangedEvent(5, testDraftID, "0:1", nil)

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 0, stats.CountApplied)
	require.Equal(t, 1, stats.CountFailed)

	_, ok := store.draft(DraftKey{AccountID: testAccountID, DraftID: testDraftID})
	require.False(t, ok)
	require.Equal(t, int64(5), store.seqValue(SeqKey{NodeID: testNodeID, AccountID: testAccountID, Kind: KindDraft}))
}

func TestConsumer_DraftAttachmentCountMismatchIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	ev := draftChangedEvent(6, testDraftID, "1:1", []string{
		"0000000000000000000000000000000000000000000000000000000000000001",
	})
	ev.Metadata["attachment_count"] = "5" // mismatches actual length

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountFailed)
}

func TestConsumer_DraftBadHashIsPermanentDrop(t *testing.T) {
	t.Parallel()
	c, _, _ := newTestConsumer()
	ev := draftChangedEvent(7, testDraftID, "1:1", []string{"not-a-hex-hash"})

	stats, err := c.ApplyBatch(t.Context(), []Event{ev})
	require.NoError(t, err)
	require.Equal(t, 1, stats.CountFailed)
}
