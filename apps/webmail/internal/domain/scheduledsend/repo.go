package scheduledsend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type scheduledDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type scheduledTx interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Repo persists webmail_scheduled_send rows + drives the worker's
// claim/release flow.
type Repo struct {
	db    scheduledDB
	begin func(context.Context) (scheduledTx, error)
}

// NewRepo binds a Repo to a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	repo := &Repo{db: pool}
	if pool != nil {
		repo.begin = func(ctx context.Context) (scheduledTx, error) {
			return pool.Begin(ctx)
		}
	}
	return repo
}

// Create inserts one scheduled-send row. Returns ErrAlreadyExists on
// the (email_account_id, idempotency_key) unique constraint.
func (r *Repo) Create(ctx context.Context, in Scheduled) (Scheduled, error) {
	if err := validateAccountID(in.EmailAccountID); err != nil {
		return Scheduled{}, err
	}
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	if in.Status == "" {
		in.Status = StatusScheduled
	}
	if !in.Status.IsValid() {
		return Scheduled{}, ErrInvalidStatus
	}
	opts, err := marshalCryptoOptions(in.CryptoOptions)
	if err != nil {
		return Scheduled{}, err
	}
	var (
		gotID     uuid.UUID
		createdAt time.Time
	)
	err = r.db.QueryRow(ctx, `
INSERT INTO webmail_scheduled_send (
    id, email_account_id, identity_id, idempotency_key,
    mime_body_ciphertext, rcpt_envelope_ciphertext, crypto_options,
    send_after_at, status, attempts, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, 0, $10)
RETURNING id, created_at`,
		in.ID, in.EmailAccountID, in.IdentityID, in.IdempotencyKey,
		in.MIMEBodyCiphertext, in.RcptEnvelopeCiphertext, opts,
		in.SendAfterAt, string(in.Status), in.CreatedAt,
	).Scan(&gotID, &createdAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Scheduled{}, ErrAlreadyExists
		}
		return Scheduled{}, fmt.Errorf("scheduledsend: insert: %w", err)
	}
	in.ID = gotID
	in.CreatedAt = createdAt
	if in.CryptoOptions == nil {
		in.CryptoOptions = map[string]any{}
	}
	return in, nil
}

// Cancel sets status='cancelled' on a row whose status is still
// 'scheduled'. Returns ErrAlreadyDispatching / ErrAlreadyDispatched
// for rows in those states; ErrNotFound when no row matches.
func (r *Repo) Cancel(ctx context.Context, accountID, id uuid.UUID) (err error) {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	tx, err := r.beginTx(ctx)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if done {
			return
		}
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			err = errors.Join(err, fmt.Errorf("scheduledsend: cancel rollback: %w", rollbackErr))
		}
	}()

	row := tx.QueryRow(ctx, `
SELECT status FROM webmail_scheduled_send
 WHERE email_account_id = $1 AND id = $2
   FOR UPDATE`, accountID, id)
	var status string
	if err := row.Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("scheduledsend: cancel lock: %w", err)
	}
	switch Status(status) {
	case StatusDispatching:
		return ErrAlreadyDispatching
	case StatusDispatched:
		return ErrAlreadyDispatched
	case StatusCancelled:
		return nil // idempotent
	case StatusDeliveryError:
		return ErrAlreadyDispatched
	}
	ct, err := tx.Exec(ctx, `
UPDATE webmail_scheduled_send
   SET status = 'cancelled'
 WHERE email_account_id = $1
   AND id = $2
   AND status = 'scheduled'`, accountID, id)
	if err != nil {
		return fmt.Errorf("scheduledsend: cancel update: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("scheduledsend: cancel commit: %w", err)
	}
	done = true
	return nil
}

