// Package index applies the panel's webmail composer-index event
// stream — the per-mailbox `webmail.<kind>.changed/.deleted` and
// `webmail.dav.resync_required` events the agent emits through
// ControlService.ReportEvents — to the three projection tables
// shipped in C0 (`webmail_contact_index`, `webmail_recipient_index`,
// `webmail_index_seq`).
//
// Event payload shape (the agent's metadata map, see
// phpanel-server-agent/internal/dav/emitter):
//
//	tenant_id        agent-side tenant identifier (auth boundary)
//	kind             "contact" | "addressbook" | "recipient" | "calendar" | "event"
//	seq              monotonic uint64 from .dav/.meta/seq.json
//	occurred_at      RFC3339Nano timestamp the agent stamped
//	addressbook_slug for contact/addressbook events: collection slug
//	resource_name    for contact events: the .vcf filename
//	uid              for contact events: vCard UID (validated)
//	etag             for contact events: ETag the agent assigned
//	formatted_name   for contact events: FN field (sanitised)
//	primary_email    for contact events: first lowercased EMAIL (sanitised)
//	emails_lower_json for contact events: optional JSON array of lowercased EMAIL values
//	email_lower      for recipient events: lowercased address
//	display_name     for recipient events: optional display name
//	hit_count        for recipient events: aggregate hit count (decimal)
//	last_seen_at     for recipient events: RFC3339Nano observation time
//
// The agent's recipient-history is append-only and pre-aggregated, so
// the recipient consumer trusts the event's hit_count and last_seen_at
// as the new state of the row.
//
// Per-event apply is wrapped in a single Postgres transaction that
// `SELECT ... FOR UPDATE`s the seq row for (node_id, account_id, kind),
// short-circuits when `event_seq <= last_seq`, otherwise applies the
// projection change and advances last_seq + last_applied_at atomically.
// The seq advance happens even for events whose payload turns into a
// no-op (`webmail.addressbook.changed`) so the consumer does not loop
// on the same row.
//
// Errors are classified:
//
//   - Transient (DB unavailable, lock timeout, context cancellation):
//     bubbles up; the caller is expected to retry the same event in a
//     subsequent batch.
//   - Permanent (unknown account, node_id mismatch, malformed payload):
//     logs a redacted WARN and advances last_seq so the consumer does
//     not loop. The event's email_lower / primary_email / etag never
//     reach the log; only event id + kind + node_id + account_id.
package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// EventKind is the panel-side enum for the seq table's `kind` column.
// The agent's event types are `webmail.<kind>.<verb>` and the
// consumer collapses them before touching the seq row. Contact and
// addressbook events share the addressbook stream because the agent's
// CardDAV sequence file is addressbook-scoped. Stage C0's CHECK
// constraint enforces the exact set on the DB side; this constant
// lets the consumer fail fast on a typo rather than during INSERT.
type EventKind string

const (
	// KindContact remains a DB-supported value for snapshot planning,
	// but live contact/addressbook events advance KindAddressbook.
	KindContact     EventKind = "contact"
	KindAddressbook EventKind = "addressbook"
	KindRecipient   EventKind = "recipient"
	// KindDraft is the seq cursor for `webmail.draft.changed` /
	// `webmail.draft.deleted` events the agent's draftimap wrapper
	// (D2) emits on every Save / Delete. Rows land in
	// `webmail_draft_index` (D0 migration).
	KindDraft EventKind = "draft"
)

// Event types this consumer subscribes to. The agent stamps every
// event with one of these in NodeEvent.EventType; anything else is
// passed through to other consumers and skipped here.
const (
	TypeContactChanged     = "webmail.contact.changed"
	TypeContactDeleted     = "webmail.contact.deleted"
	TypeAddressbookChanged = "webmail.addressbook.changed"
	TypeAddressbookDeleted = "webmail.addressbook.deleted"
	TypeRecipientChanged   = "webmail.recipient.changed"
	TypeDraftChanged       = "webmail.draft.changed"
	TypeDraftDeleted       = "webmail.draft.deleted"
	TypeDavResyncRequired  = "webmail.dav.resync_required"
)

// Event is the panel-side view of one row the ReportEvents handler
// committed to node_events. The wiring layer (C3) constructs these
// from the node_events row + the originating gRPC NodeID. Metadata
// is the raw key/value map the agent emitted.
type Event struct {
	NodeID     uuid.UUID
	EventID    string
	Type       string
	ResourceID string // mailbox address lower-cased (agent's resource_id)
	Metadata   map[string]string
	OccurredAt time.Time
}

