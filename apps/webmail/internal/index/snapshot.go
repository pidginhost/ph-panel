// snapshot.go implements the C2 snapshot puller: it calls the agent's
// AgentDAVService.Snapshot server-streaming RPC and merges every
// record through the same UPSERT helpers C1 uses for live events.
//
// Two triggers feed the puller:
//
//  1. The C1 event consumer applies a `webmail.dav.resync_required`
//     event by stamping `resync_requested_at` on every matching
//     (node_id, account_id, kind) row. The background poller (Run)
//     calls Store.ListPendingResync and pulls a snapshot per row.
//  2. The admin RPC (apps/webmail/internal/http/methods/) calls
//     RequestResync(accountID, kinds) to mark the same rows; the
//     poller picks them up on its next tick.
//
// Each snapshot pull:
//
//   - opens a full AgentDAVService.Snapshot stream scoped to the row's
//     (tenant_id, mailbox_address, kind) while the seq row is locked,
//   - drains every record into memory inside the transaction,
//   - validates each record's optional tenant_id metadata against the
//     resolved tenant (mismatch → permanent drop of that record),
//     classifies malformed records likewise,
//   - replaces the matching projection rows and applies every survivor
//     inside a single Store.WithSeqLock transaction so the per-(node,
//     account, kind) row is `SELECT ... FOR UPDATE`-locked for the merge,
//   - records the highest seq the agent reported across the stream as
//     the new last_seq value (snapshots stamp every record with the
//     current agent-side sequence; the puller takes the max so a
//     subsequent live event at a higher seq still wins), and
//   - clears `resync_requested_at` only after every record has
//     committed. A mid-stream error rolls the projection writes back
//     and leaves seq + resync_requested_at as they were so the next
//     poll retries.
//
// Webmail keeps its module standalone (no agent gRPC proto in
// go.mod), so the puller depends on a webmail-native SnapshotClient
// surface. C3 wires the panel's existing per-node gRPC dialer
// (pkg/agentclient) through a thin adapter that translates
// between `agent.v1.AgentDAVService` and the local types defined
// here.
package index

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// SnapshotKind is the wire-level kind selector the puller asks the
// agent to walk. It mirrors agent.v1.SnapshotKind but is defined
// locally so webmail's go.mod does not require the agent module.
type SnapshotKind int32

const (
	// SnapshotKindUnspecified is invalid on the wire; the C3 adapter
	// translates this to agent.v1.SNAPSHOT_KIND_UNSPECIFIED and the
	// agent rejects the call.
	SnapshotKindUnspecified SnapshotKind = 0
	// SnapshotKindAddressbook enumerates address-book collections.
	SnapshotKindAddressbook SnapshotKind = 1
	// SnapshotKindContact enumerates every contact under the tenant's
	// address books.
	SnapshotKindContact SnapshotKind = 2
	// SnapshotKindRecipient enumerates rows from the recipient-history
	// file.
	SnapshotKindRecipient SnapshotKind = 3
	// SnapshotKindCalendar enumerates calendar collections. The
	// composer index does not currently use this, but the wire enum
	// is reserved so the adapter can forward calendar resyncs the
	// admin RPC may issue in the future.
	SnapshotKindCalendar SnapshotKind = 4
	// SnapshotKindEvent enumerates per-event metadata. The agent's
	// server currently emits zero records for this kind; defined for
	// completeness.
	SnapshotKindEvent SnapshotKind = 5
	// SnapshotKindDraft enumerates draft summaries the agent sources
	// from IMAP Drafts via the draftimap wrapper (Phase 6.1 B4). The
	// metadata mirrors `webmail.draft.changed` so the panel's
	// `webmail_draft_index` consumer applies it through the same
	// path as a live event.
	SnapshotKindDraft SnapshotKind = 6
)

