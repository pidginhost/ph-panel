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
	ErrStaticDeployNotFound = errors.New("static deploy not found")
	// ErrUploadBusy reports that another request is writing to the deploy.
	ErrUploadBusy = errors.New("static deploy upload is busy")
	// ErrStaticDeployLeaseLost reports that the caller no longer holds the
	// deploy, or that it left applying. The runner must stop touching it.
	ErrStaticDeployLeaseLost = errors.New("static deploy lease is no longer held")
	// ErrStaticDeployNotUploading reports a deploy that no longer takes
	// uploads, so it cannot be finished.
	ErrStaticDeployNotUploading = errors.New("static deploy is not uploading")
)

const staticDeployColumns = `id, domain_id, account_id, state, ticket_hash, ticket_expires_at,
	status_expires_at, staging_id, archive_sha256, total_bytes, received_bytes, files, bytes,
	skipped, notices, note, source, created_by, api_token_id, service_credential_id, error_code, error_message,
	error_line, finish_seq, finished_at, attempts, next_attempt_at, last_error, claimed_by, claimed_at,
	created_at, updated_at`

// StaticDeployLease is how long a runner holds a deploy without refreshing
// it. Every caller uses this one value, so all agree on when a lease has
// passed.
const StaticDeployLease = 5 * time.Minute

// StaticDeployRetryTime is how long after finish a deploy is still tried.
// Past it the deploy is only handed out to be ended (ClaimOverdue).
const StaticDeployRetryTime = time.Hour

// StaticDeployRepo stores the uploads of static site versions and leases
// the applying ones to runners.
//
// Whoever finishes an upload locks the domain's static_sites row
// (StaticSiteRepo.FindForUpdate) before it takes
// nextval('static_deploys_finish_seq'), and commits while holding it. Two
// finishes of one site then commit in the order of their finish_seq, so a
// runner never sees a later deploy applying before an earlier one commits.
type StaticDeployRepo struct {
	db DBTX
}

func NewStaticDeployRepo(db DBTX) *StaticDeployRepo {
	return &StaticDeployRepo{db: db}
}

// Insert opens a deploy; it starts pending.
func (r *StaticDeployRepo) Insert(ctx context.Context, d *models.StaticDeploy) error {
	d.State = models.StaticDeployPending
	if d.Notices == nil {
		d.Notices = []string{}
	}
	notices, err := json.Marshal(d.Notices)
	if err != nil {
		return fmt.Errorf("encode static deploy notices: %w", err)
	}
	err = r.db.QueryRowContext(ctx, `
		INSERT INTO static_deploys
		    (domain_id, account_id, state, ticket_hash, ticket_expires_at, status_expires_at,
		     notices, note, source, created_by, api_token_id, service_credential_id, total_bytes, archive_sha256)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING id, created_at, updated_at`,
		d.DomainID, d.AccountID, d.State, []byte(d.TicketHash), d.TicketExpiresAt, d.StatusExpiresAt,
		notices, d.Note, d.Source, uuidOrNil(d.CreatedBy), uuidOrNil(d.APITokenID), uuidOrNil(d.ServiceCredentialID), d.TotalBytes, d.ArchiveSHA256,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert static deploy: %w", err)
	}
	return nil
}

// FindByID returns the deploy, or nil when there is none.
func (r *StaticDeployRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.StaticDeploy, error) {
	d, err := scanStaticDeploy(r.db.QueryRowContext(ctx,
		`SELECT `+staticDeployColumns+` FROM static_deploys WHERE id=$1`, id))
	if errors.Is(err, ErrStaticDeployNotFound) {
		return nil, nil
	}
	return d, err
}

// ListByDomain returns every deploy of the domain, newest first.
func (r *StaticDeployRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.StaticDeploy, error) {
	return r.list(ctx, "list static deploys", `SELECT `+staticDeployColumns+` FROM static_deploys
		WHERE domain_id=$1 ORDER BY created_at DESC, id DESC`, domainID)
}

