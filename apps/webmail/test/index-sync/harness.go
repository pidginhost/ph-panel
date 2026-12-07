package indexsync

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/index"
)

// Scenario captures one perf-budget run's tunable inputs.
//
// The spec's logical rate (10 writes/min/mailbox over 5 minutes)
// produces 5000 events for the 100-mailbox default. CI cannot
// afford 5 minutes of wall time per run, so the harness separates
// the logical scenario (Mailboxes x WritesPerMinute x
// LogicalDuration -> total event count) from the wall window
// (WallDuration) over which the fake agent paces those events.
// The total event count stays constant; the inter-event gap
// shrinks. The lag budget is asserted identically in both modes.
//
// Operators running the spec-canonical 5-minute wall window pass
// WEBMAIL_PERF_DURATION=5m; the default WallDuration is 5s.
type Scenario struct {
	Mailboxes       int
	WritesPerMinute int
	LogicalDuration time.Duration
	WallDuration    time.Duration
	Seed            uint64
}

// DefaultScenario returns the CI-friendly scenario: spec logical
// rate, 5-second wall window. Total events match the spec
// (Mailboxes * WritesPerMinute * LogicalDuration.Minutes() = 5000
// for the canonical 100 x 10 x 5min); they fire back-to-back in
// ~1ms intervals.
func DefaultScenario() Scenario {
	return Scenario{
		Mailboxes:       100,
		WritesPerMinute: 10,
		LogicalDuration: 5 * time.Minute,
		WallDuration:    5 * time.Second,
		Seed:            1,
	}
}

// SpecScenario returns the spec-canonical scenario with wall time
// equal to logical time (5 minutes). Operators run this on the
// test VMs to verify the panel keeps up at the real-world emit
// rate rather than the compressed CI burst.
func SpecScenario() Scenario {
	s := DefaultScenario()
	s.WallDuration = s.LogicalDuration
	return s
}

// TotalEvents is the event count the fake agent emits. Always
// equal to Mailboxes * WritesPerMinute * LogicalDuration.Minutes(),
// floored to at least one event per mailbox so every account_id
// is exercised even for trivially small scenarios.
func (s Scenario) TotalEvents() int {
	minutes := s.LogicalDuration.Minutes()
	perMailbox := int(float64(s.WritesPerMinute) * minutes)
	if perMailbox < 1 {
		perMailbox = 1
	}
	return s.Mailboxes * perMailbox
}

// EventInterval is the wall-clock gap between two consecutive
// emits across the fake agent. WallDuration / TotalEvents; for
// the CI default (5000 events / 5 s) the gap is 1 ms, well within
// scheduler grain. The spec scenario (5000 / 5 min) gets 60 ms.
func (s Scenario) EventInterval() time.Duration {
	total := s.TotalEvents()
	if total <= 0 {
		return 0
	}
	return s.WallDuration / time.Duration(total)
}

// Validate enforces non-degenerate values so a typo in env vars
// fails the test up-front instead of producing a misleading
// percentile.
func (s Scenario) Validate() error {
	if s.Mailboxes <= 0 {
		return fmt.Errorf("indexsync: Mailboxes must be > 0, got %d", s.Mailboxes)
	}
	if s.WritesPerMinute <= 0 {
		return fmt.Errorf("indexsync: WritesPerMinute must be > 0, got %d", s.WritesPerMinute)
	}
	if s.LogicalDuration <= 0 {
		return fmt.Errorf("indexsync: LogicalDuration must be > 0, got %s", s.LogicalDuration)
	}
	if s.WallDuration <= 0 {
		return fmt.Errorf("indexsync: WallDuration must be > 0, got %s", s.WallDuration)
	}
	return nil
}

// EnvLookup matches the os.LookupEnv signature; the harness takes
// it as a parameter so unit tests can drive ScenarioFromEnv with a
// static map.
type EnvLookup func(string) (string, bool)

