package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tailer polls `node_events` for rows with `event_type LIKE
// 'webmail.%'`, decodes them, and hands batches to the supplied
// Consumer.ApplyBatch. The cursor is the singleton row in
// `webmail_index_tailer_cursor` keyed by ('webmail').
//
// The tailer is single-threaded by design. Two webmail processes
// running against the same database both poll; the guarded UPDATE
// on the cursor row prevents either from rolling the watermark
// backwards, and the consumer's per-(node, account, kind) seq lock
// keeps duplicate work idempotent.
type Tailer struct {
	pool     *pgxpool.Pool
	consumer batchApplier
	logger   *slog.Logger
	holder   string
	now      func() time.Time

	pollInterval time.Duration
	settleWindow time.Duration
	batchSize    int

	// dropCounter is the optional Prometheus-side hook the C5
	// metrics package registers. nil means metrics are disabled
	// (panel-locality fallback or early boot before metrics are
	// wired).
	dropCounter func(reason string)
}

// batchApplier is the narrow consumer surface the tailer needs.
// Defining it lets the tailer accept either a real *Consumer or a
// test stub without dragging the full Store interface through the
// test signatures.
type batchApplier interface {
	ApplyBatch(ctx context.Context, events []Event) (BatchStats, error)
}

// TailerOption customises the tailer.
type TailerOption func(*Tailer)

// WithPollInterval overrides the default 1s poll cadence.
func WithPollInterval(d time.Duration) TailerOption {
	return func(t *Tailer) { t.pollInterval = d }
}

// WithSettleWindow overrides the default 2s settle window. 0 is
// allowed only in tests that control insert ordering.
func WithSettleWindow(d time.Duration) TailerOption {
	return func(t *Tailer) { t.settleWindow = d }
}

// WithBatchSize overrides the default 500-row batch size.
func WithBatchSize(n int) TailerOption {
	return func(t *Tailer) { t.batchSize = n }
}

// WithTailerLogger overrides the default logger.
func WithTailerLogger(l *slog.Logger) TailerOption {
	return func(t *Tailer) {
		if l != nil {
			t.logger = l
		}
	}
}

// WithDropCounter registers a metrics callback fired on every
// permanent tailer drop. C5 wires this to the
// `webmail_composer_index_drops_total` counter.
func WithDropCounter(fn func(reason string)) TailerOption {
	return func(t *Tailer) { t.dropCounter = fn }
}

// WithHolder overrides the cursor holder label. Defaults to the
// process's hostname so a busy database scrapes useful operator
// diagnostics out of the cursor row.
func WithHolder(s string) TailerOption {
	return func(t *Tailer) {
		s = strings.TrimSpace(s)
		if s != "" {
			t.holder = s
		}
	}
}

// NewTailer constructs a Tailer. The pool and consumer are required;
// every other option has a production-grade default.
func NewTailer(pool *pgxpool.Pool, consumer batchApplier, opts ...TailerOption) (*Tailer, error) {
	if pool == nil {
		return nil, errors.New("index: tailer pool is nil")
	}
	if consumer == nil {
		return nil, errors.New("index: tailer consumer is nil")
	}
	t := &Tailer{
		pool:         pool,
		consumer:     consumer,
		logger:       slog.Default(),
		holder:       hostnameOrDefault(),
		now:          time.Now,
		pollInterval: time.Second,
		settleWindow: 2 * time.Second,
		batchSize:    500,
	}
	for _, opt := range opts {
		opt(t)
	}
	if err := t.validate(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tailer) validate() error {
	if t.pollInterval < 100*time.Millisecond || t.pollInterval > time.Minute {
		return fmt.Errorf("index: poll interval %s out of [100ms, 1m]", t.pollInterval)
	}
	if t.settleWindow < 0 || t.settleWindow > 30*time.Second {
		return fmt.Errorf("index: settle window %s out of [0, 30s]", t.settleWindow)
	}
	if t.batchSize < 1 || t.batchSize > 5000 {
		return fmt.Errorf("index: batch size %d out of [1, 5000]", t.batchSize)
	}
	return nil
}

// Run blocks until ctx is cancelled. Each tick reads a batch, hands
// it to the consumer, and (on a clean apply) advances the cursor to
// the last row in the batch. A transient apply error leaves the cursor
// untouched; the next tick re-reads the same window and the
// consumer's seq lock short-circuits already-applied events.
func (t *Tailer) Run(ctx context.Context) error {
	t.logger.Info("webmail index tailer starting",
		"holder", t.holder,
		"poll_interval_ms", t.pollInterval.Milliseconds(),
		"settle_window_ms", t.settleWindow.Milliseconds(),
		"batch_size", t.batchSize,
	)

	timer := time.NewTimer(0) // fire immediately so the first poll lands without waiting a tick
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			t.logger.Info("webmail index tailer stopping", "holder", t.holder)
			return nil
		case <-timer.C:
		}

		if err := t.pollOnce(ctx); err != nil {
			// Transient: log and back off; the next tick re-reads
			// the same window because the cursor did not advance.
			t.logger.Warn("webmail index tailer poll failed", "error", err)
		}

		timer.Reset(t.pollInterval)
	}
}