// ListRunning returns the domain's deploys that have not ended: pending,
// uploading or applying, oldest first.
func (r *StaticDeployRepo) ListRunning(ctx context.Context, domainID uuid.UUID) ([]models.StaticDeploy, error) {
	return r.list(ctx, "list running static deploys", `SELECT `+staticDeployColumns+` FROM static_deploys
		WHERE domain_id=$1 AND state IN ('pending', 'uploading', 'applying')
		ORDER BY created_at, id`, domainID)
}

func (r *StaticDeployRepo) list(ctx context.Context, what, query string, args ...any) ([]models.StaticDeploy, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.StaticDeploy
	for rows.Next() {
		d, err := scanStaticDeploy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// CountOpenTickets counts the account's deploys whose ticket still
// uploads: pending or uploading, with their upload time not passed at now.
// Count under the account's row lock, so two openings cannot both see room
// for one more.
func (r *StaticDeployRepo) CountOpenTickets(ctx context.Context, accountID uuid.UUID, now time.Time) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM static_deploys
		WHERE account_id=$1 AND state IN ('pending', 'uploading') AND ticket_expires_at > $2`,
		accountID, now).Scan(&n); err != nil {
		return 0, fmt.Errorf("count open static deploy tickets of %s: %w", accountID, err)
	}
	return n, nil
}

// FindForUpdate locks the deploy for the caller's transaction, or returns
// nil when there is none. Like WithUpload it does not wait: a deploy held
// by an upload gives ErrUploadBusy.
func (r *StaticDeployRepo) FindForUpdate(ctx context.Context, id uuid.UUID) (*models.StaticDeploy, error) {
	d, err := scanStaticDeploy(r.db.QueryRowContext(ctx,
		`SELECT `+staticDeployColumns+` FROM static_deploys WHERE id=$1 FOR UPDATE NOWAIT`, id))
	var pgErr *pq.Error
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "55P03":
		return nil, ErrUploadBusy
	case errors.Is(err, ErrStaticDeployNotFound):
		return nil, nil
	}
	return d, err
}

// MarkFinished starts an uploaded deploy: it becomes applying with the
// archive's hash and the next place in the finish order. The caller holds
// the domain's static_sites row (see StaticDeployRepo).
func (r *StaticDeployRepo) MarkFinished(ctx context.Context, id uuid.UUID, sha256 []byte) error {
	res, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET state='applying', archive_sha256=$2,
		finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW(), updated_at=NOW()
		WHERE id=$1 AND state IN ('pending', 'uploading')`, id, sha256)
	if err != nil {
		return fmt.Errorf("finish static deploy %s: %w", id, err)
	}
	return requireOneRow(res, ErrStaticDeployNotUploading)
}