// Account is the resolved tenant+account view the consumer needs to
// decide whether an event belongs to the account the agent claims.
// node_id is the panel's idea of where the mailbox lives; if the
// agent's NodeID disagrees the event is dropped as a permanent
// failure (auth boundary). TenantID is the agent-side tenant
// identifier the account is expected to use. AccountID is the
// email_accounts.id the projection tables key on.
type Account struct {
	AccountID uuid.UUID
	NodeID    uuid.UUID
	TenantID  string
}

// AccountResolver maps an event's `resource_id` (the mailbox address)
// to the (account_id, expected_node_id) tuple the panel knows for that
// mailbox. ErrAccountNotFound is the sentinel the consumer classifies
// as permanent; any other error is treated as transient.
type AccountResolver interface {
	ResolveByMailbox(ctx context.Context, mailbox string) (Account, error)
}

// ErrAccountNotFound is the resolver's permanent-failure sentinel.
var ErrAccountNotFound = errors.New("index: mailbox account not found")

// Store is the database surface this package needs. Production wires
// a pgx-backed implementation in cmd/server (C3); the package's own
// tests use an in-memory fake that mirrors the C0 unique-key
// constraints.
//
// WithSeqLock runs fn inside a transaction with the seq row locked
// (`SELECT ... FOR UPDATE` on the (node_id, account_id, kind) row,
// inserting a zeroed row first if it does not exist). fn observes the
// current last_seq value and returns the new value the store should
// persist together with the projection writes fn issued via the
// SeqTx handle. If fn returns SeqSkip, the transaction commits
// without touching anything — used when the event was already
// applied (seq <= last_seq).
//
// ListPendingResync returns every seq row with a non-null
// resync_requested_at, oldest request first. The snapshot puller
// (C2) reads these and runs a snapshot per row; rows the puller
// commits successfully clear their resync_requested_at via a
// SeqDecision with ResyncCleared=true.
type Store interface {
	WithSeqLock(ctx context.Context, key SeqKey, fn func(tx SeqTx, lastSeq int64) (SeqDecision, error)) error
	ListPendingResync(ctx context.Context) ([]PendingResync, error)
}

// PendingResync is one row from webmail_index_seq with a non-null
// resync_requested_at. The snapshot puller turns each into a single
// AgentDAVService.Snapshot call scoped to (node_id, account_id, kind).
type PendingResync struct {
	NodeID            uuid.UUID
	AccountID         uuid.UUID
	Kind              EventKind
	LastSeq           int64
	ResyncRequestedAt time.Time
}

// SeqKey is the composite key for webmail_index_seq.
type SeqKey struct {
	NodeID    uuid.UUID
	AccountID uuid.UUID
	Kind      EventKind
}

// SeqDecision tells the store what to do at commit time. NewSeq is
// the value to write into last_seq + last_applied_at; ResyncRequested
// adds `resync_requested_at = now()`; ResyncCleared clears
// resync_requested_at (mutually exclusive with ResyncRequested — the
// snapshot puller uses this once every record commits); Skip means
// the transaction commits unchanged (event already applied).
type SeqDecision struct {
	Skip             bool
	NewSeq           int64
	ResyncRequested  bool
	ResyncCleared    bool
	AppliedTimestamp time.Time
}

// SeqTx is the per-event projection write handle. Each method is
// idempotent when run twice with the same arguments so a transient
// retry on commit does not double-count.
type SeqTx interface {
	ClearContacts(ctx context.Context, accountID uuid.UUID) error
	UpsertContact(ctx context.Context, row ContactRow) error
	DeleteContact(ctx context.Context, key ContactKey) error
	DeleteAddressbook(ctx context.Context, key AddressbookKey) error
	ClearRecipients(ctx context.Context, accountID uuid.UUID) error
	UpsertRecipient(ctx context.Context, row RecipientRow) error
	// ApplyDraftChanged folds one webmail.draft.changed event into
	// webmail_draft_index. The row's natural key is
	// (account_id, draft_id); a repeat call with the same key is an
	// UPSERT replacing every projected field.
	ApplyDraftChanged(ctx context.Context, row DraftRow) error
	// ApplyDraftDeleted removes the row for (account_id, draft_id).
	// Idempotent: a missing row is not an error.
	ApplyDraftDeleted(ctx context.Context, key DraftKey) error
}

