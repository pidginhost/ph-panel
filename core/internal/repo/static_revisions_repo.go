package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// staticRevisionsDueLock makes the panel processes claim one after another,
// so that together they stay within the limit.
const staticRevisionsDueLock = "static-revisions-due"

const staticRevisionsColumns = `account_id, enabled, version, confirmed_version, attempts, next_attempt_at, changed_at`

// StaticRevisionsClaim is a choice that the holder has the account's node
// confirm. It holds what was stored when it was claimed.
type StaticRevisionsClaim struct {
	models.StaticRevisions
	NodeID uuid.UUID
	Holder uuid.UUID
}

// StaticRevisionsRepo stores which accounts keep earlier versions of their
// static sites, and whether the node confirmed it.
type StaticRevisionsRepo struct {
	db DBTX
}

func NewStaticRevisionsRepo(db DBTX) *StaticRevisionsRepo {
	return &StaticRevisionsRepo{db: db}
}

func staticRevisionsFields(s *models.StaticRevisions) []any {
	return []any{&s.AccountID, &s.Enabled, &s.Version, &s.ConfirmedVersion, &s.Attempts, &s.NextAttemptAt, &s.ChangedAt}
}

// Find returns the account's choice, or nil when it has none.
func (r *StaticRevisionsRepo) Find(ctx context.Context, accountID uuid.UUID) (*models.StaticRevisions, error) {
	var s models.StaticRevisions
	err := r.db.QueryRowContext(ctx, `SELECT `+staticRevisionsColumns+` FROM static_revisions WHERE account_id=$1`, accountID).
		Scan(staticRevisionsFields(&s)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load the static revisions choice of %s: %w", accountID, err)
	}
	return &s, nil
}

// Decide makes the first choice for an account that has none and returns the
// one in force: on when the account has versions of a static site, whose
// rollback an upgrade must not take away, otherwise off.
func (r *StaticRevisionsRepo) Decide(ctx context.Context, accountID uuid.UUID) (*models.StaticRevisions, error) {
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO static_revisions (account_id, enabled)
		SELECT a.id, `+accountHasVersions+` FROM (SELECT $1::uuid AS id) a
		ON CONFLICT (account_id) DO NOTHING`, accountID); err != nil {
		return nil, fmt.Errorf("decide the static revisions of %s: %w", accountID, err)
	}
	return r.Find(ctx, accountID)
}

// accountHasVersions is the condition that a live domain of the account a.id
// has a live version, or one that was live and is still on the node: turning
// a site off keeps them, with nothing but the deploys to tell of them.
const accountHasVersions = `(` + accountHasLiveSite + ` OR
		EXISTS (SELECT 1 FROM static_deploys p JOIN domains d ON d.id = p.domain_id
		         WHERE d.account_id = a.id AND d.status <> 'deleted' AND p.state IN ('active', 'kept')))`

// decideBatch is how many accounts DecideMissing decides in one transaction,
// which holds them until it ends.
const decideBatch = 100

// DecideMissing is Decide for every account that has no choice and whose node
// reported at or after since that it keeps earlier versions. Deleted accounts
// are left out, and so are those whose row is locked against new references,
// which can last as long as a call to a node: the next call decides them.
func (r *StaticRevisionsRepo) DecideMissing(ctx context.Context, since time.Time) error {
	for {
		// The new rows lock their accounts for the foreign key. Done here, that
		// waits for nobody.
		res, err := r.db.ExecContext(ctx, `
			INSERT INTO static_revisions (account_id, enabled)
			SELECT a.id, `+accountHasVersions+`
			  FROM accounts a JOIN node_health h ON h.node_id = a.node_id
			 WHERE $1 = ANY(h.capabilities) AND h.received_at >= $2 AND a.status <> 'deleted'
			   AND NOT EXISTS (SELECT 1 FROM static_revisions r WHERE r.account_id = a.id)
			 LIMIT $3
			   FOR KEY SHARE OF a SKIP LOCKED
			ON CONFLICT (account_id) DO NOTHING`, models.StaticRevisionsCapability, since, decideBatch)
		if err != nil {
			return fmt.Errorf("decide the static revisions of accounts without a choice: %w", err)
		}
		// Fewer than a batch are the last ones, or others were decided at the
		// same time; the next call finds what is left.
		if n, err := res.RowsAffected(); err != nil || n < decideBatch {
			return err
		}
	}
}

// Set stores the choice and reports whether it is a new one, which the node
// then has to confirm. A claim on an earlier choice stays, so the node gets
// one call at a time; the new choice is due once that claim ends.
func (r *StaticRevisionsRepo) Set(ctx context.Context, accountID uuid.UUID, enabled bool) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO static_revisions AS s (account_id, enabled) VALUES ($1, $2)
		ON CONFLICT (account_id) DO UPDATE SET
		    enabled = EXCLUDED.enabled, version = s.version + 1, attempts = 0,
		    next_attempt_at = NOW(), changed_at = NOW()
		WHERE s.enabled <> EXCLUDED.enabled`, accountID, enabled)
	if err != nil {
		return false, fmt.Errorf("store the static revisions choice of %s: %w", accountID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store the static revisions choice of %s: %w", accountID, err)
	}
	return n > 0, nil
}

