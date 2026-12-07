package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	// ErrNSStageUnfinished means another stage is still staging or
	// canceling.
	ErrNSStageUnfinished = errors.New("a nameserver stage is already in progress")
	// ErrNSStageLeaseLost means the worker no longer holds the stage; it
	// wraps ErrJobNotRunning so keepAlive cancels the work.
	ErrNSStageLeaseLost = fmt.Errorf("nameserver stage lease lost: %w", ErrJobNotRunning)
)

const (
	nsStageColumns = `id, base_revision, entries, candidates, phase, blocked_reason, zones_total, zones_ready,
		fingerprint, target_generations, activated_revision, converged_at, created_by, canceled_by,
		created_at, updated_at, checked_at, activated_at, cancel_requested_at, canceled_at`
	nsStageOneUnfinished = "dns_ns_stage_jobs_one_unfinished"
	// nsStageFenced brackets every write under a claim: $1 is the job id
	// and $2 the claim token.
	nsStageFenced = ` AND claim_token = $2 AND claim_expires_at > NOW()`
)

// NSStageClaim is one worker's hold on a stage job.
type NSStageClaim struct {
	Token uuid.UUID
	Job   models.NSStageJob
}

// NSStageRepo stores fleet nameserver stage jobs.
type NSStageRepo struct {
	db *sql.DB
}

func NewNSStageRepo(db *sql.DB) *NSStageRepo {
	return &NSStageRepo{db: db}
}

func scanNSStageJob(row interface{ Scan(...any) error }) (*models.NSStageJob, error) {
	j := &models.NSStageJob{}
	var entries, gens []byte
	var candidates []uuid.UUID
	if err := row.Scan(&j.ID, &j.BaseRevision, &entries, pq.Array(&candidates), &j.Phase, &j.BlockedReason,
		&j.ZonesTotal, &j.ZonesReady, &j.Fingerprint, &gens, &j.ActivatedRevision, &j.ConvergedAt,
		&j.CreatedBy, &j.CanceledBy, &j.CreatedAt, &j.UpdatedAt, &j.CheckedAt, &j.ActivatedAt,
		&j.CancelRequestedAt, &j.CanceledAt); err != nil {
		return nil, err
	}
	j.Candidates = candidates
	if err := json.Unmarshal(entries, &j.Entries); err != nil {
		return nil, fmt.Errorf("decode nameserver stage entries: %w", err)
	}
	if err := json.Unmarshal(gens, &j.TargetGenerations); err != nil {
		return nil, fmt.Errorf("decode nameserver stage generations: %w", err)
	}
	return j, nil
}

// CreateNSStageJob inserts j in q, which is the caller's transaction under
// the DNS fleet activation lock, and fills in its stored fields. A second
// unfinished stage is ErrNSStageUnfinished.
func CreateNSStageJob(ctx context.Context, q DBTX, j *models.NSStageJob) error {
	entries, err := json.Marshal(j.Entries)
	if err != nil {
		return fmt.Errorf("encode nameserver stage entries: %w", err)
	}
	stored, err := scanNSStageJob(q.QueryRowContext(ctx, `
		INSERT INTO dns_ns_stage_jobs (base_revision, entries, candidates, created_by)
		VALUES ($1, $2, $3, $4) RETURNING `+nsStageColumns,
		j.BaseRevision, entries, pq.Array(j.Candidates), j.CreatedBy))
	var pgErr *pq.Error
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == nsStageOneUnfinished:
		return ErrNSStageUnfinished
	case err != nil:
		return fmt.Errorf("create nameserver stage: %w", err)
	}
	*j = *stored
	return nil
}

// UnfinishedNSStageJob returns the staging or canceling job, or nil. With
// lock set it holds the row until q commits.
func UnfinishedNSStageJob(ctx context.Context, q DBTX, lock bool) (*models.NSStageJob, error) {
	query := `SELECT ` + nsStageColumns + ` FROM dns_ns_stage_jobs WHERE phase IN ('staging', 'canceling')`
	if lock {
		query += ` FOR UPDATE`
	}
	j, err := scanNSStageJob(q.QueryRowContext(ctx, query))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load unfinished nameserver stage: %w", err)
	}
	return j, nil
}

// LockNSStageJob loads job id FOR UPDATE in q, or nil when it is gone.
func LockNSStageJob(ctx context.Context, q DBTX, id uuid.UUID) (*models.NSStageJob, error) {
	j, err := scanNSStageJob(q.QueryRowContext(ctx,
		`SELECT `+nsStageColumns+` FROM dns_ns_stage_jobs WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock nameserver stage %s: %w", id, err)
	}
	return j, nil
}

// LatestNSStageJob returns the most recent stage, or nil when none ran.
func (r *NSStageRepo) LatestNSStageJob(ctx context.Context) (*models.NSStageJob, error) {
	return LatestNSStageJobTx(ctx, r.db)
}

// LatestNSStageJobTx is LatestNSStageJob through q.
func LatestNSStageJobTx(ctx context.Context, q DBTX) (*models.NSStageJob, error) {
	j, err := scanNSStageJob(q.QueryRowContext(ctx,
		`SELECT `+nsStageColumns+` FROM dns_ns_stage_jobs ORDER BY created_at DESC, id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load latest nameserver stage: %w", err)
	}
	return j, nil
}

// StagingCandidates lists the candidate publishers of the staging job, in
// q. A canceling job has none: its candidates are being withdrawn.
func StagingCandidates(ctx context.Context, q DBTX) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := q.QueryRowContext(ctx,
		`SELECT candidates FROM dns_ns_stage_jobs WHERE phase = 'staging'`).Scan(pq.Array(&ids))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load staged nameserver candidates: %w", err)
	}
	return ids, nil
}