// ContactRow is the projection of a contact.changed event into
// webmail_contact_index. EmailsLower is the JSONB array of lowercased
// email addresses extracted from the vCard; for now the agent only
// emits the primary address so this is len(0) or len(1).
type ContactRow struct {
	AccountID       uuid.UUID
	AddressbookSlug string
	ResourceName    string
	UID             string
	ETag            string
	FormattedName   string
	PrimaryEmail    string
	EmailsLower     []string
	UpdatedAt       time.Time
}

// ContactKey is the natural key for a contact.deleted apply.
type ContactKey struct {
	AccountID       uuid.UUID
	AddressbookSlug string
	ResourceName    string
	UID             string
}

// AddressbookKey scopes a cascade delete to one collection.
type AddressbookKey struct {
	AccountID       uuid.UUID
	AddressbookSlug string
}

// RecipientRow is the projection of a recipient.changed event into
// webmail_recipient_index.
type RecipientRow struct {
	AccountID   uuid.UUID
	EmailLower  string
	DisplayName string
	HitCount    int64
	LastSeenAt  time.Time
}

// DraftRow is the projection of a webmail.draft.changed event into
// webmail_draft_index. The agent's draftimap wrapper sources every
// field from the IMAP message it just APPENDed; the panel projects
// the summary so the SPA's Drafts list renders without a per-row
// IMAP fetch. AttachmentHashes is the canonical lowercase-hex list
// the agent stamped on the message; the DB CHECK ties length to
// AttachmentCount so a malformed event surfaces as a transaction
// error rather than a silent shape drift.
type DraftRow struct {
	AccountID        uuid.UUID
	DraftID          uuid.UUID
	Revision         string
	Subject          string
	ToPreview        string
	CcPreview        string
	UpdatedAt        time.Time
	AttachmentCount  int
	AttachmentHashes []string
}

// DraftKey is the natural key for webmail_draft_index. The panel
// applies a delete on (account_id, draft_id); the agent's emitter
// stamps both onto the event metadata.
type DraftKey struct {
	AccountID uuid.UUID
	DraftID   uuid.UUID
}

// Consumer is the goroutine-safe applier. ApplyBatch is the only
// public entry point; the wiring layer (C3) calls it on the chunks
// the node_events tailer hands it.
type Consumer struct {
	store    Store
	resolver AccountResolver
	logger   *slog.Logger
	now      func() time.Time
}

// New builds a Consumer. A nil logger falls back to slog.Default so
// callers can pass a Consumer through middleware without a defensive
// nil-check.
func New(store Store, resolver AccountResolver, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{
		store:    store,
		resolver: resolver,
		logger:   logger,
		now:      time.Now,
	}
}

// BatchStats summarises one ApplyBatch invocation for the per-batch
// INFO log line.
type BatchStats struct {
	CountApplied      int
	CountSkippedStale int
	CountFailed       int // permanent failures advancing the seq cursor
	MaxLagMillis      int64
}

// ApplyBatch processes events sequentially. Events the consumer does
// not subscribe to are skipped silently (they belong to a different
// consumer). A transient error on any single event aborts the batch
// and returns the error so the caller can retry the unprocessed tail
// later; previously-applied events in the same batch already
// committed and stay applied.
func (c *Consumer) ApplyBatch(ctx context.Context, events []Event) (BatchStats, error) {
	stats := BatchStats{}
	for _, ev := range events {
		if !subscribed(ev.Type) {
			continue
		}
		outcome, err := c.applyOne(ctx, ev)
		if err != nil {
			stats.CountFailed += outcome.permanentFailures
			stats.CountApplied += outcome.applied
			stats.CountSkippedStale += outcome.skippedStale
			stats.MaxLagMillis = maxLag(stats.MaxLagMillis, outcome.lagMillis)
			c.emitBatchLog(stats)
			return stats, err
		}
		stats.CountApplied += outcome.applied
		stats.CountSkippedStale += outcome.skippedStale
		stats.CountFailed += outcome.permanentFailures
		stats.MaxLagMillis = maxLag(stats.MaxLagMillis, outcome.lagMillis)
	}
	c.emitBatchLog(stats)
	return stats, nil
}

func (c *Consumer) emitBatchLog(stats BatchStats) {
	c.logger.Info("webmail index batch",
		"count_applied", stats.CountApplied,
		"count_skipped_stale", stats.CountSkippedStale,
		"count_failed", stats.CountFailed,
		"max_lag_ms", stats.MaxLagMillis,
	)
}