// ScenarioFromEnv resolves the run scenario from environment
// variables, layered over DefaultScenario. Returns an error only
// when a knob is set to a malformed value; an unset knob keeps
// the default.
func ScenarioFromEnv(lookup EnvLookup) (Scenario, error) {
	s := DefaultScenario()
	if v, ok := lookup("WEBMAIL_PERF_MAILBOXES"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return s, fmt.Errorf("indexsync: WEBMAIL_PERF_MAILBOXES: %w", err)
		}
		s.Mailboxes = n
	}
	if v, ok := lookup("WEBMAIL_PERF_WRITES_PER_MIN"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return s, fmt.Errorf("indexsync: WEBMAIL_PERF_WRITES_PER_MIN: %w", err)
		}
		s.WritesPerMinute = n
	}
	if v, ok := lookup("WEBMAIL_PERF_DURATION"); ok {
		d, err := time.ParseDuration(v)
		if err != nil {
			return s, fmt.Errorf("indexsync: WEBMAIL_PERF_DURATION: %w", err)
		}
		s.WallDuration = d
	}
	if v, ok := lookup("WEBMAIL_PERF_LOGICAL_DURATION"); ok {
		d, err := time.ParseDuration(v)
		if err != nil {
			return s, fmt.Errorf("indexsync: WEBMAIL_PERF_LOGICAL_DURATION: %w", err)
		}
		s.LogicalDuration = d
	}
	if v, ok := lookup("WEBMAIL_PERF_SEED"); ok {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return s, fmt.Errorf("indexsync: WEBMAIL_PERF_SEED: %w", err)
		}
		s.Seed = n
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	return s, nil
}

// FakeAgent is an in-memory HTTP endpoint hosting a single
// /api/v1/report-events endpoint. The endpoint streams
// newline-delimited JSON-encoded WireEvent records on a paced
// schedule derived from the Scenario.
//
// The shape is deliberately not the agent's actual gRPC
// ReportEvents stream -- that surface is owned by core/ and the
// sibling agent repo, not by the standalone webmail module. Using
// JSON over HTTP keeps the harness in the same go.mod as the
// index consumer it drives and avoids pulling the proto code path
// into a test-only target.
type FakeAgent struct {
	scenario  Scenario
	url       string
	client    *http.Client
	emits     chan emit
	closeCh   chan struct{}
	closeOnce sync.Once
}

// emit is one pending event the fake agent will write to the stream.
// The handler stamps emitted_at at encode time so lag starts at the
// fake wire boundary, not at channel enqueue.
type emit struct {
	Event index.Event
}

// WireEvent is the JSON shape the fake agent flushes. It includes
// every field the consumer's Event needs plus an explicit
// emitted_at so the tailer can compute lag without trusting the
// in-Event OccurredAt to be the emit moment.
type WireEvent struct {
	NodeID     uuid.UUID         `json:"node_id"`
	EventID    string            `json:"event_id"`
	Type       string            `json:"type"`
	ResourceID string            `json:"resource_id"`
	Metadata   map[string]string `json:"metadata"`
	OccurredAt time.Time         `json:"occurred_at"`
	EmittedAt  time.Time         `json:"emitted_at"`
}

// AgentNodeID is the single NodeID the harness uses across every
// mailbox. The C1 consumer keys its seq table on (node_id,
// account_id, kind); pinning a constant lets the assertion side
// look up cursor state by mailbox without resolving NodeID per
// event.
var AgentNodeID = uuid.MustParse("11111111-1111-1111-1111-111111111111")