// Fail ends a deploy that has not been finished (pending or uploading)
// as failed with code and message, and reports whether it ended it now.
// An earlier end keeps its own error, and a finished deploy belongs to
// whoever applies it.
func (r *StaticDeployRepo) Fail(ctx context.Context, id uuid.UUID, code, message string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE static_deploys
		SET state='failed', error_code=$2, error_message=$3, error_line=0, updated_at=NOW()
		WHERE id=$1 AND state IN ('pending', 'uploading')`, id, code, message)
	if err != nil {
		return false, fmt.Errorf("fail static deploy %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("fail static deploy %s: %w", id, err)
	}
	return n == 1, nil
}

// StaticDeployFailure is why a deploy failed; Line is the line of the
// site's settings file, or 0.
type StaticDeployFailure struct {
	Code    string
	Message string
	Line    int
}

// FailApplying ends an applying deploy that claimant holds as failed. When
// claimant no longer holds it, or it left applying, nothing changes and
// the answer is ErrStaticDeployLeaseLost. The lease stays until it is
// released.
func (r *StaticDeployRepo) FailApplying(ctx context.Context, id uuid.UUID, claimant string, why StaticDeployFailure) error {
	res, err := r.db.ExecContext(ctx, `UPDATE static_deploys
		SET state='failed', error_code=$3, error_message=$4, error_line=$5, updated_at=NOW()
		WHERE id=$1 AND claimed_by=$2 AND claimed_by<>'' AND state='applying'`,
		id, claimant, why.Code, why.Message, why.Line)
	if err != nil {
		return fmt.Errorf("fail applying static deploy %s: %w", id, err)
	}
	return requireOneRow(res, ErrStaticDeployLeaseLost)
}

// StaticDeployResult is what the node said of a version it made live.
type StaticDeployResult struct {
	Files   int
	Bytes   int64
	Skipped int
	Notices []string
}

// MarkActive ends an applying deploy that claimant holds as the live
// version of its domain; the earlier live one becomes kept. Like
// FailApplying it changes nothing, with ErrStaticDeployLeaseLost, once
// claimant no longer holds the deploy. Run it in the transaction that
// holds the domain's static_sites row and records the live version there.
func (r *StaticDeployRepo) MarkActive(ctx context.Context, id uuid.UUID, claimant string, result StaticDeployResult) error {
	if result.Notices == nil {
		result.Notices = []string{}
	}
	notices, err := json.Marshal(result.Notices)
	if err != nil {
		return fmt.Errorf("encode static deploy notices: %w", err)
	}
	return inTx(ctx, r.db, func(db DBTX) error {
		res, err := db.ExecContext(ctx, `UPDATE static_deploys
			SET state='active', files=$3, bytes=$4, skipped=$5, notices=$6, updated_at=NOW()
			WHERE id=$1 AND claimed_by=$2 AND claimed_by<>'' AND state='applying'`,
			id, claimant, result.Files, result.Bytes, result.Skipped, notices)
		if err != nil {
			return fmt.Errorf("activate static deploy %s: %w", id, err)
		}
		if err := requireOneRow(res, ErrStaticDeployLeaseLost); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE static_deploys SET state='kept', updated_at=NOW()
			WHERE domain_id=(SELECT domain_id FROM static_deploys WHERE id=$1) AND id<>$1 AND state='active'`, id); err != nil {
			return fmt.Errorf("keep the version before static deploy %s: %w", id, err)
		}
		return nil
	})
}

// Retry gives back an applying deploy that claimant holds, to be tried
// again after delay. A wait that would pass the end of
// StaticDeployRetryTime stops there, where the deploy is to be ended; an
// end that could not be stored waits the whole delay. It counts the attempt,
// keeps why it failed and releases the lease in the same write.
func (r *StaticDeployRepo) Retry(ctx context.Context, id uuid.UUID, claimant string, delay time.Duration, why string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE static_deploys
		SET attempts=attempts+1, next_attempt_at=CASE
		        WHEN finished_at + $4::interval > NOW() THEN LEAST(NOW() + $3::interval, finished_at + $4::interval)
		        ELSE NOW() + $3::interval END,
		    last_error=$5, claimed_by='', claimed_at=NULL, updated_at=NOW()
		WHERE id=$1 AND claimed_by=$2 AND claimed_by<>'' AND state='applying'`,
		id, claimant, intervalArg(delay), intervalArg(StaticDeployRetryTime), why)
	if err != nil {
		return fmt.Errorf("retry static deploy %s: %w", id, err)
	}
	return requireOneRow(res, ErrStaticDeployLeaseLost)
}

// SyncReleases makes the domain's finished deploys follow what the node
// holds: present are its versions, live the one it serves. The live one
// becomes active, whatever it was; the others present become kept, and
// active or kept ones that are gone become removed. A nil live says the
// node named none, and then no active version that is present changes. A
// failed deploy whose version is present but not live stays failed, and an
// applying one belongs to its runner. Run it in the transaction that holds
// the domain's static_sites row.
func (r *StaticDeployRepo) SyncReleases(ctx context.Context, domainID uuid.UUID, live *uuid.UUID, present []uuid.UUID) error {
	names := make([]string, len(present))
	for i, id := range present {
		names[i] = id.String()
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE static_deploys SET
		    state = CASE WHEN id = $2 THEN 'active' WHEN id = ANY($3::uuid[]) THEN 'kept' ELSE 'removed' END,
		    error_code = '', error_message = '', error_line = 0, updated_at = NOW()
		WHERE domain_id = $1 AND finish_seq IS NOT NULL AND CASE
		    WHEN id = $2 THEN state IN ('kept', 'removed', 'failed')
		    WHEN id = ANY($3::uuid[]) THEN state = 'removed' OR (state = 'active' AND $2::uuid IS NOT NULL)
		    ELSE state IN ('active', 'kept')
		END`, domainID, uuidOrNil(live), pq.Array(names)); err != nil {
		return fmt.Errorf("sync static deploys of %s: %w", domainID, err)
	}
	return nil
}