func maxLag(current, next int64) int64 {
	if next > current {
		return next
	}
	return current
}

// outcome is the per-event reporting structure used to fold counts
// into BatchStats. Exactly one of applied / skippedStale /
// permanentFailures is 1 for a successful classify; a transient
// error sets none and returns it.
type outcome struct {
	applied           int
	skippedStale      int
	permanentFailures int
	lagMillis         int64
}

func (c *Consumer) applyOne(ctx context.Context, ev Event) (outcome, error) {
	mailbox := strings.TrimSpace(strings.ToLower(ev.ResourceID))
	if mailbox == "" {
		c.warnPermanent(ev, uuid.Nil, "missing mailbox")
		// No seq row to advance — without a mailbox we cannot
		// resolve an account. Drop and count as failed.
		return outcome{permanentFailures: 1}, nil
	}
	account, err := c.resolver.ResolveByMailbox(ctx, mailbox)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			c.warnPermanent(ev, uuid.Nil, "unknown account")
			return outcome{permanentFailures: 1}, nil
		}
		return outcome{}, fmt.Errorf("index: resolve account: %w", err)
	}
	if account.NodeID != ev.NodeID {
		c.warnPermanent(ev, account.AccountID,
			fmt.Sprintf("node_id mismatch: event=%s expected=%s", ev.NodeID, account.NodeID))
		// Still advance seq under the agent's node id so a misrouted
		// agent does not re-deliver forever. Use a best-effort
		// seq advance under (ev.NodeID, account.AccountID, kind);
		// classify failure if even that fails (extremely unlikely:
		// agent invented the node_id, FK fails) — caller's retry
		// will surface it.
		kind, kindOK := seqKindFromType(ev.Type)
		if !kindOK {
			return outcome{permanentFailures: 1}, nil
		}
		seq, seqOK := readSeq(ev.Metadata)
		if !seqOK {
			return outcome{permanentFailures: 1}, nil
		}
		if err := c.advanceSeqOnly(ctx, SeqKey{NodeID: ev.NodeID, AccountID: account.AccountID, Kind: kind}, seq); err != nil {
			return outcome{}, fmt.Errorf("index: advance seq on node mismatch: %w", err)
		}
		return outcome{permanentFailures: 1}, nil
	}
	if !tenantIDMatches(ev.Metadata, account.TenantID) {
		c.warnPermanent(ev, account.AccountID, "tenant_id mismatch")
		return c.advanceSequencedPermanentDrop(ctx, ev, account.AccountID)
	}

	if ev.Type == TypeDavResyncRequired {
		return c.applyResync(ctx, ev, account)
	}

	kind, ok := seqKindFromType(ev.Type)
	if !ok {
		c.warnPermanent(ev, account.AccountID, "unmapped event type")
		return outcome{permanentFailures: 1}, nil
	}
	seq, ok := readSeq(ev.Metadata)
	if !ok {
		c.warnPermanent(ev, account.AccountID, "missing or malformed seq")
		// Cannot advance a seq cursor without a seq number; drop.
		return outcome{permanentFailures: 1}, nil
	}

	key := SeqKey{NodeID: ev.NodeID, AccountID: account.AccountID, Kind: kind}
	var result outcome
	err = c.store.WithSeqLock(ctx, key, func(tx SeqTx, lastSeq int64) (SeqDecision, error) {
		if seq <= lastSeq {
			result.skippedStale = 1
			return SeqDecision{Skip: true}, nil
		}
		applyErr := c.applyEventBody(ctx, tx, ev, account.AccountID, kind)
		if applyErr != nil {
			if errors.Is(applyErr, errPermanentPayload) {
				result.permanentFailures = 1
				return SeqDecision{NewSeq: seq, AppliedTimestamp: c.now()}, nil
			}
			return SeqDecision{}, applyErr
		}
		result.applied = 1
		result.lagMillis = lagMillis(ev.OccurredAt, c.now())
		return SeqDecision{NewSeq: seq, AppliedTimestamp: c.now()}, nil
	})
	if err != nil {
		return result, fmt.Errorf("index: apply %s: %w", ev.Type, err)
	}
	return result, nil
}

