// Phase 7-E2 send-later worker. The worker polls webmail_scheduled_send
// every PollInterval (default 30 s), claims one or more due rows via
// SELECT ... FOR UPDATE SKIP LOCKED, hands each off to the Sender to
// dispatch via the existing SMTP submission path, and stamps the
// final state. Transient SMTP failures get an exponential backoff
// (base 30 s, cap 30 min) until send_after_at + 24h; past that
// cutoff the row turns `delivery_error` and the worker stops
// retrying.

package scheduledsend

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

const (
	// DefaultPollInterval is the wake-up cadence the worker uses
	// when the operator does not override it.
	DefaultPollInterval = 30 * time.Second

	retryBase = 30 * time.Second
	retryCap  = 30 * time.Minute

	// DefaultClaimBatch caps how many due rows the worker drains
	// per tick.
	DefaultClaimBatch = 4

	// MaxStaleLock is the threshold past which a row in
	// `dispatching` is considered orphaned and reclaimable.
	MaxStaleLock = 15 * time.Minute

	// DefaultDeliveryTimeout keeps an active worker's SMTP attempt
	// inside the stale-lock reclaim window.
	DefaultDeliveryTimeout = MaxStaleLock - time.Minute

	// MaxRetryWindow is the wall-clock budget a row gets to retry
	// transient failures before it moves to `delivery_error`.
	MaxRetryWindow = 24 * time.Hour

	maxBackoffExponent = 6
)

// Sender is the narrow surface the worker calls to deliver a row.
// Production wires this to mailadapter.Sender via a thin adapter
// that decrypts the row's MIMEBodyCiphertext + RcptEnvelopeCiphertext
// and feeds them to SMTP.
type Sender interface {
	// Deliver attempts to dispatch one scheduled-send row. A nil
	// error means the SMTP submission succeeded; a transient error
	// triggers retry; a terminal error (non-retryable) turns the
	// row into `delivery_error` immediately.
	Deliver(ctx context.Context, row Scheduled) error
}

// TerminalErrorPredicate reports whether err is terminal (cannot be
// retried). The worker calls this on every non-nil Deliver result;
// terminal errors skip the backoff entirely.
type TerminalErrorPredicate func(error) bool

// Config drives the worker's loop.
type Config struct {
	Repo            *Repo
	Sender          Sender
	IsTerminal      TerminalErrorPredicate
	PollInterval    time.Duration
	DeliveryTimeout time.Duration
	ClaimBatch      int
	Logger          *slog.Logger
	Now             func() time.Time
}

// Worker polls the queue + dispatches due rows.
type Worker struct {
	cfg Config
}

// NewWorker builds a Worker. cfg.Repo + cfg.Sender are required; the
// rest fall back to sensible defaults.
func NewWorker(cfg Config) (*Worker, error) {
	if cfg.Repo == nil {
		return nil, errors.New("scheduledsend: worker requires a repo")
	}
	if cfg.Sender == nil {
		return nil, errors.New("scheduledsend: worker requires a sender")
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.DeliveryTimeout <= 0 {
		cfg.DeliveryTimeout = DefaultDeliveryTimeout
	}
	if cfg.DeliveryTimeout >= MaxStaleLock {
		return nil, errors.New("scheduledsend: delivery timeout must be shorter than stale lock window")
	}
	if cfg.ClaimBatch <= 0 {
		cfg.ClaimBatch = DefaultClaimBatch
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.IsTerminal == nil {
		cfg.IsTerminal = func(error) bool { return false }
	}
	return &Worker{cfg: cfg}, nil
}

// Run blocks until ctx is cancelled, ticking every PollInterval and
// claim+dispatch'ing due rows on each tick.
func (w *Worker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()
	// Always tick once on startup so the worker doesn't sit on a
	// backlog when restarted within the interval.
	w.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			w.Tick(ctx)
		}
	}
}

// Tick runs one pass of the claim + dispatch loop. Exported so tests
// can step the worker without setting up a goroutine.
func (w *Worker) Tick(ctx context.Context) {
	now := w.cfg.Now().UTC()
	rows, err := w.cfg.Repo.Claim(ctx, now, w.cfg.ClaimBatch)
	if err != nil {
		w.cfg.Logger.Error("scheduledsend: claim failed", "error", err)
		return
	}
	for _, row := range rows {
		w.dispatch(ctx, row)
	}
}

func (w *Worker) dispatch(ctx context.Context, row Scheduled) {
	logger := w.cfg.Logger.With(
		"id", row.ID.String(),
		"account_id", row.EmailAccountID.String(),
		"attempt", row.Attempts,
	)
	deliverCtx, cancel := context.WithTimeout(ctx, w.cfg.DeliveryTimeout)
	defer cancel()

	if err := w.cfg.Sender.Deliver(deliverCtx, row); err != nil {
		w.handleFailure(ctx, row, w.cfg.Now().UTC(), err, logger)
		return
	}
	if markErr := w.cfg.Repo.MarkDispatched(ctx, row, w.cfg.Now().UTC()); markErr != nil {
		logger.Error("scheduledsend: mark dispatched failed", "error", markErr)
		return
	}
	logger.Info("scheduledsend: dispatched")
}

func (w *Worker) handleFailure(ctx context.Context, row Scheduled, now time.Time, deliverErr error, logger *slog.Logger) {
	reason := classifyError(deliverErr)
	if w.cfg.IsTerminal(deliverErr) || row.SendAfterAt.Add(MaxRetryWindow).Before(now) {
		if err := w.cfg.Repo.MarkDeliveryError(ctx, row, now, reason); err != nil {
			logger.Error("scheduledsend: mark delivery_error failed", "error", err)
			return
		}
		logger.Warn("scheduledsend: terminal delivery error", "reason", reason)
		return
	}
	if err := w.cfg.Repo.MarkFailed(ctx, row, now, reason); err != nil {
		logger.Error("scheduledsend: mark failed transient", "error", err)
		return
	}
	logger.Info("scheduledsend: transient failure, will retry", "reason", reason, "backoff", BackoffFor(row.Attempts).String())
}

// BackoffFor returns the wait duration before the n-th attempt
// (1-indexed). base 30s, cap 30 min, exponential.
func BackoffFor(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := retryBase
	for i := 1; i < attempts; i++ {
		d *= 2
		if d > retryCap {
			return retryCap
		}
	}
	return d
}

// classifyError compresses an arbitrary Deliver error to a short
// reason code suitable for last_error_code. The worker never stores
// the raw error string (could leak recipient addresses).
func classifyError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "transient_smtp"
}

// HasDue reports whether at least one row is due at `now`. Exported
// for tests + the Email/scheduleSend handler that wants to nudge the
// worker after inserting.
func HasDue(ctx context.Context, repo *Repo, now time.Time) (bool, error) {
	return repo.HasDue(ctx, now)
}

// IdempotentSchedule inserts a row only when no existing row holds
// the same (account, idempotency_key). The function returns the
// row's ID so the handler can echo it back without re-querying.
func IdempotentSchedule(ctx context.Context, repo *Repo, in Scheduled) (uuid.UUID, error) {
	row, err := repo.Create(ctx, in)
	if err != nil {
		if errors.Is(err, ErrAlreadyExists) {
			return repo.IDByIdempotencyKey(ctx, in.EmailAccountID, in.IdempotencyKey)
		}
		return uuid.Nil, err
	}
	return row.ID, nil
}

func retryBaseSeconds() float64 { return retryBase.Seconds() }

func retryCapSeconds() float64 { return retryCap.Seconds() }
