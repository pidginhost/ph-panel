// Package pushsub is the Postgres-backed store for webmail WebPush
// subscriptions registered by the SPA's service worker. It does not
// know anything about the wire encryption or the push HTTP call; the
// fan-out path (internal/push) reads ListLive rows and translates each
// to a single VAPID-signed POST.
package pushsub

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repo is the tenant-scoped persistence layer for
// webmail_push_subscription. Every query takes the email account id so
// a cross-tenant browser cannot replace another mailbox's subscription
// by guessing its endpoint.
type Repo struct{ pool *pgxpool.Pool }

// NewRepo binds a Repo to a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

var (
	// ErrNotFound is returned when a lookup matches no row.
	ErrNotFound = errors.New("pushsub: not found")
	// ErrInvalidAccountID is returned when a tenant-scoped call
	// receives uuid.Nil. Boundary check; bad input must never reach
	// the SQL layer where it would scan rows whose account id happens
	// to be the all-zero UUID.
	ErrInvalidAccountID = errors.New("pushsub: invalid account id")
	// ErrInvalidEndpoint is returned when a callable receives an empty
	// endpoint string. The Upsert + Delete paths take an endpoint as
	// the natural key; an empty string would silently match all rows.
	ErrInvalidEndpoint = errors.New("pushsub: invalid endpoint")
	// ErrTooManySubscriptions is returned when a new subscription would
	// take an account past MaxSubscriptionsPerAccount live rows.
	ErrTooManySubscriptions = errors.New("pushsub: too many push subscriptions for this account")
)

// MaxSubscriptionsPerAccount caps the live subscriptions one account can
// register. Every live row is one POST per mailbox event, so the cap
// bounds the delivery work a single tenant can create. A browser that
// re-subscribes refreshes its existing row and never counts twice; once
// at the cap, a new browser is refused until another one unsubscribes or
// its push service reports it gone.
const MaxSubscriptionsPerAccount = 20

// Record is one webmail_push_subscription row. P256DH (65 bytes) and
// Auth (16 bytes) are the raw key material the SPA pulled from
// PushSubscription.getKey('p256dh'/'auth'); they ride through the
// repository unchanged.
type Record struct {
	ID             uuid.UUID
	EmailAccountID uuid.UUID
	Endpoint       string
	P256DH         []byte
	Auth           []byte
	KeyID          string
	UserAgent      string
	CreatedAt      time.Time
	LastSeenAt     time.Time
	FailedAt       *time.Time
}

const listLiveSQL = `
		SELECT id, email_account_id, endpoint, p256dh, auth, key_id, user_agent,
		       created_at, last_seen_at, failed_at
		FROM webmail_push_subscription
		WHERE email_account_id=$1 AND failed_at IS NULL
		ORDER BY created_at`