func (c *Consumer) advanceSequencedPermanentDrop(ctx context.Context, ev Event, accountID uuid.UUID) (outcome, error) {
	kind, kindOK := seqKindFromType(ev.Type)
	if !kindOK {
		return outcome{permanentFailures: 1}, nil
	}
	seq, seqOK := readSeq(ev.Metadata)
	if !seqOK {
		return outcome{permanentFailures: 1}, nil
	}
	if err := c.advanceSeqOnly(ctx, SeqKey{NodeID: ev.NodeID, AccountID: accountID, Kind: kind}, seq); err != nil {
		return outcome{}, fmt.Errorf("index: advance seq on permanent drop: %w", err)
	}
	return outcome{permanentFailures: 1}, nil
}

func tenantIDMatches(md map[string]string, expected string) bool {
	actual := strings.TrimSpace(md["tenant_id"])
	expected = strings.TrimSpace(expected)
	return actual != "" && expected != "" && actual == expected
}

// applyResync writes resync_requested_at on every (node_id,
// account_id, kind) row for the affected account. Per the migration
// the seq cursor row is keyed by all three; the agent's
// dav.resync_required event scopes by `kind` metadata when set
// (single-kind eviction) and otherwise applies to every kind.
func (c *Consumer) applyResync(ctx context.Context, ev Event, account Account) (outcome, error) {
	// Drafts are NOT in the blanket resync set because the agent's
	// snapshot puller has no draft kind yet (KindDraft maps to
	// SnapshotKindUnspecified); every blanket dav.resync_required
	// would generate a snapshot request the agent refuses. A future
	// draft snapshot story will add KindDraft here in lock-step with
	// snapshotKindFor.
	kinds := []EventKind{KindContact, KindAddressbook, KindRecipient}
	explicit, scoped := kindFromMetadata(ev.Metadata)
	if scoped {
		if !resyncSupportedKind(explicit) {
			c.warnPermanent(ev, account.AccountID, "unsupported resync kind")
			return outcome{permanentFailures: 1}, nil
		}
		kinds = []EventKind{explicit}
	}
	resyncSeq, hasResyncSeq := readSeq(ev.Metadata)
	for _, k := range kinds {
		key := SeqKey{NodeID: ev.NodeID, AccountID: account.AccountID, Kind: k}
		err := c.store.WithSeqLock(ctx, key, func(_ SeqTx, lastSeq int64) (SeqDecision, error) {
			if scoped && hasResyncSeq && resyncSeq > lastSeq {
				// The resync marker seq is the floor covered by
				// the upcoming authoritative snapshot. Advancing
				// here keeps deletion-only/empty snapshots from
				// accepting older live events after the rebuild.
				return SeqDecision{
					NewSeq:           resyncSeq,
					ResyncRequested:  true,
					AppliedTimestamp: c.now(),
				}, nil
			}
			return SeqDecision{
				ResyncRequested:  true,
				AppliedTimestamp: c.now(),
			}, nil
		})
		if err != nil {
			return outcome{}, fmt.Errorf("index: mark resync %s: %w", k, err)
		}
	}
	return outcome{applied: 1, lagMillis: lagMillis(ev.OccurredAt, c.now())}, nil
}

// advanceSeqOnly is the node-mismatch escape hatch: bump the cursor
// without writing any projection rows, so the agent stops resending
// the event. Skips the bump if the cursor is already ahead.
func (c *Consumer) advanceSeqOnly(ctx context.Context, key SeqKey, seq int64) error {
	return c.store.WithSeqLock(ctx, key, func(_ SeqTx, lastSeq int64) (SeqDecision, error) {
		if seq <= lastSeq {
			return SeqDecision{Skip: true}, nil
		}
		return SeqDecision{NewSeq: seq, AppliedTimestamp: c.now()}, nil
	})
}

// errPermanentPayload is the sentinel applyEventBody returns when the
// projection write was skipped because the payload is malformed (e.g.
// contact.changed without a UID). The outer applyOne treats it as a
// permanent failure: advance seq, count, log, drop. It never bubbles
// out of the package.
var errPermanentPayload = errors.New("index: permanent payload error")