// Reopen has the node confirm the choice again, because the account is on
// another node or its files were replaced. An answer to an earlier call no
// longer counts. An account without a choice stays without one.
func (r *StaticRevisionsRepo) Reopen(ctx context.Context, accountID uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE static_revisions SET version = version + 1, attempts = 0, next_attempt_at = NOW()
		 WHERE account_id = $1`, accountID); err != nil {
		return fmt.Errorf("reopen the static revisions choice of %s: %w", accountID, err)
	}
	return nil
}

// Due claims choices that the node has to confirm for lease: first those that
// were changed or opened again, for which a customer may wait, then the first
// choices, each due longest first. No more than limit are claimed at once by all panel
// processes together, no more than perNode of them on one node, so that a slow
// node does not keep the others waiting, and an account only once. Those of an
// account that is not active or is on billing hold wait: it may be in a restore
// or on its way to another node. End each claim with Confirm or Postpone; one
// that is not ended can be claimed again after lease.
func (r *StaticRevisionsRepo) Due(ctx context.Context, limit, perNode int, lease time.Duration) ([]StaticRevisionsClaim, error) {
	var claims []StaticRevisionsClaim
	holder := uuid.New()
	err := inTx(ctx, r.db, func(db DBTX) error {
		if _, err := db.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, staticRevisionsDueLock); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		// One at a time, as each claim counts for the next one.
		for {
			c := StaticRevisionsClaim{Holder: holder}
			// The time is read from the clock, as the transaction may have
			// waited for the lock.
			err := db.QueryRowContext(ctx, `
				WITH held AS (
				    SELECT a.node_id FROM static_revisions s JOIN accounts a ON a.id = s.account_id
				     WHERE s.claimed_until > clock_timestamp()
				), due AS (
				    SELECT s.account_id AS id, a.node_id
				      FROM static_revisions s JOIN accounts a ON a.id = s.account_id
				     WHERE s.confirmed_version < s.version AND s.next_attempt_at <= clock_timestamp()
				       AND (s.claimed_until IS NULL OR s.claimed_until <= clock_timestamp())
				       AND a.status = 'active' AND NOT a.billing_hold AND a.node_id IS NOT NULL
				       AND (SELECT COUNT(*) FROM held) < $1
				       AND NOT EXISTS (SELECT 1 FROM held h WHERE h.node_id = a.node_id HAVING COUNT(*) >= $2)
				     ORDER BY s.version = 1, s.next_attempt_at
				       FOR UPDATE OF s SKIP LOCKED
				     LIMIT 1
				)
				UPDATE static_revisions SET claimed_by = $3, claimed_until = clock_timestamp() + $4::interval
				  FROM due WHERE account_id = due.id
				RETURNING `+staticRevisionsColumns+`, due.node_id`, limit, perNode, holder, intervalArg(lease)).
				Scan(append(staticRevisionsFields(&c.StaticRevisions), &c.NodeID)...)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			claims = append(claims, c)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("claim due static revisions: %w", err)
	}
	return claims, nil
}

// Confirm ends the claim after its node applied it. It reports whether that
// confirms the choice: not when the choice or the node changed meanwhile,
// which leaves it due, nor when another worker took the claim over.
func (r *StaticRevisionsRepo) Confirm(ctx context.Context, c StaticRevisionsClaim) (bool, error) {
	var confirmed bool
	err := r.db.QueryRowContext(ctx, `
		UPDATE static_revisions s SET
		    confirmed_version = CASE WHEN s.version = $3
		        AND EXISTS (SELECT 1 FROM accounts a WHERE a.id = s.account_id AND a.node_id = $4)
		        THEN s.version ELSE s.confirmed_version END,
		    claimed_by = NULL, claimed_until = NULL
		 WHERE s.account_id = $1 AND s.claimed_by = $2
		RETURNING s.confirmed_version = s.version`, c.AccountID, c.Holder, c.Version, c.NodeID).Scan(&confirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("confirm the static revisions of %s: %w", c.AccountID, err)
	}
	return confirmed, nil
}

// Postpone ends the claim without a confirmation; the next attempt is due
// after delay, or at once when the choice changed meanwhile. A claim that
// another worker took over is left alone.
func (r *StaticRevisionsRepo) Postpone(ctx context.Context, c StaticRevisionsClaim, delay time.Duration) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE static_revisions SET
		    attempts = CASE WHEN version = $3 THEN attempts + 1 ELSE attempts END,
		    next_attempt_at = CASE WHEN version = $3 THEN NOW() + $4::interval ELSE next_attempt_at END,
		    claimed_by = NULL, claimed_until = NULL
		 WHERE account_id = $1 AND claimed_by = $2`, c.AccountID, c.Holder, c.Version, intervalArg(delay)); err != nil {
		return fmt.Errorf("postpone the static revisions of %s: %w", c.AccountID, err)
	}
	return nil
}
