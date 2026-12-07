package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrNSApplyRunning = errors.New("a nameserver apply job is already running")
	// ErrNSApplyRevisionChanged reports that the fleet nameserver setting
	// moved past the revision the job was started for.
	ErrNSApplyRevisionChanged = errors.New("fleet nameservers changed since they were read")
	ErrNSApplyNotRunning      = errors.New("no nameserver apply job is running")
)

const nsApplyOneRunning = "dns_ns_apply_jobs_one_running"

const nsApplyColumns = `id, settings_revision, nameservers, phase, cursor, changed, unchanged,
	failed, verified, pending, not_served, last_error, claimed_by, claimed_at, created_at, updated_at`

// DnsNSApplyRepo stores nameserver apply jobs. Every write a runner makes
// is guarded on the job's phase and the runner's claim, so a cancel or a
// lost lease stops it at its next write.
type DnsNSApplyRepo struct {
	db *sql.DB
}

func NewDnsNSApplyRepo(db *sql.DB) *DnsNSApplyRepo {
	return &DnsNSApplyRepo{db: db}
}

func scanNSApplyJob(row interface{ Scan(...any) error }) (*models.NSApplyJob, error) {
	j := &models.NSApplyJob{}
	err := row.Scan(&j.ID, &j.SettingsRevision, &j.Nameservers, &j.Phase, &j.Cursor, &j.Changed, &j.Unchanged,
		&j.Failed, &j.Verified, &j.Pending, &j.NotServed, &j.LastError, &j.ClaimedBy, &j.ClaimedAt, &j.CreatedAt, &j.UpdatedAt)
	return j, err
}

// Create starts a job for nameservers, but only while the JSON setting
// under settingsKey is still at revision.
func (r *DnsNSApplyRepo) Create(ctx context.Context, settingsKey string, revision int64, nameservers []string) (*models.NSApplyJob, error) {
	// One statement snapshots the revision and inventory together. New zones
	// may publish a later settings revision and must not be reverted. The
	// fleet lock orders the snapshot with zone creation and activation.
	var job *models.NSApplyJob
	err := WithDNSFleetActivationLock(ctx, r.db, func(tx *sql.Tx) error {
		var err error
		job, err = scanNSApplyJob(tx.QueryRowContext(ctx, `
		WITH job AS (
		    INSERT INTO dns_ns_apply_jobs (settings_revision, nameservers)
		    SELECT $2, $3 WHERE EXISTS (
		        SELECT 1 FROM system_settings WHERE key = $1 AND (value::jsonb->>'revision')::bigint = $2)
		    RETURNING `+nsApplyColumns+`),
		inventory AS (
		    INSERT INTO dns_ns_apply_zones (job_id, zone_id)
		    SELECT job.id, z.id FROM job CROSS JOIN dns_zones z)
		SELECT `+nsApplyColumns+` FROM job`, settingsKey, revision, pq.Array(nameservers)))
		return err
	})
	var pgErr *pq.Error
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNSApplyRevisionChanged
	case errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == nsApplyOneRunning:
		return nil, ErrNSApplyRunning
	case err != nil:
		return nil, fmt.Errorf("create nameserver apply job: %w", err)
	}
	return job, nil
}