func (c *Consumer) applyEventBody(ctx context.Context, tx SeqTx, ev Event, accountID uuid.UUID, kind EventKind) error {
	switch ev.Type {
	case TypeContactChanged:
		row, ok := contactRowFromEvent(ev, accountID, c.now())
		if !ok {
			c.warnPermanent(ev, accountID, "contact event missing required fields")
			return errPermanentPayload
		}
		return tx.UpsertContact(ctx, row)
	case TypeContactDeleted:
		key, ok := contactKeyFromEvent(ev, accountID)
		if !ok {
			c.warnPermanent(ev, accountID, "contact delete missing key")
			return errPermanentPayload
		}
		return tx.DeleteContact(ctx, key)
	case TypeAddressbookChanged:
		// No-op against the projection — the index has no addressbook
		// table yet. The outer transaction still advances last_seq
		// so the consumer does not loop on the row.
		_ = kind
		return nil
	case TypeAddressbookDeleted:
		key, ok := addressbookKeyFromEvent(ev, accountID)
		if !ok {
			c.warnPermanent(ev, accountID, "addressbook delete missing slug")
			return errPermanentPayload
		}
		return tx.DeleteAddressbook(ctx, key)
	case TypeRecipientChanged:
		row, ok := recipientRowFromEvent(ev, accountID)
		if !ok {
			c.warnPermanent(ev, accountID, "recipient event missing required fields")
			return errPermanentPayload
		}
		return tx.UpsertRecipient(ctx, row)
	case TypeDraftChanged:
		row, ok := draftRowFromEvent(ev, accountID, c.now())
		if !ok {
			c.warnPermanent(ev, accountID, "draft event missing required fields")
			return errPermanentPayload
		}
		return tx.ApplyDraftChanged(ctx, row)
	case TypeDraftDeleted:
		key, ok := draftKeyFromEvent(ev, accountID)
		if !ok {
			c.warnPermanent(ev, accountID, "draft delete missing key")
			return errPermanentPayload
		}
		return tx.ApplyDraftDeleted(ctx, key)
	default:
		return errPermanentPayload
	}
}

func subscribed(eventType string) bool {
	switch eventType {
	case TypeContactChanged, TypeContactDeleted,
		TypeAddressbookChanged, TypeAddressbookDeleted,
		TypeRecipientChanged,
		TypeDraftChanged, TypeDraftDeleted,
		TypeDavResyncRequired:
		return true
	default:
		return false
	}
}

func seqKindFromType(eventType string) (EventKind, bool) {
	switch eventType {
	case TypeContactChanged, TypeContactDeleted,
		TypeAddressbookChanged, TypeAddressbookDeleted:
		return KindAddressbook, true
	case TypeRecipientChanged:
		return KindRecipient, true
	case TypeDraftChanged, TypeDraftDeleted:
		return KindDraft, true
	default:
		return "", false
	}
}

func kindFromMetadata(md map[string]string) (EventKind, bool) {
	v := strings.TrimSpace(md["kind"])
	switch v {
	case string(KindContact), string(KindAddressbook):
		return KindAddressbook, true
	case string(KindRecipient):
		return KindRecipient, true
	case string(KindDraft):
		return KindDraft, true
	default:
		return "", v != ""
	}
}

func resyncSupportedKind(k EventKind) bool {
	switch k {
	case KindAddressbook, KindRecipient:
		return true
	default:
		return false
	}
}

func readSeq(md map[string]string) (int64, bool) {
	raw := strings.TrimSpace(md["seq"])
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

var (
	addressbookSlugPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}$`)
	contactResourcePattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}[.]vcf$`)
)

func contactRowFromEvent(ev Event, accountID uuid.UUID, now time.Time) (ContactRow, bool) {
	md := ev.Metadata
	slug := strings.TrimSpace(md["addressbook_slug"])
	resourceName := strings.TrimSpace(md["resource_name"])
	uid := strings.TrimSpace(md["uid"])
	etag := strings.TrimSpace(md["etag"])
	if !validAddressbookSlug(slug) ||
		!validContactResourceName(resourceName) ||
		!validOctetLength(uid, 1, 1024) ||
		!validOctetLength(etag, 1, 512) {
		return ContactRow{}, false
	}
	emails := emailsFromMetadata(md)
	primary := primaryEmailFromMetadata(md, emails)
	return ContactRow{
		AccountID:       accountID,
		AddressbookSlug: slug,
		ResourceName:    resourceName,
		UID:             uid,
		ETag:            etag,
		FormattedName:   strings.TrimSpace(md["formatted_name"]),
		PrimaryEmail:    primary,
		EmailsLower:     emails,
		UpdatedAt:       eventTimestamp(md, ev.OccurredAt, now),
	}, true
}