// SnapshotRequest is the puller's call shape. C3 adapts it to the
// agent's agent.v1.SnapshotRequest.
type SnapshotRequest struct {
	TenantID       string
	MailboxAddress string
	Kind           SnapshotKind
	// SinceSeq is the panel's current cursor for the row; the agent
	// short-circuits when its own sequence is not newer. Forced
	// resync calls set this to zero because the projection table
	// itself may be missing rows even when the cursor is current.
	SinceSeq uint64
}

// SnapshotRecord is one entry the agent streams back. The metadata
// shape mirrors the agent's live `webmail.<kind>.changed` event
// metadata for the same kind so the same projection writers handle
// both paths.
type SnapshotRecord struct {
	Kind       SnapshotKind
	Seq        uint64
	OccurredAt time.Time
	Metadata   map[string]string
}

// SnapshotStream is the narrow stream surface the puller consumes.
// Recv returns io.EOF when the agent closes the stream cleanly; any
// other non-nil error aborts the pull.
type SnapshotStream interface {
	Recv() (*SnapshotRecord, error)
}

// SnapshotClient is the narrow client surface the puller consumes.
// Production wires an adapter around `agentv1.AgentDAVServiceClient`
// in C3; tests provide a struct with a queued program of records.
type SnapshotClient interface {
	Snapshot(ctx context.Context, req *SnapshotRequest) (SnapshotStream, error)
}

// SnapshotClientFactory returns the gRPC client to use for a given
// node. C3 wires this to the panel's per-node gRPC dialer; the
// factory is invoked per pull so a stale connection does not pin a
// failed agent across reconnects.
type SnapshotClientFactory func(ctx context.Context, nodeID uuid.UUID) (SnapshotClient, error)

// AccountAddress is the (account_id, node_id, tenant_id, mailbox)
// tuple the puller needs to issue a SnapshotRequest. The mailbox
// address is the canonical `<local>@<domain>` value the agent uses
// to enforce ownership; the puller does not transform it before
// putting it on the wire.
type AccountAddress struct {
	AccountID uuid.UUID
	NodeID    uuid.UUID
	TenantID  string
	Mailbox   string
}

// AccountLookup is the reverse of AccountResolver: given the
// account_id the C1 consumer keyed on, return the (node, tenant,
// mailbox) tuple the snapshot RPC needs. Production wires a
// pgx-backed lookup against email_accounts; tests provide a map.
// Returning ErrAccountNotFound classifies the row as permanently
// missing — the puller logs and skips, leaving the resync flag
// stamped so a future re-sync after the account exists picks it up
// again.
type AccountLookup interface {
	LoadByAccountID(ctx context.Context, accountID uuid.UUID) (AccountAddress, error)
}

// Snapshotter pulls AgentDAVService.Snapshot streams and merges the
// records into the C0 projection tables under the same per-(node,
// account, kind) seq-row lock the C1 consumer holds. Goroutine-safe;
// Run launches the background poller, RunOnce performs a single
// pass, RequestResync is the admin entry point.
type Snapshotter struct {
	store  Store
	lookup AccountLookup
	dialFn SnapshotClientFactory
	logger *slog.Logger
	now    func() time.Time
	pullTO time.Duration

	// concurrency caps simultaneous snapshot pulls from one RunOnce.
	// The default is 1 so direct unit construction preserves the
	// oldest-first serial behavior; the server pipeline raises it
	// after validating operator config.
	concurrency int
}

// NewSnapshotter constructs a Snapshotter. A nil logger falls back to
// slog.Default. A nil dialFn is allowed only when callers exercise
// RequestResync alone (e.g. admin scaffolding tests); RunOnce
// requires dialFn to be set.
func NewSnapshotter(store Store, lookup AccountLookup, dialFn SnapshotClientFactory, logger *slog.Logger) *Snapshotter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Snapshotter{
		store:       store,
		lookup:      lookup,
		dialFn:      dialFn,
		logger:      logger,
		now:         time.Now,
		pullTO:      2 * time.Minute,
		concurrency: 1,
	}
}