// ClaimDue takes every stage with work left (staging, canceling, or
// activated but not yet acknowledged everywhere) whose lease is free.
func (r *NSStageRepo) ClaimDue(ctx context.Context, lease time.Duration) ([]NSStageClaim, error) {
	token := uuid.New()
	rows, err := r.db.QueryContext(ctx, `
		UPDATE dns_ns_stage_jobs SET claim_token = $1, claim_expires_at = NOW() + $2::interval
		 WHERE id IN (
		    SELECT id FROM dns_ns_stage_jobs
		     WHERE (phase IN ('staging', 'canceling') OR (phase = 'activated' AND converged_at IS NULL))
		       AND (claim_expires_at IS NULL OR claim_expires_at <= NOW())
		     FOR UPDATE SKIP LOCKED)
		RETURNING `+nsStageColumns, token, msInterval(lease))
	if err != nil {
		return nil, fmt.Errorf("claim nameserver stages: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []NSStageClaim
	for rows.Next() {
		j, err := scanNSStageJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan nameserver stage: %w", err)
		}
		out = append(out, NSStageClaim{Token: token, Job: *j})
	}
	return out, rows.Err()
}

// fenced runs a write that must still hold the claim.
func (r *NSStageRepo) fenced(ctx context.Context, q DBTX, c *NSStageClaim, query string, args ...any) error {
	res, err := q.ExecContext(ctx, query, append([]any{c.Job.ID, c.Token}, args...)...)
	if err != nil {
		return fmt.Errorf("update nameserver stage %s: %w", c.Job.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(ErrNSStageLeaseLost, err)
	}
	return nil
}

// RefreshLease extends the claim, or returns ErrNSStageLeaseLost.
func (r *NSStageRepo) RefreshLease(ctx context.Context, c *NSStageClaim, lease time.Duration) error {
	return r.fenced(ctx, r.db, c, `UPDATE dns_ns_stage_jobs SET claim_expires_at = NOW() + $3::interval
		WHERE id = $1`+nsStageFenced, msInterval(lease))
}

// Release frees the claim so the next pass can take the job at once.
func (r *NSStageRepo) Release(ctx context.Context, c *NSStageClaim) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dns_ns_stage_jobs SET claim_token = NULL, claim_expires_at = NULL
		WHERE id = $1 AND claim_token = $2`, c.Job.ID, c.Token)
	if err != nil {
		return fmt.Errorf("release nameserver stage %s: %w", c.Job.ID, err)
	}
	return nil
}

// RecordProgress stores the outcome of a check while the job is still in
// the phase the worker checked.
func (r *NSStageRepo) RecordProgress(ctx context.Context, c *NSStageClaim, reason string, total, ready int, fingerprint []byte, gens map[uuid.UUID]int64) error {
	if gens == nil {
		gens = map[uuid.UUID]int64{}
	}
	raw, err := json.Marshal(gens)
	if err != nil {
		return fmt.Errorf("encode nameserver stage generations: %w", err)
	}
	return r.fenced(ctx, r.db, c, `UPDATE dns_ns_stage_jobs SET blocked_reason = $4, zones_total = $5, zones_ready = $6,
		fingerprint = $7, target_generations = $8, checked_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND phase = $3`+nsStageFenced, c.Job.Phase, reason, total, ready, fingerprint, raw)
}

// MarkActivated records activation at revision in tx, the transaction
// that wrote the setting, with the zones the verification counted. The
// job must still be staging under the claim.
func (r *NSStageRepo) MarkActivated(ctx context.Context, tx DBTX, c *NSStageClaim, revision int64, zones int) error {
	return r.fenced(ctx, tx, c, `UPDATE dns_ns_stage_jobs SET phase = 'activated', activated_at = NOW(),
		activated_revision = $3, blocked_reason = '', zones_total = $4, zones_ready = $4, checked_at = NOW(),
		updated_at = NOW()
		WHERE id = $1 AND phase = 'staging'`+nsStageFenced, revision, zones)
}

// MarkConverged records that every participant applied the activated set.
func (r *NSStageRepo) MarkConverged(ctx context.Context, c *NSStageClaim) error {
	return r.fenced(ctx, r.db, c, `UPDATE dns_ns_stage_jobs SET converged_at = NOW(), blocked_reason = '', updated_at = NOW()
		WHERE id = $1 AND phase = 'activated' AND converged_at IS NULL`+nsStageFenced)
}

// MarkCanceled records that every candidate acknowledged its cleanup.
func (r *NSStageRepo) MarkCanceled(ctx context.Context, c *NSStageClaim) error {
	return r.fenced(ctx, r.db, c, `UPDATE dns_ns_stage_jobs SET phase = 'canceled', canceled_at = NOW(),
		blocked_reason = '', updated_at = NOW()
		WHERE id = $1 AND phase = 'canceling'`+nsStageFenced)
}

// MarkNSStageCanceling moves the staging job id to canceling in q, the
// caller's transaction holding the row lock.
func MarkNSStageCanceling(ctx context.Context, q DBTX, id, adminID uuid.UUID) error {
	res, err := q.ExecContext(ctx, `UPDATE dns_ns_stage_jobs SET phase = 'canceling', cancel_requested_at = NOW(),
		canceled_by = $2, blocked_reason = '', updated_at = NOW() WHERE id = $1 AND phase = 'staging'`, id, nullUUID(adminID))
	if err != nil {
		return fmt.Errorf("cancel nameserver stage %s: %w", id, err)
	}
	return jobRowTouched(res)
}

func nullUUID(id uuid.UUID) uuid.NullUUID {
	return uuid.NullUUID{UUID: id, Valid: id != uuid.Nil}
}
