package indexsync

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/index"
)

// MemStore is a goroutine-safe in-memory index.Store that mirrors
// the C0 schema's unique-key behaviour:
//
//   - webmail_index_seq:    UNIQUE (node_id, account_id, kind)
//   - webmail_contact_index: UNIQUE (account_id, addressbook_slug, resource_name)
//     UNIQUE (account_id, addressbook_slug, uid)
//   - webmail_recipient_index: UNIQUE (account_id, email_lower)
//   - webmail_draft_index:   UNIQUE (account_id, draft_id)
//
// Per-key locking is enforced via a per-seq-row mutex so two
// concurrent ApplyBatch calls for the same (node, account, kind)
// triple serialise the same way pgxpool's SELECT ... FOR UPDATE
// path does in production. The store also enforces the C0 row
// lifecycle (transaction-scoped write buffering, rollback on apply
// error) so the harness's lag measurement reflects the same
// fsync-equivalent boundary that a real commit would surface.
type MemStore struct {
	rootMu sync.Mutex

	seqRows    map[index.SeqKey]*seqRow
	contacts   map[contactKey]index.ContactRow
	recipients map[recipientKey]index.RecipientRow
	drafts     map[index.DraftKey]index.DraftRow
}

type seqRow struct {
	mu                sync.Mutex
	lastSeq           int64
	lastAppliedAt     time.Time
	resyncRequestedAt *time.Time
}

type contactKey struct {
	AccountID       uuid.UUID
	AddressbookSlug string
	ResourceName    string
	UID             string
}

type recipientKey struct {
	AccountID  uuid.UUID
	EmailLower string
}

type seqEntry struct {
	key index.SeqKey
	row *seqRow
}

// NewMemStore returns an empty in-memory store ready for the
// harness or for unit tests that want the same C0 contract
// surface without a Postgres dependency.
func NewMemStore() *MemStore {
	return &MemStore{
		seqRows:    make(map[index.SeqKey]*seqRow),
		contacts:   make(map[contactKey]index.ContactRow),
		recipients: make(map[recipientKey]index.RecipientRow),
		drafts:     make(map[index.DraftKey]index.DraftRow),
	}
}

// WithSeqLock implements index.Store. The supplied fn observes the
// current lastSeq, makes its projection writes via the returned
// SeqTx, and returns a SeqDecision. The decision drives the
// post-commit advance of last_seq / resync_requested_at, matching
// what PGStore does inside a real Postgres transaction.
func (s *MemStore) WithSeqLock(ctx context.Context, key index.SeqKey, fn func(tx index.SeqTx, lastSeq int64) (index.SeqDecision, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.rootMu.Lock()
	row, ok := s.seqRows[key]
	if !ok {
		row = &seqRow{}
		s.seqRows[key] = row
	}
	s.rootMu.Unlock()

	row.mu.Lock()
	defer row.mu.Unlock()

	tx := &memTx{store: s, key: key}
	decision, err := fn(tx, row.lastSeq)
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
		return errors.New("indexsync: SeqDecision cannot both request and clear resync")
	}
	if decision.NewSeq > 0 && decision.NewSeq > row.lastSeq {
		row.lastSeq = decision.NewSeq
		row.lastAppliedAt = decision.AppliedTimestamp
	}
	if decision.ResyncRequested {
		t := decision.AppliedTimestamp
		row.resyncRequestedAt = &t
	}
	if decision.ResyncCleared {
		row.resyncRequestedAt = nil
	}
	tx.commit()
	return nil
}

// ListPendingResync implements index.Store.
func (s *MemStore) ListPendingResync(ctx context.Context) ([]index.PendingResync, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries := s.seqEntries()
	out := make([]index.PendingResync, 0)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry.row.mu.Lock()
		if entry.row.resyncRequestedAt != nil {
			out = append(out, index.PendingResync{
				NodeID:            entry.key.NodeID,
				AccountID:         entry.key.AccountID,
				Kind:              entry.key.Kind,
				LastSeq:           entry.row.lastSeq,
				ResyncRequestedAt: *entry.row.resyncRequestedAt,
			})
		}
		entry.row.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ResyncRequestedAt.Before(out[j].ResyncRequestedAt)
	})
	return out, nil
}