// RequestResync stamps `resync_requested_at` on the seq rows for
// (account, kind) tuples so the next RunOnce picks them up. The
// admin RPC handler in apps/webmail/internal/http/methods/ wires a
// thin call through to this method. kinds may be nil to mark every
// supported kind for the account.
func (s *Snapshotter) RequestResync(ctx context.Context, accountID uuid.UUID, kinds []EventKind) error {
	if s == nil {
		return errors.New("index: snapshotter is nil")
	}
	if accountID == uuid.Nil {
		return errors.New("index: RequestResync requires account_id")
	}
	addr, err := s.lookup.LoadByAccountID(ctx, accountID)
	if err != nil {
		return err
	}
	if len(kinds) == 0 {
		// Mirror the C1 consumer's applyResync default: stamp every
		// kind the C0 schema allows so the puller picks them all up
		// even though contact + addressbook share an agent-side
		// cursor (the puller's storageKindFor handles the collapse).
		kinds = []EventKind{KindContact, KindAddressbook, KindRecipient}
	}
	now := s.now().UTC()
	for _, k := range kinds {
		if !validKind(k) {
			return fmt.Errorf("index: RequestResync: unsupported kind %q", k)
		}
		if snapshotKindFor(k) == SnapshotKindUnspecified {
			return fmt.Errorf("index: RequestResync: snapshot unsupported for kind %q", k)
		}
		key := SeqKey{NodeID: addr.NodeID, AccountID: addr.AccountID, Kind: k}
		err := s.store.WithSeqLock(ctx, key, func(_ SeqTx, _ int64) (SeqDecision, error) {
			return SeqDecision{ResyncRequested: true, AppliedTimestamp: now}, nil
		})
		if err != nil {
			return fmt.Errorf("index: RequestResync %s: %w", k, err)
		}
	}
	return nil
}

// PullStats is the per-RunOnce summary the caller can use to feed
// metrics. Per-pull detail lives in the per-pull slog record the
// puller emits inside RunOnce.
type PullStats struct {
	PullsAttempted          int
	PullsCommitted          int
	PullsFailed             int
	RecordsApplied          int
	RecordsSkippedStale     int
	RecordsDroppedTenant    int
	RecordsDroppedMalformed int
}

// RunOnce drains every row with a non-null resync_requested_at and
// runs one snapshot pull per row. Returns the aggregate stats; the
// per-pull failure is logged and counted in PullsFailed rather than
// aborting the loop, because one bad node should not stall the
// resync queue for another.
func (s *Snapshotter) RunOnce(ctx context.Context) (PullStats, error) {
	var stats PullStats
	if s == nil {
		return stats, errors.New("index: snapshotter is nil")
	}
	if s.dialFn == nil {
		return stats, errors.New("index: snapshotter dial factory is nil")
	}
	pending, err := s.store.ListPendingResync(ctx)
	if err != nil {
		return stats, fmt.Errorf("index: list pending resync: %w", err)
	}
	if len(pending) == 0 {
		return stats, nil
	}

	concurrency := s.concurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	if concurrency > len(pending) {
		concurrency = len(pending)
	}

	jobs := make(chan PendingResync)
	results := make(chan snapshotPullOutcome, len(pending))

	var wg sync.WaitGroup
	wg.Add(concurrency)
	for range concurrency {
		go func() {
			defer wg.Done()
			for row := range jobs {
				if err := ctx.Err(); err != nil {
					results <- snapshotPullOutcome{ctxErr: err}
					return
				}
				result, err := s.runPull(ctx, row)
				results <- snapshotPullOutcome{attempted: true, result: result, err: err}
				if ctx.Err() != nil {
					return
				}
			}
		}()
	}

	sent := 0
send:
	for _, row := range pending {
		select {
		case <-ctx.Done():
			break send
		case jobs <- row:
			sent++
		}
	}
	close(jobs)
	wg.Wait()
	close(results)

	var ctxErr error
	for outcome := range results {
		if outcome.ctxErr != nil {
			if ctxErr == nil {
				ctxErr = outcome.ctxErr
			}
			continue
		}
		if !outcome.attempted {
			continue
		}
		stats.PullsAttempted++
		stats.RecordsApplied += outcome.result.applied
		stats.RecordsSkippedStale += outcome.result.skippedStale
		stats.RecordsDroppedTenant += outcome.result.droppedTenant
		stats.RecordsDroppedMalformed += outcome.result.droppedMalformed
		if outcome.err != nil {
			stats.PullsFailed++
			continue
		}
		stats.PullsCommitted++
	}
	if sent < len(pending) && ctxErr == nil {
		ctxErr = ctx.Err()
	}
	if ctxErr != nil {
		return stats, ctxErr
	}
	return stats, nil
}