// Upsert inserts a new subscription or replaces the row that already
// covers the same (account, endpoint) pair. The browser regenerates
// auth + p256dh on a fresh subscribe even if the endpoint is the same,
// so the conflict path overwrites both. CreatedAt is preserved across
// upsert so registration history stays intact; LastSeenAt is bumped to
// now so the row sorts ahead of older ones during pruning.
//
// The account's other live rows are counted under a per-account
// advisory lock, so concurrent subscribes cannot overshoot
// MaxSubscriptionsPerAccount; past it Upsert returns
// ErrTooManySubscriptions.
func (r *Repo) Upsert(ctx context.Context, in Record) (Record, error) {
	if in.EmailAccountID == uuid.Nil {
		return Record{}, ErrInvalidAccountID
	}
	if in.Endpoint == "" {
		return Record{}, ErrInvalidEndpoint
	}
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, accountLockKey(in.EmailAccountID)); err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		var others int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM webmail_push_subscription
			WHERE email_account_id=$1 AND failed_at IS NULL AND endpoint<>$2`,
			in.EmailAccountID, in.Endpoint,
		).Scan(&others); err != nil {
			return fmt.Errorf("count live rows: %w", err)
		}
		if others >= MaxSubscriptionsPerAccount {
			return ErrTooManySubscriptions
		}
		return upsertRow(ctx, tx, &in)
	})
	if errors.Is(err, ErrTooManySubscriptions) {
		return Record{}, err
	}
	if err != nil {
		return Record{}, fmt.Errorf("pushsub: upsert row: %w", err)
	}
	return in, nil
}

func upsertRow(ctx context.Context, tx pgx.Tx, in *Record) error {
	row := tx.QueryRow(ctx, `
		INSERT INTO webmail_push_subscription
		    (id, email_account_id, endpoint, p256dh, auth, key_id, user_agent)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (email_account_id, endpoint) DO UPDATE
		   SET p256dh=EXCLUDED.p256dh,
		       auth=EXCLUDED.auth,
		       key_id=EXCLUDED.key_id,
		       user_agent=EXCLUDED.user_agent,
		       last_seen_at=now(),
		       failed_at=NULL
		RETURNING id, created_at, last_seen_at, failed_at`,
		in.ID, in.EmailAccountID, in.Endpoint, in.P256DH, in.Auth, in.KeyID, in.UserAgent,
	)
	return row.Scan(&in.ID, &in.CreatedAt, &in.LastSeenAt, &in.FailedAt)
}

// accountLockKey namespaces the account's subscription advisory lock so
// it cannot collide with other per-account webmail locks.
func accountLockKey(accountID uuid.UUID) int64 {
	sum := sha256.Sum256(append([]byte("webmail_push_subscription:"), accountID[:]...))
	// #nosec G115 -- intentional uint64 reinterpret for postgres advisory lock key.
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// Delete removes the (account, endpoint) row. Idempotent: missing rows
// return nil so unsubscribe is safe to retry. Endpoints unique to other
// accounts are untouched because the WHERE clause carries account_id.
func (r *Repo) Delete(ctx context.Context, accountID uuid.UUID, endpoint string) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	if endpoint == "" {
		return ErrInvalidEndpoint
	}
	if _, err := r.pool.Exec(ctx, `
		DELETE FROM webmail_push_subscription
		WHERE email_account_id=$1 AND endpoint=$2`,
		accountID, endpoint,
	); err != nil {
		return fmt.Errorf("pushsub: delete row: %w", err)
	}
	return nil
}

// ListLive returns the live subscriptions (failed_at IS NULL) for an
// account. The fan-out path iterates these and POSTs to each endpoint.
func (r *Repo) ListLive(ctx context.Context, accountID uuid.UUID) ([]Record, error) {
	if accountID == uuid.Nil {
		return nil, ErrInvalidAccountID
	}
	rows, err := r.pool.Query(ctx, listLiveSQL, accountID)
	if err != nil {
		return nil, fmt.Errorf("pushsub: list live rows: %w", err)
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		var rec Record
		if err := rows.Scan(&rec.ID, &rec.EmailAccountID, &rec.Endpoint, &rec.P256DH, &rec.Auth,
			&rec.KeyID, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.FailedAt); err != nil {
			return nil, fmt.Errorf("pushsub: scan row: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pushsub: iterate rows: %w", err)
	}
	return out, nil
}

// MarkFailed stamps failed_at on the exact subscription version the push
// service rejected as expired or unknown (404/410). Matching the key material
// prevents an in-flight send for an old browser subscription from marking a
// freshly re-subscribed row failed after Upsert has refreshed it in place.
func (r *Repo) MarkFailed(ctx context.Context, rec Record, at time.Time) error {
	if err := validateCurrentRecord(rec); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE webmail_push_subscription
		SET failed_at=$7
		WHERE id=$1
		  AND email_account_id=$2
		  AND endpoint=$3
		  AND p256dh=$4
		  AND auth=$5
		  AND key_id=$6
		  AND failed_at IS NULL`,
		rec.ID, rec.EmailAccountID, rec.Endpoint, rec.P256DH, rec.Auth, rec.KeyID, at,
	)
	if err != nil {
		return fmt.Errorf("pushsub: mark failed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchSeen bumps last_seen_at on a successful push (push service accepted the
// POST) for the same subscription version ListLive returned. Best-effort: the
// fan-out does not retry on failure here since it would just slow down the next
// push.
func (r *Repo) TouchSeen(ctx context.Context, rec Record, at time.Time) error {
	if err := validateCurrentRecord(rec); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE webmail_push_subscription
		SET last_seen_at=$7
		WHERE id=$1
		  AND email_account_id=$2
		  AND endpoint=$3
		  AND p256dh=$4
		  AND auth=$5
		  AND key_id=$6
		  AND failed_at IS NULL`,
		rec.ID, rec.EmailAccountID, rec.Endpoint, rec.P256DH, rec.Auth, rec.KeyID, at,
	)
	if err != nil {
		return fmt.Errorf("pushsub: touch seen: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func validateCurrentRecord(rec Record) error {
	if rec.ID == uuid.Nil {
		return ErrNotFound
	}
	if rec.EmailAccountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	if rec.Endpoint == "" {
		return ErrInvalidEndpoint
	}
	return nil
}

// DeleteFailedOlderThan removes failed rows older than cutoff. The
// webmail session sweeper calls it on every tick so the table never
// grows unbounded under heavy churn.
func (r *Repo) DeleteFailedOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM webmail_push_subscription
		WHERE failed_at IS NOT NULL AND failed_at < $1`,
		cutoff,
	)
	if err != nil {
		return 0, fmt.Errorf("pushsub: prune failed: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Get returns one subscription by id for diagnostics. Cross-tenant
// access leaks through this method by design (callers verify scope
// themselves); the public RPC entry points wrap callers that already
// hold the account context.
func (r *Repo) Get(ctx context.Context, id uuid.UUID) (Record, error) {
	var rec Record
	row := r.pool.QueryRow(ctx, `
		SELECT id, email_account_id, endpoint, p256dh, auth, key_id, user_agent,
		       created_at, last_seen_at, failed_at
		FROM webmail_push_subscription WHERE id=$1`,
		id,
	)
	if err := row.Scan(&rec.ID, &rec.EmailAccountID, &rec.Endpoint, &rec.P256DH, &rec.Auth,
		&rec.KeyID, &rec.UserAgent, &rec.CreatedAt, &rec.LastSeenAt, &rec.FailedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Record{}, ErrNotFound
		}
		return Record{}, fmt.Errorf("pushsub: get row: %w", err)
	}
	return rec, nil
}