// NewFakeAgent starts a fake agent. Close stops the server and
// unblocks any in-flight stream reader.
func NewFakeAgent(s Scenario) *FakeAgent {
	a := &FakeAgent{
		scenario: s,
		emits:    make(chan emit, 1024),
		closeCh:  make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/report-events", a.handleReportEvents)
	a.url = "http://indexsync-agent.test/api/v1/report-events"
	a.client = fakeAgentHTTPClient(mux)
	return a
}

// URL returns the stream URL ready to pass to NewTailer.
func (a *FakeAgent) URL() string {
	return a.url
}

// Client returns the in-memory HTTP client that serves URL.
func (a *FakeAgent) Client() *http.Client {
	return a.client
}

// Close signals stream handlers.
// Idempotent; safe to call from defer.
func (a *FakeAgent) Close() {
	a.closeOnce.Do(func() {
		close(a.closeCh)
	})
}

type fakeAgentRoundTripFunc func(*http.Request) (*http.Response, error)

func (f fakeAgentRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func fakeAgentHTTPClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: fakeAgentRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			rec := newStreamingResponseWriter(writer)
			go func() {
				defer rec.finish()
				handler.ServeHTTP(rec, r)
			}()
			select {
			case <-rec.ready:
				return rec.response(reader, r), nil
			case <-r.Context().Done():
				_ = reader.CloseWithError(r.Context().Err())
				return nil, r.Context().Err()
			}
		}),
	}
}

type streamingResponseWriter struct {
	header http.Header
	body   *io.PipeWriter
	ready  chan struct{}
	once   sync.Once
	mu     sync.Mutex
	status int
}

func newStreamingResponseWriter(body *io.PipeWriter) *streamingResponseWriter {
	return &streamingResponseWriter{
		header: make(http.Header),
		body:   body,
		ready:  make(chan struct{}),
		status: http.StatusOK,
	}
}

func (w *streamingResponseWriter) Header() http.Header {
	return w.header
}

func (w *streamingResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	w.status = status
	w.mu.Unlock()
	w.once.Do(func() { close(w.ready) })
}

func (w *streamingResponseWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return w.body.Write(p)
}

func (w *streamingResponseWriter) Flush() {}

func (w *streamingResponseWriter) finish() {
	w.once.Do(func() { close(w.ready) })
	_ = w.body.Close()
}

func (w *streamingResponseWriter) response(body *io.PipeReader, req *http.Request) *http.Response {
	w.mu.Lock()
	status := w.status
	header := w.header.Clone()
	w.mu.Unlock()
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     header,
		Body:       body,
		Request:    req,
	}
}

// EmitAll feeds events from a generator on the scenario's pacing
// schedule. The generator runs in the caller's goroutine; the
// stream handler drains a.emits in its own goroutine. Returns
// when the generator exhausts.
func (a *FakeAgent) EmitAll(ctx context.Context, gen EventGenerator) error {
	interval := a.scenario.EventInterval()
	total := a.scenario.TotalEvents()
	for i := 0; i < total; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		ev := gen(i)
		select {
		case a.emits <- emit{Event: ev}:
		case <-ctx.Done():
			return ctx.Err()
		case <-a.closeCh:
			return errors.New("indexsync: fake agent closed mid-stream")
		}
		// Pace via short sleeps. At spec rate (5000 events / 5min)
		// the gap is 60ms; at compressed default (5000 / 5s) it is
		// 1ms. Both stay above the platform-typical sleep grain.
		if interval > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-a.closeCh:
				timer.Stop()
				return errors.New("indexsync: fake agent closed mid-stream")
			}
		}
	}
	// Drop a sentinel so the tailer's read loop can end.
	close(a.emits)
	return nil
}

// EventGenerator returns the i-th synthetic event in the run. The
// callback owns the event shape so the harness can be reused for
// other event types in the future; the production-grade default
// is RecipientEventGen which exercises the recipient projection
// table (one row per (account_id, email_lower)).
type EventGenerator func(i int) index.Event