type snapshotPullOutcome struct {
	attempted bool
	result    pullResult
	err       error
	ctxErr    error
}

// Run runs RunOnce on a ticker until ctx is cancelled. interval must
// be positive; a zero interval defaults to 30 seconds.
func (s *Snapshotter) Run(ctx context.Context, interval time.Duration) error {
	if s == nil {
		return errors.New("index: snapshotter is nil")
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		// Run a pass immediately so callers do not wait one interval
		// on startup before the first poll.
		if _, err := s.RunOnce(ctx); err != nil {
			s.logger.Warn("webmail snapshot poll", "err", err.Error())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// pullResult is the per-pull tally folded into PullStats.
type pullResult struct {
	applied          int
	skippedStale     int
	droppedTenant    int
	droppedMalformed int
}

// runPull executes a single snapshot pull end-to-end:
// resolve account → dial agent → drain stream → apply under lock.
// The function logs a structured summary on both success and error
// paths but never logs the mailbox / primary_email / vCard bytes.
func (s *Snapshotter) runPull(ctx context.Context, row PendingResync) (pullResult, error) {
	var result pullResult
	pullCtx, cancel := context.WithTimeout(ctx, s.pullTO)
	defer cancel()

	addr, err := s.lookup.LoadByAccountID(pullCtx, row.AccountID)
	if err != nil {
		s.logger.Warn("webmail snapshot lookup",
			"node_id", row.NodeID,
			"account_id", row.AccountID,
			"kind", string(row.Kind),
			"err", err.Error(),
		)
		return result, err
	}
	if addr.NodeID != row.NodeID {
		s.logger.Warn("webmail snapshot node mismatch",
			"row_node_id", row.NodeID,
			"account_node_id", addr.NodeID,
			"account_id", row.AccountID,
			"kind", string(row.Kind),
		)
		// Treat as a pull failure so we keep the resync flag stamped
		// under the row's node id. C3's reconciliation flips
		// node_id for moved accounts.
		return result, fmt.Errorf("index: snapshot row node mismatch %s != %s", row.NodeID, addr.NodeID)
	}

	dialStart := s.now()
	client, err := s.dialFn(pullCtx, addr.NodeID)
	if err != nil {
		s.logger.Warn("webmail snapshot dial",
			"node_id", addr.NodeID,
			"account_id", addr.AccountID,
			"kind", string(row.Kind),
			"err", err.Error(),
		)
		return result, fmt.Errorf("index: snapshot dial: %w", err)
	}
	dialMs := s.now().Sub(dialStart).Milliseconds()

	// Forced resync is authoritative, not an incremental catch-up:
	// request a full snapshot and hold the seq-row lock while the
	// stream is drained so live events for the same cursor cannot
	// interleave between the snapshot point and the replace.
	seqKind := storageKindFor(row.Kind)
	key := SeqKey{NodeID: addr.NodeID, AccountID: addr.AccountID, Kind: seqKind}
	var (
		records    []*SnapshotRecord
		bytesRead  int64
		maxRecSeq  uint64
		dropTenant int
		dropMal    int
	)
	applyErr := s.store.WithSeqLock(pullCtx, key, func(tx SeqTx, lastSeq int64) (SeqDecision, error) {
		req := &SnapshotRequest{
			TenantID:       addr.TenantID,
			MailboxAddress: addr.Mailbox,
			Kind:           snapshotKindFor(row.Kind),
			SinceSeq:       0,
		}
		stream, err := client.Snapshot(pullCtx, req)
		if err != nil {
			s.logger.Warn("webmail snapshot open",
				"node_id", addr.NodeID,
				"account_id", addr.AccountID,
				"kind", string(row.Kind),
				"err", err.Error(),
			)
			return SeqDecision{}, fmt.Errorf("index: snapshot open: %w", err)
		}

		for {
			rec, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				s.logger.Warn("webmail snapshot stream",
					"node_id", addr.NodeID,
					"account_id", addr.AccountID,
					"kind", string(row.Kind),
					"records_read", len(records),
					"err", err.Error(),
				)
				return SeqDecision{}, fmt.Errorf("index: snapshot recv: %w", err)
			}
			if rec == nil {
				continue
			}
			bytesRead += estimateRecordBytes(rec)
			if v := rec.Seq; v > maxRecSeq {
				maxRecSeq = v
			}
			if !recordTenantMatches(rec, addr.TenantID) {
				dropTenant++
				s.logger.Warn("webmail snapshot drop",
					"node_id", addr.NodeID,
					"account_id", addr.AccountID,
					"kind", string(row.Kind),
					"reason", "tenant_id mismatch",
				)
				continue
			}
			records = append(records, rec)
		}

		maxSeq := int64(0)
		if maxRecSeq > 0 {
			// SnapshotRecord.Seq is uint64; the projection column is
			// BIGINT (int64). Cap defensively at MaxInt64.
			if maxRecSeq > uint64(math.MaxInt64) {
				maxRecSeq = uint64(math.MaxInt64)
			}
			maxSeq = int64(maxRecSeq) // #nosec G115 -- maxRecSeq is capped to math.MaxInt64 above.
		}
		if maxSeq > 0 && maxSeq < lastSeq {
			result.skippedStale = len(records)
			return SeqDecision{}, fmt.Errorf("index: snapshot seq %d is behind last_seq %d", maxSeq, lastSeq)
		}

		if err := clearSnapshotProjection(pullCtx, tx, seqKind, addr.AccountID); err != nil {
			return SeqDecision{}, err
		}
		for _, rec := range records {
			ok, malformed, err := applySnapshotRecord(pullCtx, tx, rec, addr.AccountID, seqKind)
			if err != nil {
				return SeqDecision{}, err
			}
			if malformed {
				dropMal++
				continue
			}
			if ok {
				result.applied++
			}
		}
		if maxSeq <= lastSeq {
			// Empty snapshots and full snapshots at the existing
			// cursor still replace the projection; preserve the
			// cursor while clearing the resync flag.
			return SeqDecision{ResyncCleared: true, AppliedTimestamp: s.now()}, nil
		}
		return SeqDecision{
			NewSeq:           maxSeq,
			ResyncCleared:    true,
			AppliedTimestamp: s.now(),
		}, nil
	})
	if applyErr != nil {
		s.logger.Warn("webmail snapshot apply",
			"node_id", addr.NodeID,
			"account_id", addr.AccountID,
			"kind", string(row.Kind),
			"records_read", len(records)+dropTenant,
			"err", applyErr.Error(),
		)
		// On apply failure none of the writes committed and the
		// resync flag stays set; surface the error so RunOnce can
		// count the pull as failed.
		return pullResult{skippedStale: result.skippedStale, droppedTenant: dropTenant}, fmt.Errorf("index: snapshot apply: %w", applyErr)
	}

	// If the pending row's kind collapses to a different storage
	// kind (KindContact rolls into KindAddressbook so contact +
	// addressbook share one cursor), the resync flag we just
	// cleared lives on the storage row — but the C0 schema also
	// has a separate row for the original kind that we must clear
	// or the puller would loop on it forever.
	if row.Kind != seqKind {
		residualKey := SeqKey{NodeID: addr.NodeID, AccountID: addr.AccountID, Kind: row.Kind}
		clearErr := s.store.WithSeqLock(pullCtx, residualKey, func(_ SeqTx, _ int64) (SeqDecision, error) {
			return SeqDecision{ResyncCleared: true, AppliedTimestamp: s.now()}, nil
		})
		if clearErr != nil {
			s.logger.Warn("webmail snapshot residual clear",
				"node_id", addr.NodeID,
				"account_id", addr.AccountID,
				"kind", string(row.Kind),
				"err", clearErr.Error(),
			)
			return pullResult{droppedTenant: dropTenant}, fmt.Errorf("index: snapshot residual clear: %w", clearErr)
		}
	}

	result.droppedTenant = dropTenant
	result.droppedMalformed = dropMal
	s.logger.Info("webmail snapshot pull",
		"node_id", addr.NodeID,
		"account_id", addr.AccountID,
		"kind", string(row.Kind),
		"count_applied", result.applied,
		"count_skipped_stale", result.skippedStale,
		"count_dropped_tenant_mismatch", result.droppedTenant,
		"count_dropped_malformed", result.droppedMalformed,
		"stream_bytes", bytesRead,
		"stream_records", len(records)+dropTenant,
		"max_seq", maxRecSeq,
		"dial_ms", dialMs,
	)
	return result, nil
}

// applySnapshotRecord writes one snapshot record through the SeqTx.
// Returns (applied, malformed, err):
//
//   - applied=true when the row was written to the projection;
//   - malformed=true when the record was dropped because it could
//     not be parsed (counted, logged at the call site as part of
//     the per-pull summary; never logs vCard bytes);
//   - err != nil bubbles up so the caller rolls the whole txn back.
func applySnapshotRecord(ctx context.Context, tx SeqTx, rec *SnapshotRecord, accountID uuid.UUID, seqKind EventKind) (bool, bool, error) {
	occurredAt := rec.OccurredAt
	switch rec.Kind {
	case SnapshotKindContact:
		if seqKind != KindAddressbook {
			return false, true, nil
		}
		row, ok := contactRowFromSnapshot(rec, accountID, occurredAt)
		if !ok {
			return false, true, nil
		}
		if err := tx.UpsertContact(ctx, row); err != nil {
			return false, false, err
		}
		return true, false, nil
	case SnapshotKindAddressbook:
		// The projection has no addressbook table; the snapshot
		// stream lists slugs for cursor bookkeeping only. Mirror
		// the consumer's TypeAddressbookChanged no-op behaviour.
		return false, false, nil
	case SnapshotKindRecipient:
		if seqKind != KindRecipient {
			return false, true, nil
		}
		row, ok := recipientRowFromSnapshot(rec, accountID, occurredAt)
		if !ok {
			return false, true, nil
		}
		if err := tx.UpsertRecipient(ctx, row); err != nil {
			return false, false, err
		}
		return true, false, nil
	default:
		// SnapshotKindUnspecified or future kinds out of scope for
		// the composer index; classify as malformed so the per-pull
		// summary surfaces them.
		return false, true, nil
	}
}

func clearSnapshotProjection(ctx context.Context, tx SeqTx, seqKind EventKind, accountID uuid.UUID) error {
	switch seqKind {
	case KindAddressbook:
		return tx.ClearContacts(ctx, accountID)
	case KindRecipient:
		return tx.ClearRecipients(ctx, accountID)
	default:
		return fmt.Errorf("index: unsupported snapshot storage kind %q", seqKind)
	}
}

func contactRowFromSnapshot(rec *SnapshotRecord, accountID uuid.UUID, occurredAt time.Time) (ContactRow, bool) {
	md := rec.Metadata
	slug := strings.TrimSpace(md["addressbook_slug"])
	uid := strings.TrimSpace(md["uid"])
	etag := strings.TrimSpace(md["etag"])
	resourceName := strings.TrimSpace(md["resource_name"])
	if resourceName == "" && uid != "" {
		// The agent snapshot stream stamps `uid` but not
		// `resource_name`; rebuild the resource name from the uid
		// the same way the agent persists vCard filenames.
		resourceName = uid + ".vcf"
	}
	if !validAddressbookSlug(slug) ||
		!validContactResourceName(resourceName) ||
		!validOctetLength(uid, 1, 1024) {
		return ContactRow{}, false
	}
	if etag == "" || !validOctetLength(etag, 1, 512) {
		// Etag may be absent on snapshot records for older agents;
		// fall back to a stable derived value so the column is
		// non-empty (the projection schema requires it).
		etag = `"snapshot-` + uid + `"`
	}
	emails := emailsFromMetadata(md)
	primary := primaryEmailFromMetadata(md, emails)
	updatedAt := occurredAt
	if updatedAt.IsZero() {
		if t, ok := parseRFC3339(md["occurred_at"]); ok {
			updatedAt = t
		}
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	return ContactRow{
		AccountID:       accountID,
		AddressbookSlug: slug,
		ResourceName:    resourceName,
		UID:             uid,
		ETag:            etag,
		FormattedName:   strings.TrimSpace(md["formatted_name"]),
		PrimaryEmail:    primary,
		EmailsLower:     emails,
		UpdatedAt:       updatedAt.UTC(),
	}, true
}

func recipientRowFromSnapshot(rec *SnapshotRecord, accountID uuid.UUID, occurredAt time.Time) (RecipientRow, bool) {
	md := rec.Metadata
	// The agent's recipient-history JSON keys the address under
	// `email`; the live event uses `email_lower`. Accept either so
	// snapshot + live paths share the projection writer.
	raw := strings.TrimSpace(md["email_lower"])
	if raw == "" {
		raw = strings.TrimSpace(md["email"])
	}
	email, ok := cleanEmailLower(raw)
	if !ok {
		return RecipientRow{}, false
	}
	hitRaw := strings.TrimSpace(md["hit_count"])
	if hitRaw == "" {
		hitRaw = "1"
	}
	hits, err := strconv.ParseInt(hitRaw, 10, 64)
	if err != nil || hits < 1 {
		return RecipientRow{}, false
	}
	last, ok := parseRFC3339(md["last_seen_at"])
	if !ok {
		if !occurredAt.IsZero() {
			last = occurredAt
		} else {
			last = time.Now().UTC()
		}
	}
	return RecipientRow{
		AccountID:   accountID,
		EmailLower:  email,
		DisplayName: strings.TrimSpace(md["display_name"]),
		HitCount:    hits,
		LastSeenAt:  last.UTC(),
	}, true
}

func recordTenantMatches(rec *SnapshotRecord, expected string) bool {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		// Without an expected tenant the puller cannot enforce the
		// boundary; treat as a mismatch.
		return false
	}
	actual := strings.TrimSpace(rec.Metadata["tenant_id"])
	if actual == "" {
		// No tenant_id on the record → trust the agent's
		// per-stream ownership check (the agent re-validates
		// mailbox ownership before walking).
		return true
	}
	return actual == expected
}

// estimateRecordBytes approximates the wire size of a SnapshotRecord
// for the per-pull `stream_bytes` log field. We do not need the exact
// proto-serialised size; sum(len(key)+len(val)) is good enough and
// avoids re-marshalling under the lock.
func estimateRecordBytes(rec *SnapshotRecord) int64 {
	var n int64
	for k, v := range rec.Metadata {
		n += int64(len(k) + len(v))
	}
	return n
}

func snapshotKindFor(k EventKind) SnapshotKind {
	switch k {
	case KindContact, KindAddressbook:
		return SnapshotKindContact
	case KindRecipient:
		return SnapshotKindRecipient
	default:
		return SnapshotKindUnspecified
	}
}

// storageKindFor maps a pending-resync row's kind to the kind the
// projection store actually keys on. Contact + addressbook collapse
// to the addressbook cursor (matching seqKindFromType in the
// consumer); recipient stands alone.
func storageKindFor(k EventKind) EventKind {
	switch k {
	case KindContact, KindAddressbook:
		return KindAddressbook
	default:
		return k
	}
}