func (s *MemStore) seqEntries() []seqEntry {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	out := make([]seqEntry, 0, len(s.seqRows))
	for key, row := range s.seqRows {
		out = append(out, seqEntry{key: key, row: row})
	}
	return out
}

func (s *MemStore) seqRow(key index.SeqKey) (*seqRow, bool) {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	row, ok := s.seqRows[key]
	return row, ok
}

// ContactCount returns the row count of webmail_contact_index for
// account_id. Test-only inspection helper.
func (s *MemStore) ContactCount(accountID uuid.UUID) int {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	n := 0
	for k := range s.contacts {
		if k.AccountID == accountID {
			n++
		}
	}
	return n
}

// RecipientCount returns the row count of webmail_recipient_index
// for account_id.
func (s *MemStore) RecipientCount(accountID uuid.UUID) int {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	n := 0
	for k := range s.recipients {
		if k.AccountID == accountID {
			n++
		}
	}
	return n
}

// TotalRecipients returns the total number of recipient rows
// across every account. The harness uses this to verify the
// consumer actually applied every event from the run.
func (s *MemStore) TotalRecipients() int {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	return len(s.recipients)
}

// SeqValue returns the persisted last_seq for the supplied key,
// or 0 when the row has never been seen.
func (s *MemStore) SeqValue(key index.SeqKey) int64 {
	row, ok := s.seqRow(key)
	if !ok {
		return 0
	}
	row.mu.Lock()
	defer row.mu.Unlock()
	return row.lastSeq
}

// SeqLastAppliedAt returns the last_applied_at stamp for the
// supplied key. Zero time if the row has never been applied.
// Mirrors the C0 column webmail_index_seq.last_applied_at so a
// harness asserting "row landed by deadline X" can read the same
// field PGStore writes.
func (s *MemStore) SeqLastAppliedAt(key index.SeqKey) time.Time {
	row, ok := s.seqRow(key)
	if !ok {
		return time.Time{}
	}
	row.mu.Lock()
	defer row.mu.Unlock()
	return row.lastAppliedAt
}

// memTx buffers projection writes and applies them at commit time
// so a rollback or transient error inside fn leaves the store
// untouched. The contract mirrors the per-event Postgres
// transaction PGStore opens for every WithSeqLock call.
type memTx struct {
	store *MemStore
	key   index.SeqKey

	clearContacts     bool
	upsertContacts    []index.ContactRow
	deleteContacts    []index.ContactKey
	deleteAddressbook []index.AddressbookKey
	clearRecipients   bool
	upsertRecipients  []index.RecipientRow
	upsertDrafts      []index.DraftRow
	deleteDrafts      []index.DraftKey
}

func (t *memTx) ClearContacts(_ context.Context, accountID uuid.UUID) error {
	if accountID != t.key.AccountID || t.key.Kind != index.KindAddressbook {
		return errors.New("indexsync: contact clear outside locked tuple")
	}
	t.clearContacts = true
	return nil
}

func (t *memTx) UpsertContact(_ context.Context, row index.ContactRow) error {
	if row.AccountID != t.key.AccountID || t.key.Kind != index.KindAddressbook {
		return errors.New("indexsync: contact upsert outside locked tuple")
	}
	t.upsertContacts = append(t.upsertContacts, row)
	return nil
}

func (t *memTx) DeleteContact(_ context.Context, key index.ContactKey) error {
	if key.AccountID != t.key.AccountID || t.key.Kind != index.KindAddressbook {
		return errors.New("indexsync: contact delete outside locked tuple")
	}
	t.deleteContacts = append(t.deleteContacts, key)
	return nil
}