// RecordSize stores what the node lists for a version that was made live
// without an answer the runner could read. A size known already stays.
func (r *StaticDeployRepo) RecordSize(ctx context.Context, id uuid.UUID, files int, bytes int64) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET files=$2, bytes=$3, updated_at=NOW()
		WHERE id=$1 AND state='active' AND files=0 AND bytes=0`, id, files, bytes); err != nil {
		return fmt.Errorf("record the size of static deploy %s: %w", id, err)
	}
	return nil
}

// WithUpload holds the deploy across one upload request and hands fn the
// row as it is now. A second request for the same deploy gets ErrUploadBusy
// at once rather than waiting, so two uploads never write the archive
// together. fn may change State, StagingID, TotalBytes, ReceivedBytes,
// ErrorCode and ErrorMessage; they are stored only when fn returns nil.
// WithUpload checks no state of its own: fn gets the deploy in whatever
// state it is and must refuse one that no longer takes uploads.
func (r *StaticDeployRepo) WithUpload(ctx context.Context, id uuid.UUID, fn func(*models.StaticDeploy) error) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		d, err := scanStaticDeploy(db.QueryRowContext(ctx,
			`SELECT `+staticDeployColumns+` FROM static_deploys WHERE id=$1 FOR UPDATE NOWAIT`, id))
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return ErrUploadBusy
		}
		if err != nil {
			return err
		}
		if err := fn(d); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE static_deploys SET state=$2, staging_id=$3,
			total_bytes=$4, received_bytes=$5, error_code=$6, error_message=$7, updated_at=NOW()
			WHERE id=$1`, id, d.State, d.StagingID, d.TotalBytes, d.ReceivedBytes, d.ErrorCode, d.ErrorMessage); err != nil {
			return fmt.Errorf("record static deploy upload: %w", err)
		}
		return nil
	})
}

// ClaimNext leases one applying deploy to claimant for StaticDeployLease,
// or returns nil when none is ready. A deploy is ready when its retry is
// due, StaticDeployRetryTime has not passed since its finish, its account
// is active, it is the first finished of its domain still applying, its own
// lease is free or has passed, no other deploy of its domain is under a live
// lease, and no version of its domain is being activated. So at most one
// runner holds a site, and a site's deploys run in the order of finish.
//
// FOR UPDATE SKIP LOCKED is what makes runners on several connections safe:
// a deploy another transaction is claiming is passed over, not waited on.
// Only the head of a domain can be ready, so passing it over never hands out
// the deploy behind it. A runner that let its lease pass while still working
// learns it from RefreshLease.
func (r *StaticDeployRepo) ClaimNext(ctx context.Context, claimant string) (*models.StaticDeploy, error) {
	return r.claim(ctx, claimant, `s.finished_at > NOW() - $3::interval
		       AND EXISTS (SELECT 1 FROM accounts a WHERE a.id = s.account_id AND a.status = 'active' AND NOT a.billing_hold)`)
}

// ClaimOverdue leases one applying deploy whose StaticDeployRetryTime has
// passed, so that it can be ended, or returns nil when there is none. The
// account does not matter: the deploys of a suspended or deleted one end
// too. Otherwise it claims like ClaimNext.
func (r *StaticDeployRepo) ClaimOverdue(ctx context.Context, claimant string) (*models.StaticDeploy, error) {
	return r.claim(ctx, claimant, `s.finished_at <= NOW() - $3::interval`)
}