func contactKeyFromEvent(ev Event, accountID uuid.UUID) (ContactKey, bool) {
	slug := strings.TrimSpace(ev.Metadata["addressbook_slug"])
	resourceName := strings.TrimSpace(ev.Metadata["resource_name"])
	uid := strings.TrimSpace(ev.Metadata["uid"])
	if !validAddressbookSlug(slug) {
		return ContactKey{}, false
	}
	hasResource := validContactResourceName(resourceName)
	hasUID := validOctetLength(uid, 1, 1024)
	if !hasResource && !hasUID {
		return ContactKey{}, false
	}
	if !hasResource {
		resourceName = ""
	}
	if !hasUID {
		uid = ""
	}
	return ContactKey{
		AccountID:       accountID,
		AddressbookSlug: slug,
		ResourceName:    resourceName,
		UID:             uid,
	}, true
}

func addressbookKeyFromEvent(ev Event, accountID uuid.UUID) (AddressbookKey, bool) {
	slug := strings.TrimSpace(ev.Metadata["addressbook_slug"])
	if !validAddressbookSlug(slug) {
		return AddressbookKey{}, false
	}
	return AddressbookKey{
		AccountID:       accountID,
		AddressbookSlug: slug,
	}, true
}

// draftRowFromEvent maps a webmail.draft.changed event into the
// DraftRow projection. The agent's emitter (D2) writes
// `attachment_hashes_json` as a JSON array string; the consumer
// validates each entry as a SHA-256 hex digest before accepting the
// row so a malformed list cannot land in the index. The agent's
// revision shape is "<uidvalidity>:<uid>"; the panel column's CHECK
// constraint mirrors this, so the consumer rejects anything else
// before the DB sees it.
func draftRowFromEvent(ev Event, accountID uuid.UUID, now time.Time) (DraftRow, bool) {
	md := ev.Metadata
	rawDraftID := strings.TrimSpace(md["draft_id"])
	draftID, err := uuid.Parse(rawDraftID)
	if err != nil || draftID == uuid.Nil {
		return DraftRow{}, false
	}
	revision := strings.TrimSpace(md["revision"])
	if !validDraftRevision(revision) {
		return DraftRow{}, false
	}
	count, err := strconv.Atoi(strings.TrimSpace(md["attachment_count"]))
	if err != nil || count < 0 {
		return DraftRow{}, false
	}
	hashes, ok := draftAttachmentHashesFromMetadata(md, count)
	if !ok {
		return DraftRow{}, false
	}
	return DraftRow{
		AccountID:        accountID,
		DraftID:          draftID,
		Revision:         revision,
		Subject:          trimPreviewMetadata(md["subject"]),
		ToPreview:        trimPreviewMetadata(md["to_preview"]),
		CcPreview:        trimPreviewMetadata(md["cc_preview"]),
		UpdatedAt:        draftUpdatedAt(md, ev.OccurredAt, now),
		AttachmentCount:  count,
		AttachmentHashes: hashes,
	}, true
}

// draftKeyFromEvent extracts (account, draft_id) from a
// webmail.draft.deleted event. The agent's emitter stamps draft_id on
// every delete; a missing or unparseable value drops the event so a
// hostile emitter cannot cascade an account-wide DELETE.
func draftKeyFromEvent(ev Event, accountID uuid.UUID) (DraftKey, bool) {
	raw := strings.TrimSpace(ev.Metadata["draft_id"])
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return DraftKey{}, false
	}
	return DraftKey{AccountID: accountID, DraftID: id}, true
}

// validDraftRevision enforces the "<uidvalidity>:<uid>" shape the
// migration's CHECK constraint requires. Both numeric segments must
// be positive integers within 64-bit unsigned range; the database
// column itself stores TEXT, so the consumer is the only validator
// before insertion.
func validDraftRevision(s string) bool {
	uv, uid, ok := strings.Cut(s, ":")
	if !ok || uv == "" || uid == "" {
		return false
	}
	uvValue, err := strconv.ParseUint(uv, 10, 64)
	if err != nil {
		return false
	}
	if uvValue == 0 {
		return false
	}
	uidValue, err := strconv.ParseUint(uid, 10, 64)
	if err != nil {
		return false
	}
	if uidValue == 0 {
		return false
	}
	return true
}

var draftAttachmentHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// draftAttachmentHashesFromMetadata parses attachment_hashes_json,
// validates each entry as lowercase SHA-256 hex, and verifies the
// final length matches attachment_count. The DB CHECK enforces the
// same equality; rejecting up-front keeps a malformed event from
// surfacing as a transaction error inside WithSeqLock.
func draftAttachmentHashesFromMetadata(md map[string]string, expectedCount int) ([]string, bool) {
	raw := strings.TrimSpace(md["attachment_hashes_json"])
	if raw == "" {
		if expectedCount == 0 {
			return []string{}, true
		}
		return nil, false
	}
	var arr []string
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, h := range arr {
		h = strings.TrimSpace(strings.ToLower(h))
		if !draftAttachmentHashPattern.MatchString(h) {
			return nil, false
		}
		out = append(out, h)
	}
	if len(out) != expectedCount {
		return nil, false
	}
	return out, true
}

func trimPreviewMetadata(s string) string {
	return strings.TrimSpace(s)
}

func draftUpdatedAt(md map[string]string, occurredAt, now time.Time) time.Time {
	if t, ok := parseRFC3339(md["updated_at"]); ok {
		return t.UTC()
	}
	return eventTimestamp(md, occurredAt, now)
}

func recipientRowFromEvent(ev Event, accountID uuid.UUID) (RecipientRow, bool) {
	md := ev.Metadata
	raw := strings.TrimSpace(md["email_lower"])
	email, ok := cleanEmailLower(raw)
	if !ok {
		return RecipientRow{}, false
	}
	hits, err := strconv.ParseInt(strings.TrimSpace(md["hit_count"]), 10, 64)
	if err != nil || hits < 1 {
		return RecipientRow{}, false
	}
	last, ok := parseRFC3339(md["last_seen_at"])
	if !ok {
		// Fall back to the event's OccurredAt so a missing
		// last_seen_at on the agent still produces a row, rather
		// than dropping recipient updates for older agents.
		if ev.OccurredAt.IsZero() {
			return RecipientRow{}, false
		}
		last = ev.OccurredAt
	}
	return RecipientRow{
		AccountID:   accountID,
		EmailLower:  email,
		DisplayName: strings.TrimSpace(md["display_name"]),
		HitCount:    hits,
		LastSeenAt:  last.UTC(),
	}, true
}

func validAddressbookSlug(v string) bool {
	return addressbookSlugPattern.MatchString(v)
}

func validContactResourceName(v string) bool {
	return contactResourcePattern.MatchString(v)
}

func validOctetLength(v string, min, max int) bool {
	n := len(v)
	return n >= min && n <= max
}

func emailsFromMetadata(md map[string]string) []string {
	raw := strings.TrimSpace(md["emails_lower"])
	if raw == "" {
		raw = strings.TrimSpace(md["emails_lower_json"])
	}
	if raw == "" {
		if e, ok := cleanEmailLower(md["primary_email"]); ok {
			return []string{e}
		}
		return []string{}
	}
	// emails_lower may arrive as a JSON array of strings.
	var arr []string
	if err := json.Unmarshal([]byte(raw), &arr); err == nil {
		out := make([]string, 0, len(arr))
		seen := make(map[string]struct{}, len(arr))
		for _, v := range arr {
			v, ok := cleanEmailLower(v)
			if !ok {
				continue
			}
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
		return out
	}
	// Fall back to a comma-separated string.
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, v := range parts {
		v, ok := cleanEmailLower(v)
		if !ok {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func primaryEmailFromMetadata(md map[string]string, emails []string) string {
	if e, ok := cleanEmailLower(md["primary_email"]); ok {
		return e
	}
	if len(emails) > 0 {
		return emails[0]
	}
	return ""
}

func cleanEmailLower(v string) (string, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) < 3 || len(v) > 320 || strings.Count(v, "@") != 1 {
		return "", false
	}
	return v, true
}

func eventTimestamp(md map[string]string, occurredAt, now time.Time) time.Time {
	if t, ok := parseRFC3339(md["occurred_at"]); ok {
		return t.UTC()
	}
	if !occurredAt.IsZero() {
		return occurredAt.UTC()
	}
	return now.UTC()
}

func parseRFC3339(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func lagMillis(occurredAt, now time.Time) int64 {
	if occurredAt.IsZero() {
		return 0
	}
	d := now.Sub(occurredAt)
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

func (c *Consumer) warnPermanent(ev Event, accountID uuid.UUID, reason string) {
	c.logger.Warn("webmail index drop",
		"event_id", ev.EventID,
		"event_type", ev.Type,
		"node_id", ev.NodeID,
		"account_id", accountIDLog(accountID),
		"reason", reason,
	)
}

func accountIDLog(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}