// Latest returns the most recent job, or nil when there has been none.
func (r *DnsNSApplyRepo) Latest(ctx context.Context) (*models.NSApplyJob, error) {
	job, err := scanNSApplyJob(r.db.QueryRowContext(ctx,
		`SELECT `+nsApplyColumns+` FROM dns_ns_apply_jobs ORDER BY created_at DESC, id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load latest nameserver apply job: %w", err)
	}
	return job, nil
}

// Cancel stops the unfinished job and returns it.
func (r *DnsNSApplyRepo) Cancel(ctx context.Context) (*models.NSApplyJob, error) {
	job, err := scanNSApplyJob(r.db.QueryRowContext(ctx, `
		UPDATE dns_ns_apply_jobs SET phase = 'canceled', updated_at = NOW()
		 WHERE phase IN ('apply', 'verify')
		RETURNING `+nsApplyColumns))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNSApplyNotRunning
	}
	if err != nil {
		return nil, fmt.Errorf("cancel nameserver apply job: %w", err)
	}
	return job, nil
}

// ClaimNext takes the unfinished job for claimant unless another runner
// holds it inside its lease. It returns nil when there is no work.
func (r *DnsNSApplyRepo) ClaimNext(ctx context.Context, claimant string, lease time.Duration) (*models.NSApplyJob, error) {
	job, err := scanNSApplyJob(r.db.QueryRowContext(ctx, `
		UPDATE dns_ns_apply_jobs SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
		 WHERE id = (
		    SELECT id FROM dns_ns_apply_jobs
		     WHERE phase IN ('apply', 'verify')
		       AND (claimed_at IS NULL OR claimed_at < NOW() - $2::interval)
		     FOR UPDATE SKIP LOCKED
		     LIMIT 1)
		RETURNING `+nsApplyColumns, claimant, intervalArg(lease)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim nameserver apply job: %w", err)
	}
	return job, nil
}

// RefreshLease extends claimant's hold, or returns ErrJobNotRunning once
// the job finished, was canceled or was claimed by another runner.
func (r *DnsNSApplyRepo) RefreshLease(ctx context.Context, id uuid.UUID, claimant string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE dns_ns_apply_jobs SET claimed_at = NOW(), updated_at = NOW()
		 WHERE id = $1 AND claimed_by = $2 AND phase IN ('apply', 'verify')`, id, claimant)
	if err != nil {
		return fmt.Errorf("refresh nameserver apply lease: %w", err)
	}
	return jobRowTouched(res)
}

// ReleaseLease lets the next tick claim the job without waiting.
func (r *DnsNSApplyRepo) ReleaseLease(ctx context.Context, id uuid.UUID, claimant string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE dns_ns_apply_jobs SET claimed_by = '', claimed_at = NULL
		 WHERE id = $1 AND claimed_by = $2`, id, claimant)
	if err != nil {
		return fmt.Errorf("release nameserver apply lease: %w", err)
	}
	return nil
}

// ZonesAfter lists up to limit snapshotted zone ids in id order after
// cursor, from the start when cursor is nil.
func (r *DnsNSApplyRepo) ZonesAfter(ctx context.Context, jobID uuid.UUID, cursor *uuid.UUID, limit int) ([]uuid.UUID, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT zone_id FROM dns_ns_apply_zones WHERE job_id = $1 AND ($2::uuid IS NULL OR zone_id > $2) ORDER BY zone_id LIMIT $3`, jobID, cursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list DNS zones: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan DNS zone id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ApplyZone sets the zone's NS list and apex NS records to the job's
// nameservers under the zone lock, and in the same transaction moves the
// job's cursor to the zone and counts it, so a resumed job neither skips
// nor recounts it. It returns the zone's domain when the zone changed and
// nil when it already matched. A zone that no longer exists wraps
// sql.ErrNoRows.
func (r *DnsNSApplyRepo) ApplyZone(ctx context.Context, job *models.NSApplyJob, claimant string, zoneID uuid.UUID) (*models.Domain, error) {
	var changed *models.Domain
	// Each batch step holds the fleet lock before the zone lock, the order
	// confirmation and activation use, so bulk rewrites serialize with them.
	err := NewDnsRecordRepo(r.db).withZoneLock(ctx, zoneID, true, func(records *DnsRecordRepo) error {
		domain, err := records.LockDomain(ctx)
		if err != nil {
			return fmt.Errorf("load domain of DNS zone %s: %w", zoneID, err)
		}
		var current pq.StringArray
		if err := records.query.QueryRowContext(ctx,
			`SELECT nameservers FROM dns_zones WHERE id = $1`, zoneID).Scan(&current); err != nil {
			return fmt.Errorf("load DNS zone %s: %w", zoneID, err)
		}
		apex, err := apexNSContents(ctx, records.query, zoneID, domain.Name)
		if err != nil {
			return err
		}
		target := []string(job.Nameservers)
		differs := !slices.Equal(current, target) || !slices.Equal(apex, sortedCopy(target))
		if differs {
			if err := replaceApexNS(ctx, records.query, zoneID, domain.Name, target); err != nil {
				return err
			}
			changed = domain
		}
		res, err := records.query.ExecContext(ctx, `
			UPDATE dns_ns_apply_jobs SET cursor = $3, updated_at = NOW(),
			       changed = changed + CASE WHEN $4 THEN 1 ELSE 0 END,
			       unchanged = unchanged + CASE WHEN $4 THEN 0 ELSE 1 END
			 WHERE id = $1 AND claimed_by = $2 AND phase = 'apply'`, job.ID, claimant, zoneID, differs)
		if err != nil {
			return fmt.Errorf("advance nameserver apply job: %w", err)
		}
		return jobRowTouched(res)
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// apexOwner matches the owner names that mean the zone apex.
const apexOwner = `(name IN ('@', '') OR lower(rtrim(name, '.')) = lower(rtrim($2, '.')))`

func apexNSContents(ctx context.Context, q DBTX, zoneID uuid.UUID, zone string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT content FROM dns_records
		WHERE zone_id = $1 AND upper(type) = 'NS' AND `+apexOwner, zoneID, zone)
	if err != nil {
		return nil, fmt.Errorf("list apex NS of DNS zone %s: %w", zoneID, err)
	}
	defer rows.Close() //nolint:errcheck
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("scan apex NS: %w", err)
		}
		out = append(out, c)
	}
	slices.Sort(out)
	return out, rows.Err()
}

func replaceApexNS(ctx context.Context, q DBTX, zoneID uuid.UUID, zone string, nameservers []string) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM dns_records
		WHERE zone_id = $1 AND upper(type) = 'NS' AND `+apexOwner, zoneID, zone); err != nil {
		return fmt.Errorf("delete apex NS of DNS zone %s: %w", zoneID, err)
	}
	for _, ns := range nameservers {
		if _, err := q.ExecContext(ctx, `INSERT INTO dns_records (zone_id, type, name, content, ttl)
			VALUES ($1, 'NS', '@', $2, 3600)
			ON CONFLICT (zone_id, type, name, content, priority) DO NOTHING`, zoneID, ns); err != nil {
			return fmt.Errorf("insert apex NS %s: %w", ns, err)
		}
	}
	if _, err := q.ExecContext(ctx, `UPDATE dns_zones SET nameservers = $2, serial = serial + 1, updated_at = NOW()
		WHERE id = $1`, zoneID, pq.Array(nameservers)); err != nil {
		return fmt.Errorf("update DNS zone %s nameservers: %w", zoneID, err)
	}
	return nil
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// FailZone counts a zone the apply phase could not rewrite and moves past it.
func (r *DnsNSApplyRepo) FailZone(ctx context.Context, jobID uuid.UUID, claimant string, zoneID uuid.UUID, reason string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE dns_ns_apply_jobs SET cursor = $3, failed = failed + 1, last_error = $4, updated_at = NOW()
		 WHERE id = $1 AND claimed_by = $2 AND phase = 'apply'`, jobID, claimant, zoneID, reason)
	if err != nil {
		return fmt.Errorf("record failed zone: %w", err)
	}
	return jobRowTouched(res)
}

// StartVerify moves the job to verify with each snapshotted zone a DNS node serves
// left to check, counts the others as not served, and drops what older
// jobs left behind. A zone is served when its account is on a node with
// DNS enabled; nothing answers for the rest, so checking them would keep
// the job from ever finishing.
func (r *DnsNSApplyRepo) StartVerify(ctx context.Context, jobID uuid.UUID, claimant string) error {
	return inTx(ctx, r.db, func(tx DBTX) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dns_ns_apply_zones WHERE job_id <> $1`, jobID); err != nil {
			return fmt.Errorf("drop old verify rows: %w", err)
		}
		var notServed int
		if err := tx.QueryRowContext(ctx, `
			WITH zones AS (
			    SELECT z.id, COALESCE(n.dns_enabled, false) AS served
			      FROM dns_ns_apply_zones v
			      JOIN dns_zones z ON z.id = v.zone_id
			      JOIN domains d ON d.id = z.domain_id
			      LEFT JOIN accounts a ON a.id = d.account_id
			      LEFT JOIN nodes n ON n.id = a.node_id
			     WHERE v.job_id = $1),
			removed AS (
			    DELETE FROM dns_ns_apply_zones WHERE job_id = $1
			      AND zone_id IN (SELECT id FROM zones WHERE NOT served)
			    RETURNING zone_id)
			SELECT count(*) FROM removed`, jobID).Scan(&notServed); err != nil {
			return fmt.Errorf("exclude unserved zones: %w", err)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE dns_ns_apply_jobs SET phase = 'verify', cursor = NULL, updated_at = NOW(),
			       pending = (SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = $1),
			       not_served = $3
			 WHERE id = $1 AND claimed_by = $2 AND phase = 'apply'`, jobID, claimant, notServed)
		if err != nil {
			return fmt.Errorf("start verify: %w", err)
		}
		return jobRowTouched(res)
	})
}

// NSVerifyTarget is one zone the verify phase still has to see served.
type NSVerifyTarget struct {
	ZoneID   uuid.UUID
	Domain   models.Domain
	HasNode  bool
	NodeIPv4 string
	NodeIPv6 string
	Repushed bool
}

// VerifyTargets lists up to limit unverified zones in id order after cursor,
// with the address of the node hosting each zone's account.
func (r *DnsNSApplyRepo) VerifyTargets(ctx context.Context, jobID uuid.UUID, cursor *uuid.UUID, limit int) ([]NSVerifyTarget, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT v.zone_id, v.repushed, d.id, d.account_id, d.name, n.id IS NOT NULL,
		       COALESCE(n.ip_address, ''), COALESCE(n.ipv6_address, '')
		  FROM dns_ns_apply_zones v
		  JOIN dns_zones z ON z.id = v.zone_id
		  JOIN domains d ON d.id = z.domain_id
		  JOIN accounts a ON a.id = d.account_id
		  LEFT JOIN nodes n ON n.id = a.node_id
		 WHERE v.job_id = $1 AND ($2::uuid IS NULL OR v.zone_id > $2)
		 ORDER BY v.zone_id LIMIT $3`, jobID, cursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list zones to verify: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []NSVerifyTarget
	for rows.Next() {
		var t NSVerifyTarget
		if err := rows.Scan(&t.ZoneID, &t.Repushed, &t.Domain.ID, &t.Domain.AccountID, &t.Domain.Name,
			&t.HasNode, &t.NodeIPv4, &t.NodeIPv6); err != nil {
			return nil, fmt.Errorf("scan zone to verify: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// NSVerifyResult is one check. Served is "" when the zone verified, and
// otherwise what the node served or why it could not be asked.
type NSVerifyResult struct {
	ZoneID   uuid.UUID
	Served   string
	Repushed bool
}

// RecordVerify stores a batch of checks and moves the cursor to next (nil
// starts the next pass from the beginning). Verified zones leave the job;
// the job is done once none remain.
func (r *DnsNSApplyRepo) RecordVerify(ctx context.Context, jobID uuid.UUID, claimant string, results []NSVerifyResult, next *uuid.UUID) error {
	return inTx(ctx, r.db, func(tx DBTX) error {
		var verified []uuid.UUID
		for _, res := range results {
			if res.Served == "" {
				verified = append(verified, res.ZoneID)
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE dns_ns_apply_zones SET served = $3, repushed = repushed OR $4
				WHERE job_id = $1 AND zone_id = $2`, jobID, res.ZoneID, res.Served, res.Repushed); err != nil {
				return fmt.Errorf("record pending zone: %w", err)
			}
		}
		del, err := tx.ExecContext(ctx, `DELETE FROM dns_ns_apply_zones WHERE job_id = $1 AND zone_id = ANY($2)`,
			jobID, pq.Array(verified))
		if err != nil {
			return fmt.Errorf("record verified zones: %w", err)
		}
		n, err := del.RowsAffected()
		if err != nil {
			return fmt.Errorf("record verified zones: %w", err)
		}
		res, err := tx.ExecContext(ctx, `
			WITH left_over AS (SELECT count(*) AS n FROM dns_ns_apply_zones WHERE job_id = $1)
			UPDATE dns_ns_apply_jobs SET cursor = $3, verified = verified + $4, updated_at = NOW(),
			       pending = (SELECT n FROM left_over),
			       phase = CASE WHEN (SELECT n FROM left_over) = 0 THEN 'done' ELSE phase END
			 WHERE id = $1 AND claimed_by = $2 AND phase = 'verify'`, jobID, claimant, next, n)
		if err != nil {
			return fmt.Errorf("advance verify: %w", err)
		}
		return jobRowTouched(res)
	})
}

// PendingZones lists up to limit zones whose last check failed, by domain
// name, and how many there are in all.
func (r *DnsNSApplyRepo) PendingZones(ctx context.Context, jobID uuid.UUID, limit int) ([]models.NSApplyPendingZone, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = $1 AND served <> ''`,
		jobID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count pending zones: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.name, v.served FROM dns_ns_apply_zones v
		  JOIN dns_zones z ON z.id = v.zone_id
		  JOIN domains d ON d.id = z.domain_id
		 WHERE v.job_id = $1 AND v.served <> ''
		 ORDER BY d.name LIMIT $2`, jobID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list pending zones: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out := []models.NSApplyPendingZone{}
	for rows.Next() {
		var p models.NSApplyPendingZone
		if err := rows.Scan(&p.Domain, &p.Served); err != nil {
			return nil, 0, fmt.Errorf("scan pending zone: %w", err)
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}