// claim leases the first deploy that is due, one of two fixed conditions.
func (r *StaticDeployRepo) claim(ctx context.Context, claimant, due string) (*models.StaticDeploy, error) {
	if claimant == "" {
		return nil, errors.New("repo: claimant is required")
	}
	// #nosec G202 -- due is one of two fixed conditions; every value is a bind parameter
	d, err := scanStaticDeploy(r.db.QueryRowContext(ctx, `
		UPDATE static_deploys SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
		WHERE id = (
		    SELECT s.id FROM static_deploys s
		     WHERE s.state = 'applying'
		       AND `+due+`
		       AND (s.next_attempt_at IS NULL OR s.next_attempt_at <= NOW())
		       AND (s.claimed_at IS NULL OR s.claimed_at < NOW() - $2::interval)
		       AND NOT EXISTS (SELECT 1 FROM static_deploys e
		                        WHERE e.domain_id = s.domain_id AND e.state = 'applying'
		                          AND e.finish_seq < s.finish_seq)
		       AND NOT EXISTS (SELECT 1 FROM static_deploys h
		                        WHERE h.domain_id = s.domain_id AND h.id <> s.id
		                          AND h.claimed_at >= NOW() - $2::interval)
		       AND NOT EXISTS (SELECT 1 FROM static_activations v
		                        WHERE v.domain_id = s.domain_id AND v.running_until > NOW())
		     ORDER BY s.finish_seq
		     FOR UPDATE OF s SKIP LOCKED
		     LIMIT 1
		)
		RETURNING `+staticDeployColumns,
		claimant, intervalArg(StaticDeployLease), intervalArg(StaticDeployRetryTime)))
	if errors.Is(err, ErrStaticDeployNotFound) {
		return nil, nil
	}
	return d, err
}

// RefreshLease extends the caller's hold on an applying deploy. It fails
// once another runner took the deploy over or it left applying, for example
// because the site was turned off.
func (r *StaticDeployRepo) RefreshLease(ctx context.Context, id uuid.UUID, claimant string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET claimed_at=NOW(), updated_at=NOW()
		WHERE id=$1 AND claimed_by=$2 AND state='applying'`, id, claimant)
	if err != nil {
		return fmt.Errorf("refresh static deploy lease: %w", err)
	}
	return requireOneRow(res, ErrStaticDeployLeaseLost)
}

// ReleaseLease gives the site back so its next deploy need not wait for the
// lease to pass. Only the holder can release.
func (r *StaticDeployRepo) ReleaseLease(ctx context.Context, id uuid.UUID, claimant string) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET claimed_by='', claimed_at=NULL, updated_at=NOW()
		WHERE id=$1 AND claimed_by=$2`, id, claimant); err != nil {
		return fmt.Errorf("release static deploy lease: %w", err)
	}
	return nil
}

// Expire ends the pending and uploading deploys whose upload time passed
// before now and returns them. An upload in progress holds its row and is
// left to the next sweep rather than waited on.
func (r *StaticDeployRepo) Expire(ctx context.Context, now time.Time) ([]models.StaticDeploy, error) {
	return r.list(ctx, "expire static deploys", `
		UPDATE static_deploys SET state='expired', updated_at=NOW()
		WHERE id IN (
		    SELECT id FROM static_deploys
		     WHERE state IN ('pending', 'uploading') AND ticket_expires_at <= $1
		     FOR UPDATE SKIP LOCKED
		)
		RETURNING `+staticDeployColumns, now)
}

// FailRunning ends the domain's pending, uploading and applying deploys as
// failed with code and message, and returns them. A lease on one of them is
// left to its holder, whose RefreshLease then fails, so the next deploy of
// the site waits until the holder lets go. Run it in the transaction that
// holds the domain's static_sites row, as whoever finishes a deploy does.
func (r *StaticDeployRepo) FailRunning(ctx context.Context, domainID uuid.UUID, code, message string) ([]models.StaticDeploy, error) {
	return r.list(ctx, "fail running static deploys", `
		UPDATE static_deploys SET state='failed', error_code=$2, error_message=$3, error_line=0, updated_at=NOW()
		WHERE domain_id=$1 AND state IN ('pending', 'uploading', 'applying')
		RETURNING `+staticDeployColumns, domainID, code, message)
}

