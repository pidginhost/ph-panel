package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// DelegationCheck is a domain with its last parent delegation check. A
// domain never checked has an empty Status and a nil CheckedAt.
type DelegationCheck struct {
	DomainID         uuid.UUID
	DomainName       string
	SettingsRevision int64
	Status           string
	ObservedNS       []string
	SoleParent       bool
	Error            string
	CheckedAt        *time.Time
	// Fresh is set when the check compared with the requested settings
	// revision and finished within the requested age.
	Fresh bool
}

// DelegationRepo stores the last delegation check per domain. Ages are
// measured with the database clock only.
type DelegationRepo struct {
	db *sql.DB
}

func NewDelegationRepo(db *sql.DB) *DelegationRepo {
	return &DelegationRepo{db: db}
}

// ListForAccount returns accountID's live domains with their checks,
// limited to domainID when it is valid. Fresh is judged against revision
// and maxAge.
func (r *DelegationRepo) ListForAccount(ctx context.Context, accountID uuid.UUID, domainID uuid.NullUUID, revision int64, maxAge time.Duration) ([]DelegationCheck, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.id, d.name, COALESCE(c.settings_revision, 0), COALESCE(c.status, ''),
		       COALESCE(c.observed_ns, '{}'), COALESCE(c.sole_parent, false), COALESCE(c.error, ''),
		       c.checked_at,
		       COALESCE(c.settings_revision = $3 AND c.checked_at > now() - make_interval(secs => $4), false)
		  FROM domains d
		  LEFT JOIN domain_delegation_checks c ON c.domain_id = d.id
		 WHERE d.account_id = $1 AND d.status != 'deleted' AND ($2::uuid IS NULL OR d.id = $2)
		 ORDER BY d.name`,
		accountID, domainID, revision, maxAge.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list delegation checks for account %s: %w", accountID, err)
	}
	defer rows.Close() //nolint:errcheck
	var out []DelegationCheck
	for rows.Next() {
		var c DelegationCheck
		var checkedAt sql.NullTime
		if err := rows.Scan(&c.DomainID, &c.DomainName, &c.SettingsRevision, &c.Status,
			pq.Array(&c.ObservedNS), &c.SoleParent, &c.Error, &checkedAt, &c.Fresh); err != nil {
			return nil, fmt.Errorf("scan delegation check: %w", err)
		}
		if checkedAt.Valid {
			c.CheckedAt = &checkedAt.Time
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Store records c as its domain's latest check, keeping the manual check
// time, and sets c.CheckedAt.
func (r *DelegationRepo) Store(ctx context.Context, c *DelegationCheck) error {
	observed := c.ObservedNS
	if observed == nil {
		observed = []string{}
	}
	var checkedAt time.Time
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO domain_delegation_checks
		       (domain_id, settings_revision, status, observed_ns, sole_parent, error, checked_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (domain_id) DO UPDATE SET
		       settings_revision = EXCLUDED.settings_revision, status = EXCLUDED.status,
		       observed_ns = EXCLUDED.observed_ns, sole_parent = EXCLUDED.sole_parent,
		       error = EXCLUDED.error, checked_at = EXCLUDED.checked_at
		RETURNING checked_at`,
		c.DomainID, c.SettingsRevision, c.Status, pq.Array(observed), c.SoleParent, c.Error,
	).Scan(&checkedAt)
	if err != nil {
		return fmt.Errorf("store delegation check for %s: %w", c.DomainID, err)
	}
	c.ObservedNS, c.CheckedAt = observed, &checkedAt
	return nil
}

// ReserveManual records a manual check of domainID now, unless that domain
// had one within window or accountID already had perAccount within window.
// Then it records nothing and returns how long until a check is allowed.
// The account row lock serializes reservations, so concurrent requests
// cannot overrun either limit.
//
// Counting manual_checked_at is exact: a domain can hold at most one
// manual check per window, and that check is its manual_checked_at.
func (r *DelegationRepo) ReserveManual(ctx context.Context, accountID, domainID uuid.UUID, revision int64, window time.Duration, perAccount int) (retryAfter time.Duration, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin manual delegation check: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, accountID); err != nil {
		return 0, fmt.Errorf("lock account %s: %w", accountID, err)
	}
	var wait float64
	err = tx.QueryRowContext(ctx, `
		SELECT EXTRACT(EPOCH FROM manual_checked_at + make_interval(secs => $2) - now())
		  FROM domain_delegation_checks
		 WHERE domain_id = $1 AND manual_checked_at > now() - make_interval(secs => $2)`,
		domainID, window.Seconds()).Scan(&wait)
	switch {
	case err == nil:
		return retryWait(wait), tx.Rollback()
	case !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("read manual check of %s: %w", domainID, err)
	}
	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(EXTRACT(EPOCH FROM min(c.manual_checked_at) + make_interval(secs => $2) - now()), 0)
		  FROM domain_delegation_checks c
		  JOIN domains d ON d.id = c.domain_id
		 WHERE d.account_id = $1 AND c.manual_checked_at > now() - make_interval(secs => $2)`,
		accountID, window.Seconds()).Scan(&count, &wait)
	if err != nil {
		return 0, fmt.Errorf("count manual checks of account %s: %w", accountID, err)
	}
	if count >= perAccount {
		return retryWait(wait), tx.Rollback()
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO domain_delegation_checks (domain_id, settings_revision, status, manual_checked_at)
		VALUES ($1, $2, 'unknown', now())
		ON CONFLICT (domain_id) DO UPDATE SET manual_checked_at = EXCLUDED.manual_checked_at`,
		domainID, revision); err != nil {
		return 0, fmt.Errorf("reserve manual check of %s: %w", domainID, err)
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit manual check of %s: %w", domainID, err)
	}
	return 0, nil
}

// retryWait rounds seconds up to a whole, nonzero number of seconds, the
// unit Retry-After carries.
func retryWait(seconds float64) time.Duration {
	return time.Duration(max(1, math.Ceil(seconds))) * time.Second
}