func (t *memTx) DeleteAddressbook(_ context.Context, key index.AddressbookKey) error {
	if key.AccountID != t.key.AccountID || t.key.Kind != index.KindAddressbook {
		return errors.New("indexsync: addressbook delete outside locked tuple")
	}
	t.deleteAddressbook = append(t.deleteAddressbook, key)
	return nil
}

func (t *memTx) ClearRecipients(_ context.Context, accountID uuid.UUID) error {
	if accountID != t.key.AccountID || t.key.Kind != index.KindRecipient {
		return errors.New("indexsync: recipient clear outside locked tuple")
	}
	t.clearRecipients = true
	return nil
}

func (t *memTx) UpsertRecipient(_ context.Context, row index.RecipientRow) error {
	if row.AccountID != t.key.AccountID || t.key.Kind != index.KindRecipient {
		return errors.New("indexsync: recipient upsert outside locked tuple")
	}
	t.upsertRecipients = append(t.upsertRecipients, row)
	return nil
}

func (t *memTx) ApplyDraftChanged(_ context.Context, row index.DraftRow) error {
	if row.AccountID != t.key.AccountID || t.key.Kind != index.KindDraft {
		return errors.New("indexsync: draft write outside locked tuple")
	}
	t.upsertDrafts = append(t.upsertDrafts, row)
	return nil
}

func (t *memTx) ApplyDraftDeleted(_ context.Context, key index.DraftKey) error {
	if key.AccountID != t.key.AccountID || t.key.Kind != index.KindDraft {
		return errors.New("indexsync: draft delete outside locked tuple")
	}
	t.deleteDrafts = append(t.deleteDrafts, key)
	return nil
}

func (t *memTx) commit() {
	t.store.rootMu.Lock()
	defer t.store.rootMu.Unlock()
	if t.clearContacts {
		for k := range t.store.contacts {
			if k.AccountID == t.key.AccountID {
				delete(t.store.contacts, k)
			}
		}
	}
	for _, row := range t.upsertContacts {
		// C0 enforces uniqueness on (account_id, addressbook_slug,
		// resource_name) AND (account_id, addressbook_slug, uid).
		// Mirror both by deleting any preexisting row that
		// conflicts on either constraint before inserting.
		for k := range t.store.contacts {
			if k.AccountID == row.AccountID && k.AddressbookSlug == row.AddressbookSlug {
				if k.ResourceName == row.ResourceName || k.UID == row.UID {
					delete(t.store.contacts, k)
				}
			}
		}
		k := contactKey{
			AccountID:       row.AccountID,
			AddressbookSlug: row.AddressbookSlug,
			ResourceName:    row.ResourceName,
			UID:             row.UID,
		}
		t.store.contacts[k] = row
	}
	for _, key := range t.deleteContacts {
		for k := range t.store.contacts {
			if k.AccountID != key.AccountID || k.AddressbookSlug != key.AddressbookSlug {
				continue
			}
			if (key.ResourceName != "" && k.ResourceName == key.ResourceName) ||
				(key.UID != "" && k.UID == key.UID) {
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
		k := recipientKey{AccountID: row.AccountID, EmailLower: row.EmailLower}
		t.store.recipients[k] = row
	}
	for _, row := range t.upsertDrafts {
		k := index.DraftKey{AccountID: row.AccountID, DraftID: row.DraftID}
		t.store.drafts[k] = row
	}
	for _, key := range t.deleteDrafts {
		delete(t.store.drafts, key)
	}
}

func (t *memTx) rollback() {
	t.clearContacts = false
	t.upsertContacts = nil
	t.deleteContacts = nil
	t.deleteAddressbook = nil
	t.clearRecipients = false
	t.upsertRecipients = nil
	t.upsertDrafts = nil
	t.deleteDrafts = nil
}
