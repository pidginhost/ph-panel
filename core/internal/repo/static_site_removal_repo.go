package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// StaticSiteRemoval is the folder sites/<Domain> of a removed domain that
// the node still has to delete.
type StaticSiteRemoval struct {
	DomainID  uuid.UUID
	AccountID uuid.UUID
	Domain    string
	Attempts  int
}

// StaticSiteRemovalRepo stores which folders of removed domains are still to
// be deleted.
type StaticSiteRemovalRepo struct {
	db DBTX
}

func NewStaticSiteRemovalRepo(db DBTX) *StaticSiteRemovalRepo {
	return &StaticSiteRemovalRepo{db: db}
}

// Add queues the folder of domainID, due after delay.
func (r *StaticSiteRemovalRepo) Add(ctx context.Context, domainID uuid.UUID, delay time.Duration) error {
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO static_site_removals (domain_id, next_attempt_at) VALUES ($1, NOW() + $2::interval)`,
		domainID, intervalArg(delay)); err != nil {
		return fmt.Errorf("queue the static site folder of %s for removal: %w", domainID, err)
	}
	return nil
}

// LockDue returns the removal that is due longest, or nil when none is, and
// keeps it from every other caller until the transaction ends. Those of a
// suspended account wait: it may be in a restore or on its way to another
// node. So do those of an account on billing hold. Skip locked accounts too: termination holds the account row and
// cascades into this queue.
func (r *StaticSiteRemovalRepo) LockDue(ctx context.Context) (*StaticSiteRemoval, error) {
	var x StaticSiteRemoval
	err := r.db.QueryRowContext(ctx, `
		SELECT r.domain_id, d.account_id, d.name, r.attempts
		  FROM static_site_removals r
		  JOIN domains d ON d.id = r.domain_id
		  JOIN accounts a ON a.id = d.account_id
		 WHERE r.next_attempt_at <= NOW() AND (a.status = 'deleted' OR (a.status = 'active' AND NOT a.billing_hold))
		 ORDER BY r.next_attempt_at
		   FOR UPDATE OF a, r SKIP LOCKED
		 LIMIT 1`).Scan(&x.DomainID, &x.AccountID, &x.Domain, &x.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look for a static site folder to remove: %w", err)
	}
	return &x, nil
}

// Postpone records a failed attempt; the next one is due after delay.
func (r *StaticSiteRemovalRepo) Postpone(ctx context.Context, domainID uuid.UUID, delay time.Duration, lastError string) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE static_site_removals SET attempts = attempts + 1, next_attempt_at = NOW() + $2::interval, last_error = $3
		 WHERE domain_id = $1`, domainID, intervalArg(delay), lastError); err != nil {
		return fmt.Errorf("postpone the removal of the static site folder of %s: %w", domainID, err)
	}
	return nil
}

// Delete takes domainID off the queue.
func (r *StaticSiteRemovalRepo) Delete(ctx context.Context, domainID uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM static_site_removals WHERE domain_id = $1`, domainID); err != nil {
		return fmt.Errorf("end the removal of the static site folder of %s: %w", domainID, err)
	}
	return nil
}

// CancelForAccount takes every folder of accountID off the queue and returns
// how many there were. It waits for a removal at work.
func (r *StaticSiteRemovalRepo) CancelForAccount(ctx context.Context, accountID uuid.UUID) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM static_site_removals r USING domains d
		 WHERE d.id = r.domain_id AND d.account_id = $1`, accountID)
	if err != nil {
		return 0, fmt.Errorf("cancel the static site removals of account %s: %w", accountID, err)
	}
	return res.RowsAffected()
}

// ReplacedSince reports whether domainID is no longer a removed domain, or
// its account got a domain of the same name after it, live or removed again:
// the folder may hold that one's files. Two domains of one name never live
// side by side, so the later created one came after the removal.
func (r *StaticSiteRemovalRepo) ReplacedSince(ctx context.Context, domainID uuid.UUID) (bool, error) {
	var replaced bool
	if err := r.db.QueryRowContext(ctx, `
		SELECT d.status <> 'deleted' OR EXISTS (
		           SELECT 1 FROM domains n
		            WHERE n.account_id = d.account_id AND lower(n.name) = lower(d.name) AND n.id <> d.id
		              AND (n.status <> 'deleted' OR n.created_at >= d.created_at))
		  FROM domains d WHERE d.id = $1`, domainID).Scan(&replaced); err != nil {
		return false, fmt.Errorf("look for a domain that took the place of %s: %w", domainID, err)
	}
	return replaced, nil
}

// HadVersions reports whether the node may hold versions of domainID: its
// site was switched, or a finished deploy of it was not removed. Whether a
// failed one left its version there is not known.
func (r *StaticSiteRemovalRepo) HadVersions(ctx context.Context, domainID uuid.UUID) (bool, error) {
	var had bool
	if err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM static_sites
		                WHERE domain_id = $1 AND (active_release IS NOT NULL OR previous_document_root IS NOT NULL))
		    OR EXISTS (SELECT 1 FROM static_deploys
		                WHERE domain_id = $1 AND finish_seq IS NOT NULL AND state <> 'removed')`, domainID).Scan(&had); err != nil {
		return false, fmt.Errorf("look for static site versions of %s: %w", domainID, err)
	}
	return had, nil
}