// pollOnce performs one read-decode-apply-advance cycle. Exposed for
// tests that want to drive the loop manually.
func (t *Tailer) pollOnce(ctx context.Context) error {
	cursor, err := t.readCursor(ctx)
	if err != nil {
		return fmt.Errorf("read cursor: %w", err)
	}

	rows, err := t.readBatch(ctx, cursor)
	if err != nil {
		return fmt.Errorf("read batch: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}

	batch := t.decodeBatch(rows)
	if len(batch.events) == 0 {
		// Every row in the batch failed decode. Advance cursor to
		// the last row so the loop does not stall on the same
		// undecodable batch forever.
		if err := t.advanceCursor(ctx, batch.advanceRow.ReceivedAt, batch.advanceRow.ID); err != nil {
			return fmt.Errorf("advance cursor (decode-only batch): %w", err)
		}
		t.recordDecodeDrops(batch.droppedDecode)
		return nil
	}

	_, applyErr := t.consumer.ApplyBatch(ctx, batch.events)
	if applyErr != nil {
		// Transient error: leave cursor where it was so the row is
		// retried. Already-committed events in the same batch stay
		// applied (consumer commits per event).
		return applyErr
	}

	// Decode failures are permanent. Once every decoded event has
	// applied, advance past the entire batch so malformed trailing rows
	// do not get counted and logged again on the next poll.
	if err := t.advanceCursor(ctx, batch.advanceRow.ReceivedAt, batch.advanceRow.ID); err != nil {
		return fmt.Errorf("advance cursor: %w", err)
	}
	t.recordDecodeDrops(batch.droppedDecode)
	return nil
}

type decodedTailerBatch struct {
	events        []Event
	advanceRow    nodeEventRow
	droppedDecode int
}

func (t *Tailer) decodeBatch(rows []nodeEventRow) decodedTailerBatch {
	out := decodedTailerBatch{
		events: make([]Event, 0, len(rows)),
	}
	if len(rows) > 0 {
		out.advanceRow = rows[len(rows)-1]
	}
	for _, row := range rows {
		ev, ok := t.decode(row)
		if !ok {
			out.droppedDecode++
			continue
		}
		out.events = append(out.events, ev)
	}
	return out
}

func (t *Tailer) recordDecodeDrops(n int) {
	if n == 0 || t.dropCounter == nil {
		return
	}
	for i := 0; i < n; i++ {
		t.dropCounter("tailer_decode_failed")
	}
}

// nodeEventRow is the narrow projection of `node_events` the tailer
// reads. The full panel-side NodeEvent has fields the tailer does
// not care about (severity, message, resource_type) so the SQL only
// pulls what it needs.
type nodeEventRow struct {
	ID         uuid.UUID
	ReceivedAt time.Time
	NodeID     uuid.UUID
	EventID    string
	EventType  string
	ResourceID string
	Metadata   []byte
	OccurredAt time.Time
}

func (t *Tailer) readCursor(ctx context.Context) (nodeEventRow, error) {
	const q = `
SELECT last_received_at, last_node_event_id
  FROM webmail_index_tailer_cursor
 WHERE id = 'webmail'`
	var row nodeEventRow
	err := t.pool.QueryRow(ctx, q).Scan(&row.ReceivedAt, &row.ID)
	if err != nil {
		return nodeEventRow{}, err
	}
	return row, nil
}

func (t *Tailer) readBatch(ctx context.Context, cursor nodeEventRow) ([]nodeEventRow, error) {
	const q = `
SELECT id,
       received_at,
       node_id,
       event_id,
       event_type,
       resource_id,
       metadata,
       occurred_at
  FROM node_events
 WHERE event_type LIKE 'webmail.%'
   AND received_at <= now() - $3::interval
   AND (received_at, id) > ($1, $2)
 ORDER BY received_at ASC, id ASC
 LIMIT $4`

	settle := durationToInterval(t.settleWindow)
	rows, err := t.pool.Query(ctx, q, cursor.ReceivedAt, cursor.ID, settle, t.batchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]nodeEventRow, 0, t.batchSize)
	for rows.Next() {
		var r nodeEventRow
		if err := rows.Scan(&r.ID, &r.ReceivedAt, &r.NodeID, &r.EventID, &r.EventType, &r.ResourceID, &r.Metadata, &r.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// decode turns a `node_events` row into an `Event`. Returns ok=false
// when the row is malformed; the caller advances the cursor past
// undecodable rows so the loop never stalls on garbage.
func (t *Tailer) decode(row nodeEventRow) (Event, bool) {
	meta := map[string]string{}
	if len(row.Metadata) > 0 {
		if err := json.Unmarshal(row.Metadata, &meta); err != nil {
			t.logger.Warn("webmail index tailer decode failed",
				"event_id", row.EventID,
				"event_type", row.EventType,
				"node_id", row.NodeID,
				"reason", "metadata not a JSON object",
			)
			return Event{}, false
		}
	}
	return Event{
		NodeID:     row.NodeID,
		EventID:    row.EventID,
		Type:       row.EventType,
		ResourceID: row.ResourceID,
		Metadata:   meta,
		OccurredAt: row.OccurredAt,
	}, true
}

func (t *Tailer) advanceCursor(ctx context.Context, received time.Time, id uuid.UUID) error {
	const q = `
UPDATE webmail_index_tailer_cursor
   SET last_received_at   = $1,
       last_node_event_id = $2,
       holder             = $3,
       updated_at         = now()
 WHERE id = 'webmail'
   AND (last_received_at, last_node_event_id) < ($1, $2)`
	if _, err := t.pool.Exec(ctx, q, received, id, t.holder); err != nil {
		return err
	}
	return nil
}

// durationToInterval renders a Go duration as a Postgres-friendly
// interval literal in milliseconds. Postgres can multiply intervals
// by other intervals and compare them to timestamptz, so the unit
// label matters; "%d milliseconds" is unambiguous and avoids the
// `5s` SQL string lookup overhead.
func durationToInterval(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

// hostnameOrDefault returns os.Hostname() or "unknown-host" so the
// cursor row always carries a non-empty holder label.
func hostnameOrDefault() string {
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return h
	}
	return "unknown-host"
}