// handleReportEvents flushes one WireEvent per line as events
// arrive on a.emits. The handler exits when the channel closes.
func (a *FakeAgent) handleReportEvents(w http.ResponseWriter, r *http.Request) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for {
		select {
		case <-a.closeCh:
			return
		case <-r.Context().Done():
			return
		case e, ok := <-a.emits:
			if !ok {
				return
			}
			wire := WireEvent{
				NodeID:     e.Event.NodeID,
				EventID:    e.Event.EventID,
				Type:       e.Event.Type,
				ResourceID: e.Event.ResourceID,
				Metadata:   e.Event.Metadata,
				OccurredAt: e.Event.OccurredAt,
				EmittedAt:  time.Now(),
			}
			if err := enc.Encode(&wire); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// Tailer is the panel-side stream reader. It dials a FakeAgent
// URL, decodes WireEvents, and pushes each into the supplied
// index.Consumer.ApplyBatch one event at a time. Lag is observed
// at the moment ApplyBatch returns no error for the event.
type Tailer struct {
	url      string
	consumer *index.Consumer
	hist     *Histogram
	client   *http.Client
}

// NewTailer constructs a tailer that will report lag observations
// into hist. The HTTP client uses no timeout so the streaming body
// can run for the full scenario duration; the caller cancels the
// context to bound the run.
func NewTailer(url string, consumer *index.Consumer, hist *Histogram) *Tailer {
	return &Tailer{
		url:      url,
		consumer: consumer,
		hist:     hist,
		client:   &http.Client{},
	}
}

// Run dials the stream and drains it until the body ends (the
// fake agent closes the emit channel) or the context is cancelled.
// Returns the count of events successfully applied.
func (t *Tailer) Run(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url, nil)
	if err != nil {
		return 0, fmt.Errorf("indexsync: build report-events request: %w", err)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("indexsync: dial report-events: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("indexsync: report-events status %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	// Default Scanner buffer caps at 64 KB; raise it so the rare
	// big-metadata event does not surface as a silent split-read.
	scanner.Buffer(make([]byte, 0, 8*1024), 1024*1024)
	applied := 0
	for scanner.Scan() {
		var wire WireEvent
		if err := json.Unmarshal(scanner.Bytes(), &wire); err != nil {
			return applied, fmt.Errorf("indexsync: decode wire event: %w", err)
		}
		ev := index.Event{
			NodeID:     wire.NodeID,
			EventID:    wire.EventID,
			Type:       wire.Type,
			ResourceID: wire.ResourceID,
			Metadata:   wire.Metadata,
			OccurredAt: wire.OccurredAt,
		}
		_, err := t.consumer.ApplyBatch(ctx, []index.Event{ev})
		if err != nil {
			return applied, fmt.Errorf("indexsync: consumer apply: %w", err)
		}
		lag := time.Since(wire.EmittedAt)
		t.hist.Observe(lag)
		applied++
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
		return applied, fmt.Errorf("indexsync: stream read: %w", err)
	}
	return applied, nil
}

// RecipientEventGen returns an EventGenerator that emits one
// webmail.recipient.changed event per call. The (account, email)
// pair varies across the run so the in-memory store records
// (Mailboxes x WritesPerMailbox) distinct rows. Seq is monotonic
// per mailbox so the consumer's seq-cursor path is exercised the
// same way as in production.
//
// The display-name nonce is seeded so the run is byte-reproducible
// from the scenario seed.
func RecipientEventGen(s Scenario, mailboxes []Mailbox) EventGenerator {
	seqByMailbox := make(map[int]int64, len(mailboxes))
	var nonceSerial uint64
	return func(i int) index.Event {
		mIdx := i % len(mailboxes)
		mbox := mailboxes[mIdx]
		seqByMailbox[mIdx]++
		seq := seqByMailbox[mIdx]
		nonceSerial++
		shuffleNonce := deterministicNonce(s.Seed, nonceSerial)
		// One distinct email per (mailbox, seq). The unique key on
		// webmail_recipient_index is (account_id, email_lower); by
		// using seq as the email's serial we guarantee one row per
		// emit (no in-run UPSERT collisions) so the harness can
		// assert "every event landed in the projection".
		emailLower := fmt.Sprintf("rcp-%d-%d@example.test", mIdx, seq)
		now := time.Now()
		return index.Event{
			NodeID:     AgentNodeID,
			EventID:    fmt.Sprintf("evt-%d-%d", mIdx, seq),
			Type:       index.TypeRecipientChanged,
			ResourceID: mbox.Address,
			OccurredAt: now,
			Metadata: map[string]string{
				"tenant_id":    mbox.TenantID,
				"kind":         string(index.KindRecipient),
				"seq":          strconv.FormatInt(seq, 10),
				"email_lower":  emailLower,
				"display_name": fmt.Sprintf("Recipient %d", shuffleNonce),
				"hit_count":    "1",
				"last_seen_at": now.UTC().Format(time.RFC3339Nano),
			},
		}
	}
}

func deterministicNonce(seed, serial uint64) uint64 {
	x := seed + serial*0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return (x ^ (x >> 31)) & ((1 << 20) - 1)
}

// Mailbox is one synthetic account the harness pre-provisions
// into both the resolver and the in-memory store. AccountID is
// stable across runs given the same seed.
type Mailbox struct {
	Address   string
	TenantID  string
	AccountID uuid.UUID
}

// BuildMailboxes returns a deterministic slice of n mailboxes
// derived from the scenario seed. Address shape is
// `user-<idx>@example.test`; AccountID derives from seed + idx
// so two runs with the same seed exercise the same seq rows.
func BuildMailboxes(s Scenario) []Mailbox {
	out := make([]Mailbox, s.Mailboxes)
	var idSeq uint64
	for i := 0; i < s.Mailboxes; i++ {
		out[i] = Mailbox{
			Address:   fmt.Sprintf("user-%d@example.test", i),
			TenantID:  fmt.Sprintf("tenant-%d", i),
			AccountID: deterministicAccountID(s.Seed, idSeq),
		}
		idSeq++
	}
	return out
}

// deterministicAccountID derives a UUID v4-shape value from
// (seed, idx) without RNG state -- every call with the same input
// returns the same UUID, so AccountIDs survive across processes
// (the operator running the same scenario twice gets the same
// rows in the in-memory store + the dump file).
func deterministicAccountID(seed, idx uint64) uuid.UUID {
	var b [16]byte
	mix := idx*0x9E3779B97F4A7C15 ^ seed
	binary.LittleEndian.PutUint64(b[0:8], mix)
	tail := seed*0xBF58476D1CE4E5B9 ^ idx
	binary.LittleEndian.PutUint64(b[8:16], tail)
	// Stamp v4 / variant bits so the value is a valid UUID per RFC.
	b[6] = (b[6] & 0x0F) | 0x40
	b[8] = (b[8] & 0x3F) | 0x80
	return uuid.UUID(b)
}

// MailboxResolver builds an index.AccountResolver over a fixed
// mailbox slice. The same map drives both the consumer and the
// in-memory store so the harness can not "lose" an account
// halfway through a run.
type MailboxResolver struct {
	byAddress map[string]index.Account
}

// NewMailboxResolver wraps mailboxes into an index.AccountResolver.
func NewMailboxResolver(mailboxes []Mailbox) *MailboxResolver {
	m := make(map[string]index.Account, len(mailboxes))
	for _, mb := range mailboxes {
		m[mb.Address] = index.Account{
			AccountID: mb.AccountID,
			NodeID:    AgentNodeID,
			TenantID:  mb.TenantID,
		}
	}
	return &MailboxResolver{byAddress: m}
}

// ResolveByMailbox implements index.AccountResolver.
func (r *MailboxResolver) ResolveByMailbox(_ context.Context, mailbox string) (index.Account, error) {
	if a, ok := r.byAddress[mailbox]; ok {
		return a, nil
	}
	return index.Account{}, index.ErrAccountNotFound
}