// KeepActive makes the domain's live deploy kept, as turning the site off
// leaves its version on the node, and returns every kept deploy of the
// domain, the one just kept included.
func (r *StaticDeployRepo) KeepActive(ctx context.Context, domainID uuid.UUID) ([]uuid.UUID, error) {
	// The outer SELECT reads the rows as they were before the UPDATE, so
	// the union names both the deploys kept before and the one kept now.
	rows, err := r.db.QueryContext(ctx, `
		WITH kept AS (
		    UPDATE static_deploys SET state='kept', updated_at=NOW()
		     WHERE domain_id=$1 AND state='active'
		    RETURNING id
		)
		SELECT id FROM kept
		UNION
		SELECT id FROM static_deploys WHERE domain_id=$1 AND state='kept'`, domainID)
	if err != nil {
		return nil, fmt.Errorf("keep live static deploy of %s: %w", domainID, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan kept static deploy: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list kept static deploys of %s: %w", domainID, err)
	}
	return ids, nil
}

// MarkRemoved records that the node deleted the versions ids of the
// domain: those still kept become removed. A deploy made live again in the
// meantime is not touched.
func (r *StaticDeployRepo) MarkRemoved(ctx context.Context, domainID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET state='removed', updated_at=NOW()
		WHERE domain_id=$1 AND id=ANY($2::uuid[]) AND state='kept'`, domainID, pq.Array(names)); err != nil {
		return fmt.Errorf("mark static deploys of %s removed: %w", domainID, err)
	}
	return nil
}

// MarkDeleted records that the node deleted the version id of the domain: a
// kept deploy becomes removed, and so does an active one, as the node does
// not delete the version it serves. A failed one keeps its error.
func (r *StaticDeployRepo) MarkDeleted(ctx context.Context, domainID, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE static_deploys SET state='removed', updated_at=NOW()
		WHERE domain_id=$1 AND id=$2 AND state IN ('kept', 'active')`, domainID, id); err != nil {
		return fmt.Errorf("mark static deploy %s deleted: %w", id, err)
	}
	return nil
}

// SiteBusy reports whether a deploy of the domain is applying, or failed
// with its runner still holding it: turning the site off ends a deploy
// whose runner may be in a call to the node. Ask with the domain's
// static_sites row locked, which keeps a deploy from starting to apply.
func (r *StaticDeployRepo) SiteBusy(ctx context.Context, domainID uuid.UUID) (bool, error) {
	var busy bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM static_deploys WHERE domain_id=$1
		AND (state='applying' OR (state='failed' AND claimed_at >= NOW() - $2::interval)))`,
		domainID, intervalArg(StaticDeployLease)).Scan(&busy); err != nil {
		return false, fmt.Errorf("look for a deploy at work on %s: %w", domainID, err)
	}
	return busy, nil
}

func scanStaticDeploy(row rowScanner) (*models.StaticDeploy, error) {
	var (
		d       models.StaticDeploy
		hash    []byte
		notices []byte
	)
	err := row.Scan(&d.ID, &d.DomainID, &d.AccountID, &d.State, &hash, &d.TicketExpiresAt,
		&d.StatusExpiresAt, &d.StagingID, &d.ArchiveSHA256, &d.TotalBytes, &d.ReceivedBytes, &d.Files, &d.Bytes,
		&d.Skipped, &notices, &d.Note, &d.Source, &d.CreatedBy, &d.APITokenID, &d.ServiceCredentialID, &d.ErrorCode, &d.ErrorMessage,
		&d.ErrorLine, &d.FinishSeq, &d.FinishedAt, &d.Attempts, &d.NextAttemptAt, &d.LastError, &d.ClaimedBy,
		&d.ClaimedAt, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrStaticDeployNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan static deploy: %w", err)
	}
	d.TicketHash = hash
	if err := json.Unmarshal(notices, &d.Notices); err != nil {
		return nil, fmt.Errorf("decode static deploy notices: %w", err)
	}
	return &d, nil
}