// Claim returns up to limit due rows, atomically flipping them from
// 'scheduled' to 'dispatching' with locked_at = now(). Stale
// 'dispatching' rows (locked_at older than 15 minutes) are
// reclaimed by the same query.
func (r *Repo) Claim(ctx context.Context, now time.Time, limit int) ([]Scheduled, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `
WITH due AS (
    SELECT id
      FROM webmail_scheduled_send
     WHERE (
           status = 'scheduled'
       AND send_after_at <= $1
       AND (
             last_attempt_at IS NULL
          OR last_attempt_at + (
                LEAST(
                    $4::double precision,
                    $5::double precision * POWER(
                        2::double precision,
                        LEAST(GREATEST(attempts, 1) - 1, $6::integer)::double precision
                    )
                ) * INTERVAL '1 second'
             ) <= $1
       )
     )
        OR (
           status = 'dispatching'
       AND locked_at IS NOT NULL
       AND locked_at < $1 - ($3::double precision * INTERVAL '1 second')
     )
     ORDER BY send_after_at ASC
     LIMIT $2
     FOR UPDATE SKIP LOCKED
)
UPDATE webmail_scheduled_send s
   SET status = 'dispatching',
       locked_at = $1,
       last_attempt_at = $1,
       attempts = s.attempts + 1
  FROM due
 WHERE s.id = due.id
RETURNING s.id, s.email_account_id, s.identity_id, s.idempotency_key,
          s.mime_body_ciphertext, s.rcpt_envelope_ciphertext, s.crypto_options,
          s.send_after_at, s.status, s.locked_at, s.dispatched_at,
          s.last_attempt_at, s.attempts, COALESCE(s.last_error_code, ''),
          s.created_at`, now.UTC(), limit, MaxStaleLock.Seconds(), retryCapSeconds(), retryBaseSeconds(), maxBackoffExponent)
	if err != nil {
		return nil, fmt.Errorf("scheduledsend: claim: %w", err)
	}
	defer rows.Close()
	var out []Scheduled
	for rows.Next() {
		row, scanErr := scanScheduled(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scheduledsend: iterate claim: %w", err)
	}
	return out, nil
}

// MarkDispatched stamps status='dispatched' + dispatched_at on a row
// that just completed its SMTP submission.
func (r *Repo) MarkDispatched(ctx context.Context, row Scheduled, at time.Time) error {
	lockedAt, err := requireDispatchClaim(row)
	if err != nil {
		return err
	}
	ct, err := r.db.Exec(ctx, `
UPDATE webmail_scheduled_send
   SET status = 'dispatched',
       dispatched_at = $2,
       last_error_code = NULL,
       locked_at = NULL
 WHERE id = $1
   AND status = 'dispatching'
   AND locked_at = $3`, row.ID, at.UTC(), lockedAt)
	if err != nil {
		return fmt.Errorf("scheduledsend: mark dispatched: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrStaleClaim
	}
	return nil
}

// MarkFailed records a transient failure: status returns to
// 'scheduled', last_attempt_at + last_error_code updated, locked_at
// cleared so the next Claim picks it up after the backoff interval.
func (r *Repo) MarkFailed(ctx context.Context, row Scheduled, at time.Time, reason string) error {
	lockedAt, err := requireDispatchClaim(row)
	if err != nil {
		return err
	}
	ct, err := r.db.Exec(ctx, `
UPDATE webmail_scheduled_send
   SET status = 'scheduled',
       locked_at = NULL,
       last_attempt_at = $2,
       last_error_code = $3
 WHERE id = $1
   AND status = 'dispatching'
   AND locked_at = $4`, row.ID, at.UTC(), reason, lockedAt)
	if err != nil {
		return fmt.Errorf("scheduledsend: mark failed: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrStaleClaim
	}
	return nil
}

// MarkDeliveryError flips status to 'delivery_error' once the row's
// backoff cap is exhausted.
func (r *Repo) MarkDeliveryError(ctx context.Context, row Scheduled, at time.Time, reason string) error {
	lockedAt, err := requireDispatchClaim(row)
	if err != nil {
		return err
	}
	ct, err := r.db.Exec(ctx, `
UPDATE webmail_scheduled_send
   SET status = 'delivery_error',
       locked_at = NULL,
       last_attempt_at = $2,
       last_error_code = $3
 WHERE id = $1
   AND status = 'dispatching'
   AND locked_at = $4`, row.ID, at.UTC(), reason, lockedAt)
	if err != nil {
		return fmt.Errorf("scheduledsend: mark delivery_error: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrStaleClaim
	}
	return nil
}

// IDByIdempotencyKey returns the existing scheduled row for replayed
// schedule requests scoped to one mailbox.
func (r *Repo) IDByIdempotencyKey(ctx context.Context, accountID uuid.UUID, key string) (uuid.UUID, error) {
	if err := validateAccountID(accountID); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	if err := r.db.QueryRow(ctx, `
SELECT id
  FROM webmail_scheduled_send
 WHERE email_account_id = $1
   AND idempotency_key = $2`, accountID, key).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNotFound
		}
		return uuid.Nil, fmt.Errorf("scheduledsend: id by idempotency key: %w", err)
	}
	return id, nil
}

// HasDue reports whether Claim would find at least one row without
// mutating attempts or lock state.
func (r *Repo) HasDue(ctx context.Context, now time.Time) (bool, error) {
	var ok bool
	if err := r.db.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
      FROM webmail_scheduled_send
     WHERE (
           status = 'scheduled'
       AND send_after_at <= $1
       AND (
             last_attempt_at IS NULL
          OR last_attempt_at + (
                LEAST(
                    $3::double precision,
                    $4::double precision * POWER(
                        2::double precision,
                        LEAST(GREATEST(attempts, 1) - 1, $5::integer)::double precision
                    )
                ) * INTERVAL '1 second'
             ) <= $1
       )
     )
        OR (
           status = 'dispatching'
       AND locked_at IS NOT NULL
       AND locked_at < $1 - ($2::double precision * INTERVAL '1 second')
     )
     LIMIT 1
)`, now.UTC(), MaxStaleLock.Seconds(), retryCapSeconds(), retryBaseSeconds(), maxBackoffExponent).Scan(&ok); err != nil {
		return false, fmt.Errorf("scheduledsend: has due: %w", err)
	}
	return ok, nil
}

// List returns every scheduled-send row for one mailbox, newest
// send_after_at first. Includes terminal rows (dispatched / cancelled
// / delivery_error) so the SPA can render the history.
func (r *Repo) List(ctx context.Context, accountID uuid.UUID) ([]Scheduled, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `
SELECT id, email_account_id, identity_id, idempotency_key,
       mime_body_ciphertext, rcpt_envelope_ciphertext, crypto_options,
       send_after_at, status, locked_at, dispatched_at,
       last_attempt_at, attempts, COALESCE(last_error_code, ''),
       created_at
  FROM webmail_scheduled_send
 WHERE email_account_id = $1
 ORDER BY send_after_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("scheduledsend: list: %w", err)
	}
	defer rows.Close()
	var out []Scheduled
	for rows.Next() {
		row, scanErr := scanScheduled(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scheduledsend: iterate list: %w", err)
	}
	return out, nil
}

func scanScheduled(row interface{ Scan(dest ...any) error }) (Scheduled, error) {
	var (
		s            Scheduled
		identityID   *uuid.UUID
		lockedAt     *time.Time
		dispatchedAt *time.Time
		lastAttempt  *time.Time
		rawOpts      []byte
		statusStr    string
		errorCode    string
	)
	if err := row.Scan(&s.ID, &s.EmailAccountID, &identityID, &s.IdempotencyKey,
		&s.MIMEBodyCiphertext, &s.RcptEnvelopeCiphertext, &rawOpts,
		&s.SendAfterAt, &statusStr, &lockedAt, &dispatchedAt,
		&lastAttempt, &s.Attempts, &errorCode, &s.CreatedAt); err != nil {
		return Scheduled{}, err
	}
	s.IdentityID = identityID
	s.LockedAt = lockedAt
	s.DispatchedAt = dispatchedAt
	s.LastAttemptAt = lastAttempt
	s.Status = Status(statusStr)
	s.LastErrorCode = errorCode
	if len(rawOpts) > 0 {
		if err := json.Unmarshal(rawOpts, &s.CryptoOptions); err != nil {
			return Scheduled{}, fmt.Errorf("scheduledsend: decode crypto_options: %w", err)
		}
	}
	if s.CryptoOptions == nil {
		s.CryptoOptions = map[string]any{}
	}
	return s, nil
}

func (r *Repo) beginTx(ctx context.Context) (scheduledTx, error) {
	if r.begin == nil {
		return nil, errors.New("scheduledsend: transactions unavailable")
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("scheduledsend: begin tx: %w", err)
	}
	return tx, nil
}

func marshalCryptoOptions(opts map[string]any) (string, error) {
	if opts == nil {
		return "{}", nil
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return "", fmt.Errorf("scheduledsend: encode crypto_options: %w", err)
	}
	return string(raw), nil
}

func requireDispatchClaim(row Scheduled) (time.Time, error) {
	if row.ID == uuid.Nil {
		return time.Time{}, ErrNotFound
	}
	if row.LockedAt == nil || row.Status != StatusDispatching {
		return time.Time{}, ErrStaleClaim
	}
	return row.LockedAt.UTC(), nil
}

func validateAccountID(accountID uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	return nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	type pgcoded interface{ SQLState() string }
	var coded pgcoded
	if errors.As(err, &coded) {
		return coded.SQLState() == "23505"
	}
	return false
}
