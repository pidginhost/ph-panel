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
	ErrCpanelMigrationNotFound = errors.New("cpanel migration not found")
	// ErrCpanelMigrationNoCredentials reports that there is nothing left to
	// reveal: the generated passwords were already handed over once and
	// nulled, or the job never produced any.
	ErrCpanelMigrationNoCredentials       = errors.New("cpanel migration has no credentials to reveal")
	ErrCpanelMigrationCredentialsNotReady = errors.New("cpanel migration credentials are not ready")
	ErrCpanelMigrationNotAwaitingReview   = errors.New("cpanel migration is not awaiting review")
	// ErrCpanelMigrationLeaseLost reports that the caller no longer holds the
	// job. A runner that sees this has been superseded and must stop touching
	// the job, or two runners drive one import.
	ErrCpanelMigrationLeaseLost = errors.New("cpanel migration lease is held by another runner")
	// ErrCpanelMigrationFinished reports a write to a job that has already
	// stopped for good. A phase running when an operator cancels sees this
	// rather than resurrecting the job it no longer owns.
	ErrCpanelMigrationFinished = errors.New("cpanel migration has already finished")
	// ErrCpanelMigrationRunning reports a delete of a job that is still
	// going. Its staging id and source credential live on the row, so
	// dropping it is what makes both unreachable.
	ErrCpanelMigrationRunning    = errors.New("cpanel migration is still running or awaiting cleanup")
	ErrCpanelMigrationUploadBusy = errors.New("cpanel migration is being updated")
)

const cpanelMigrationColumns = `
	id, created_by, reseller_id, source_kind, source_host, source_port, source_username,
	source_token_enc, insecure_skip_tls, account_id, node_id, plan_id, auto_apply,
	staging_id, archive_bytes, plan_json, result_json, credentials_enc,
	credentials_revealed_at, status, phase, error, claimed_by, claimed_at,
	started_at, finished_at, created_at, updated_at,
	source_ftp_user, backup_pid, backup_baseline, archive_name`

type CpanelMigrationRepo struct {
	db *sql.DB
}

func NewCpanelMigrationRepo(db *sql.DB) *CpanelMigrationRepo {
	return &CpanelMigrationRepo{db: db}
}

func (r *CpanelMigrationRepo) Insert(ctx context.Context, m *models.CpanelMigration) error {
	if m == nil {
		return errors.New("repo: nil CpanelMigration")
	}
	if m.CreatedBy == uuid.Nil || m.ResellerID == uuid.Nil {
		return errors.New("repo: creator and reseller are required")
	}
	switch m.SourceKind {
	case models.CpanelMigrationSourceRemote, models.CpanelMigrationSourceUpload:
	default:
		return fmt.Errorf("repo: unsupported cpanel migration source %q", m.SourceKind)
	}
	if m.Status == "" {
		m.Status = models.CpanelMigrationStatusPending
	}
	if m.Phase == "" {
		m.Phase = models.CpanelMigrationPhaseValidating
	}
	if m.SourceKind == models.CpanelMigrationSourceRemote && m.SourcePort == 0 {
		m.SourcePort = 2083
	}

	err := r.db.QueryRowContext(ctx, `
		INSERT INTO cpanel_migrations
		    (created_by, reseller_id, source_kind, source_host, source_port, source_username,
		     source_token_enc, insecure_skip_tls, account_id, node_id, plan_id, auto_apply,
		     status, phase)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING id, created_at, updated_at`,
		m.CreatedBy, m.ResellerID, m.SourceKind, m.SourceHost, m.SourcePort, m.SourceUsername,
		m.SourceTokenEnc, m.InsecureSkipTLS, uuidOrNil(m.AccountID), uuidOrNil(m.NodeID),
		uuidOrNil(m.PlanID), m.AutoApply, m.Status, m.Phase,
	).Scan(&m.ID, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert cpanel migration: %w", err)
	}
	return nil
}

func uuidOrNil(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return *id
}

func (r *CpanelMigrationRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.CpanelMigration, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+cpanelMigrationColumns+` FROM cpanel_migrations WHERE id = $1`, id)
	return scanCpanelMigration(row)
}

func (r *CpanelMigrationRepo) List(ctx context.Context, limit, offset int) ([]models.CpanelMigration, int, error) {
	return r.list(ctx, "", uuid.Nil, limit, offset)
}

// ListByCreator scopes a listing to one operator. Reseller job listings go
// through here so one operator cannot read another's imports.
func (r *CpanelMigrationRepo) ListByCreator(ctx context.Context, userID uuid.UUID, limit, offset int) ([]models.CpanelMigration, int, error) {
	return r.list(ctx, "WHERE created_by = $3", userID, limit, offset)
}

func (r *CpanelMigrationRepo) list(ctx context.Context, where string, userID uuid.UUID, limit, offset int) ([]models.CpanelMigration, int, error) {
	if limit <= 0 {
		limit = 100
	}
	args := []any{limit, offset}
	countArgs := []any{}
	if userID != uuid.Nil {
		args = append(args, userID)
		countArgs = append(countArgs, userID)
	}

	countQuery := `SELECT COUNT(*) FROM cpanel_migrations`
	if where != "" {
		countQuery += ` WHERE created_by = $1`
	}
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count cpanel migrations: %w", err)
	}

	// #nosec G202 -- where is an internal fixed clause; creator IDs and pagination use bind parameters
	rows, err := r.db.QueryContext(ctx, `SELECT `+cpanelMigrationColumns+`
		  FROM cpanel_migrations `+where+`
		 ORDER BY created_at DESC
		 LIMIT $1 OFFSET $2`, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list cpanel migrations: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.CpanelMigration
	for rows.Next() {
		m, err := scanCpanelMigration(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list cpanel migrations: %w", err)
	}
	return out, total, nil
}

// ClaimNext takes one job for claimant and marks it running. It picks a
// pending job, or one whose lease has lapsed because the panel holding it
// died. FOR UPDATE SKIP LOCKED is what makes two panel replicas safe: a row
// another transaction is claiming is passed over rather than waited on.
//
// A finished job comes back while it still owes cleanup: a source login to
// revoke, or a staging slot the node has not released. The slot retry waits
// five minutes after the job's last write, so a node that stays down costs
// one claim per job every five minutes rather than one per tick.
//
// started_at is preserved on a reclaim, so a resumed job keeps the clock it
// began with rather than looking like a fresh one.
func (r *CpanelMigrationRepo) ClaimNext(ctx context.Context, claimant string, lease time.Duration) (*models.CpanelMigration, error) {
	if claimant == "" {
		return nil, errors.New("repo: claimant is required")
	}
	if lease <= 0 {
		return nil, errors.New("repo: lease must be positive")
	}
	row := r.db.QueryRowContext(ctx, `
		UPDATE cpanel_migrations SET
		    status = CASE WHEN status = 'pending' THEN 'running' ELSE status END,
		    claimed_by = $1,
		    claimed_at = NOW(),
		    started_at = COALESCE(started_at, NOW()),
		    updated_at = NOW()
		WHERE id = (
		    SELECT id FROM cpanel_migrations
		     WHERE ((status IN ('pending', 'running') AND phase != 'awaiting_review')
		        OR (status NOT IN ('pending', 'running') AND source_ftp_user != '' AND source_token_enc IS NOT NULL)
		        OR (status NOT IN ('pending', 'running') AND staging_id != '' AND updated_at < NOW() - interval '5 minutes'))
		       AND (claimed_at IS NULL OR claimed_at < NOW() - $2::interval)
		     ORDER BY updated_at, created_at, id
		     FOR UPDATE SKIP LOCKED
		     LIMIT 1
		)
		RETURNING `+cpanelMigrationColumns,
		claimant, intervalArg(lease))
	m, err := scanCpanelMigration(row)
	if errors.Is(err, ErrCpanelMigrationNotFound) {
		// No work, which is the common case on an idle panel.
		return nil, nil
	}
	return m, err
}

// intervalArg renders a lease for Postgres's interval parser. Seconds keep it
// unambiguous regardless of the server's IntervalStyle.
func intervalArg(d time.Duration) string {
	return fmt.Sprintf("%d seconds", int64(d.Seconds()))
}

// RefreshLease extends the caller's hold while a phase runs. It fails when the
// caller no longer holds the job or its claimed status changed. This permits
// finished-job cleanup while still stopping a running phase after cancellation.
func (r *CpanelMigrationRepo) RefreshLease(ctx context.Context, id uuid.UUID, claimant, claimedStatus string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations
		   SET claimed_at = NOW(), updated_at = NOW()
		 WHERE id = $1 AND claimed_by = $2 AND status = $3`, id, claimant, claimedStatus)
	if err != nil {
		return fmt.Errorf("refresh cpanel migration lease: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationLeaseLost)
}

// ReleaseLease lets the next tick advance without waiting for lease expiry.
// A canceled fetch keeps its lease until the phase stops, so cleanup cannot
// race a source login that the phase is still creating.
func (r *CpanelMigrationRepo) ReleaseLease(ctx context.Context, id uuid.UUID, claimant string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE cpanel_migrations SET claimed_by='', claimed_at=NULL, updated_at=NOW()
		WHERE id=$1 AND claimed_by=$2`, id, claimant)
	if err != nil {
		return fmt.Errorf("release cpanel migration lease: %w", err)
	}
	return nil
}

// UpdatePhase advances a job that is still going. The status guard is what
// makes an operator's cancel stick: a phase that was already running when the
// cancel landed would otherwise write its next phase onto a finished row and
// hand the job back to the runner.
func (r *CpanelMigrationRepo) UpdatePhase(ctx context.Context, id uuid.UUID, phase string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET phase = $2, updated_at = NOW()
		 WHERE id = $1 AND status IN ('pending', 'running')`, id, phase)
	if err != nil {
		return fmt.Errorf("update cpanel migration phase: %w", err)
	}
	return r.explainMissedWrite(ctx, res, id)
}

// ConfirmApply compares the phase inside the write. A delayed confirmation
// must not rewind a job that another request and the runner already advanced.
func (r *CpanelMigrationRepo) ConfirmApply(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET phase = 'applying', updated_at = NOW()
		 WHERE id = $1 AND status IN ('pending', 'running') AND phase = 'awaiting_review'`, id)
	if err != nil {
		return fmt.Errorf("confirm cpanel migration: %w", err)
	}
	err = requireOneRow(res, ErrCpanelMigrationNotAwaitingReview)
	if !errors.Is(err, ErrCpanelMigrationNotAwaitingReview) {
		return err
	}
	job, err := r.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if job.IsTerminal() {
		return ErrCpanelMigrationFinished
	}
	return ErrCpanelMigrationNotAwaitingReview
}

// MarkFailed, MarkSucceeded and MarkCanceled all set finished_at, because the
// table's check constraint refuses a terminal row without one. Source tokens
// survive only while a recorded FTP login still needs cleanup.
func (r *CpanelMigrationRepo) MarkFailed(ctx context.Context, id uuid.UUID, reason string) error {
	return r.finish(ctx, id, models.CpanelMigrationStatusFailed, reason)
}

func (r *CpanelMigrationRepo) MarkSucceeded(ctx context.Context, id uuid.UUID) error {
	return r.finish(ctx, id, models.CpanelMigrationStatusSuccess, "")
}

func (r *CpanelMigrationRepo) MarkCanceled(ctx context.Context, id uuid.UUID, reason string) error {
	return r.finish(ctx, id, models.CpanelMigrationStatusCanceled, reason)
}

// finish records a terminal status. The status guard makes the first terminal
// write win: a cancel and a phase failure can land together, and whichever
// arrives second must not overwrite the reason the operator sees.
func (r *CpanelMigrationRepo) finish(ctx context.Context, id uuid.UUID, status, reason string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET
		    status = $2,
		    error = $3,
		    source_token_enc = CASE WHEN source_ftp_user = '' THEN NULL ELSE source_token_enc END,
		    claimed_by = CASE WHEN source_ftp_user = '' THEN '' ELSE claimed_by END,
		    claimed_at = CASE WHEN source_ftp_user = '' THEN NULL ELSE claimed_at END,
		    finished_at = COALESCE(finished_at, NOW()),
		    updated_at = NOW()
		 WHERE id = $1 AND status IN ('pending', 'running')`, id, status, reason)
	if err != nil {
		return fmt.Errorf("finish cpanel migration: %w", err)
	}
	return r.explainMissedWrite(ctx, res, id)
}

// HasActiveForNode reports whether a pending or running import targets
// nodeID. Deleting the node would leave it nowhere to land; finished jobs
// keep the node's id as history and do not block.
func (r *CpanelMigrationRepo) HasActiveForNode(ctx context.Context, nodeID uuid.UUID) (bool, error) {
	var active bool
	if err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM cpanel_migrations
			 WHERE node_id = $1 AND status IN ('pending', 'running'))`, nodeID).Scan(&active); err != nil {
		return false, fmt.Errorf("check active cpanel migrations for node: %w", err)
	}
	return active, nil
}

// Delete removes a finished job only after cleanup. Checking the persisted
// slot also protects against a caller holding an older slot snapshot.
func (r *CpanelMigrationRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM cpanel_migrations
		 WHERE id = $1 AND status NOT IN ('pending', 'running')
		   AND staging_id = ''
		   AND (source_ftp_user = '' OR source_token_enc IS NULL)`, id)
	if err != nil {
		return fmt.Errorf("delete cpanel migration: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		if _, findErr := r.FindByID(ctx, id); findErr != nil {
			return findErr
		}
		return ErrCpanelMigrationRunning
	}
	return nil
}

// PruneUnrevealedCredentials clears credential blobs nobody came back for.
//
// The blob holds every password the import generated, so a job whose operator
// never opened the reveal would otherwise keep them recoverable for as long as
// the row exists. Nulling it after the window closes bounds that; the operator
// resets a password instead, which they can already do.
func (r *CpanelMigrationRepo) PruneUnrevealedCredentials(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET credentials_enc = NULL, updated_at = NOW()
		 WHERE credentials_enc IS NOT NULL
		   AND finished_at IS NOT NULL
		   AND finished_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune unrevealed cpanel migration credentials: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return n, nil
}

// explainMissedWrite tells a guarded update that changed nothing why: the row
// is gone, or it has already finished. Collapsing both into "not found" would
// have a runner report a cancelled job as a missing one.
func (r *CpanelMigrationRepo) explainMissedWrite(ctx context.Context, res sql.Result, id uuid.UUID) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n > 0 {
		return nil
	}
	if _, findErr := r.FindByID(ctx, id); findErr != nil {
		return findErr
	}
	return ErrCpanelMigrationFinished
}

// AttachSourceState records what preparing_source has done on the source, so
// a reclaimed job resumes rather than repeating it against a live account.
// ArchiveName is written separately by AttachArchiveName, because it only
// becomes known on a later poll and must not clear the rest when it does.
func (r *CpanelMigrationRepo) AttachSourceState(ctx context.Context, id uuid.UUID, state models.CpanelSourceState) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET
		    source_ftp_user = $2,
		    backup_pid = $3,
		    backup_baseline = $4,
		    updated_at = NOW()
		 WHERE id = $1 AND status IN ('pending', 'running')`, id, state.FTPUser, state.BackupPID, pq.Array(emptyIfNil(state.BackupBaseline)))
	if err != nil {
		return fmt.Errorf("attach cpanel migration source state: %w", err)
	}
	return r.explainMissedWrite(ctx, res, id)
}

// ClearSourceCredentials runs after a terminal job's login has been revoked.
// Keeping this separate from finish lets cancellation race a fetch safely.
func (r *CpanelMigrationRepo) ClearSourceCredentials(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `UPDATE cpanel_migrations SET source_token_enc=NULL,
		source_ftp_user='', updated_at=NOW() WHERE id=$1 AND status NOT IN ('pending', 'running')`, id)
	if err != nil {
		return fmt.Errorf("clear cpanel migration source credentials: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

// AttachArchiveName records the exact filename cPanel wrote, which staging
// hands to the node so it fetches this attempt's archive and not an earlier
// one.
func (r *CpanelMigrationRepo) AttachArchiveName(ctx context.Context, id uuid.UUID, name string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET archive_name = $2, updated_at = NOW() WHERE id = $1`, id, name)
	if err != nil {
		return fmt.Errorf("attach cpanel migration archive name: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

func (r *CpanelMigrationRepo) AttachPlan(ctx context.Context, id uuid.UUID, planJSON json.RawMessage) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET plan_json = $2, updated_at = NOW() WHERE id = $1`,
		id, []byte(planJSON))
	if err != nil {
		return fmt.Errorf("attach cpanel migration plan: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

func (r *CpanelMigrationRepo) AttachResult(ctx context.Context, id uuid.UUID, resultJSON json.RawMessage) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET result_json = $2, updated_at = NOW() WHERE id = $1`,
		id, []byte(resultJSON))
	if err != nil {
		return fmt.Errorf("attach cpanel migration result: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

func (r *CpanelMigrationRepo) AttachAccount(ctx context.Context, id, accountID, nodeID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET account_id = $2, node_id = $3, updated_at = NOW()
		 WHERE id = $1`, id, accountID, nodeID)
	if err != nil {
		return fmt.Errorf("attach cpanel migration account: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

func (r *CpanelMigrationRepo) AttachNode(ctx context.Context, id, nodeID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `UPDATE cpanel_migrations SET node_id=$2, updated_at=NOW()
		WHERE id=$1 AND status IN ('pending', 'running')`, id, nodeID)
	if err != nil {
		return fmt.Errorf("attach cpanel migration node: %w", err)
	}
	return r.explainMissedWrite(ctx, res, id)
}

func (r *CpanelMigrationRepo) AttachStaging(ctx context.Context, id uuid.UUID, stagingID string, archiveBytes int64) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET staging_id = $2, archive_bytes = $3, updated_at = NOW()
		 WHERE id = $1`, id, stagingID, archiveBytes)
	if err != nil {
		return fmt.Errorf("attach cpanel migration staging: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

// WithArchiveUpload holds the row across one upload request. It excludes other
// replicas and the runner, and reloads state so a delayed request cannot use an
// old slot or overwrite a job that has already left staging. The callback must
// only change the in-memory staging fields and phase; persistence happens in
// this transaction after the node acknowledges the range.
func (r *CpanelMigrationRepo) WithArchiveUpload(ctx context.Context, id uuid.UUID, upload func(*models.CpanelMigration) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin archive upload: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	job, err := scanCpanelMigration(tx.QueryRowContext(ctx,
		`SELECT `+cpanelMigrationColumns+` FROM cpanel_migrations WHERE id=$1 FOR UPDATE NOWAIT`, id))
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return ErrCpanelMigrationUploadBusy
	}
	if err != nil {
		return fmt.Errorf("lock archive upload: %w", err)
	}
	// A runner releases its claim only after it has stopped using the slot.
	if job.ClaimedBy != "" {
		return ErrCpanelMigrationUploadBusy
	}
	if err := upload(job); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cpanel_migrations SET staging_id=$2, archive_bytes=$3, phase=$4, updated_at=NOW() WHERE id=$1`,
		id, job.StagingID, job.ArchiveBytes, job.Phase); err != nil {
		return fmt.Errorf("record archive upload: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit archive upload: %w", err)
	}
	return nil
}

// ForgetStaging drops a slot id once the node no longer holds that slot. It
// matches on the id so a release cannot clear a slot other than the one the
// node answered for.
func (r *CpanelMigrationRepo) ForgetStaging(ctx context.Context, id uuid.UUID, stagingID string) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET staging_id = '', updated_at = NOW()
		 WHERE id = $1 AND staging_id = $2`, id, stagingID); err != nil {
		return fmt.Errorf("forget cpanel migration staging: %w", err)
	}
	return nil
}

// RewindStaging clears a lost slot and rewinds in one write. Separate writes
// can strand parsing or transferring with no slot when the second write fails.
func (r *CpanelMigrationRepo) RewindStaging(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET staging_id = '', archive_bytes = 0,
		    phase = 'staging', updated_at = NOW()
		 WHERE id = $1 AND status IN ('pending', 'running')`, id)
	if err != nil {
		return fmt.Errorf("rewind cpanel migration staging: %w", err)
	}
	return r.explainMissedWrite(ctx, res, id)
}

func (r *CpanelMigrationRepo) StoreCredentials(ctx context.Context, id uuid.UUID, blob []byte) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cpanel_migrations SET credentials_enc = $2, updated_at = NOW() WHERE id = $1`,
		id, blob)
	if err != nil {
		return fmt.Errorf("store cpanel migration credentials: %w", err)
	}
	return requireOneRow(res, ErrCpanelMigrationNotFound)
}

// PrepareCredentials is first-writer-wins: concurrent/reclaimed attempts must
// install the same passwords, even if they loaded the job before the first save.
func (r *CpanelMigrationRepo) PrepareCredentials(ctx context.Context, id uuid.UUID, blob []byte) ([]byte, error) {
	var sealed []byte
	err := r.db.QueryRowContext(ctx, `
		UPDATE cpanel_migrations SET credentials_enc = COALESCE(credentials_enc, $2), updated_at = NOW()
		 WHERE id = $1 AND credentials_revealed_at IS NULL AND status IN ('pending', 'running')
		 RETURNING credentials_enc`, id, blob).Scan(&sealed)
	if err != nil {
		return nil, fmt.Errorf("prepare cpanel migration credentials: %w", err)
	}
	return sealed, nil
}

// RevealCredentials hands the generated passwords over exactly once and nulls
// them in the same statement, so a second reader — or a replayed request —
// gets nothing. The read and the clear are one UPDATE precisely so two
// concurrent reveals cannot both succeed.
func (r *CpanelMigrationRepo) RevealCredentials(ctx context.Context, id uuid.UUID) ([]byte, error) {
	// The CTE is what makes this return the blob rather than the NULL it just
	// wrote: RETURNING sees the new row, so the old value has to be captured
	// before the UPDATE touches it.
	var blob []byte
	err := r.db.QueryRowContext(ctx, `
		WITH prev AS (
		    SELECT id, credentials_enc
		      FROM cpanel_migrations
		     WHERE id = $1 AND credentials_enc IS NOT NULL
		       AND (account_id IS NOT NULL OR status NOT IN ('pending', 'running'))
		     FOR UPDATE
		)
		UPDATE cpanel_migrations c SET
		    credentials_enc = NULL,
		    credentials_revealed_at = NOW(),
		    updated_at = NOW()
		  FROM prev
		 WHERE c.id = prev.id
		RETURNING prev.credentials_enc`, id).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		job, findErr := r.FindByID(ctx, id)
		if findErr != nil {
			return nil, findErr
		}
		// Provisioning may have completed since the guarded read. A blob
		// now ready to reveal still needs a retry, not a permanent "gone".
		if len(job.CredentialsEnc) != 0 || (!job.IsTerminal() && job.CredentialsRevealedAt == nil) {
			return nil, ErrCpanelMigrationCredentialsNotReady
		}
		return nil, ErrCpanelMigrationNoCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("reveal cpanel migration credentials: %w", err)
	}
	return blob, nil
}

// emptyIfNil keeps a nil slice out of a NOT NULL array column: pq encodes nil
// as NULL, and an attempt with no pre-existing archives -- a first migration of
// a fresh account, which is the common case -- has exactly that.
func emptyIfNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func requireOneRow(res sql.Result, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return notFound
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCpanelMigration(row rowScanner) (*models.CpanelMigration, error) {
	var (
		m          models.CpanelMigration
		accountID  uuid.NullUUID
		nodeID     uuid.NullUUID
		planID     uuid.NullUUID
		planJSON   []byte
		resultJSON []byte
		revealedAt sql.NullTime
		claimedAt  sql.NullTime
		startedAt  sql.NullTime
		finishedAt sql.NullTime
		baseline   pq.StringArray
	)
	err := row.Scan(
		&m.ID, &m.CreatedBy, &m.ResellerID, &m.SourceKind, &m.SourceHost, &m.SourcePort,
		&m.SourceUsername, &m.SourceTokenEnc, &m.InsecureSkipTLS, &accountID, &nodeID, &planID,
		&m.AutoApply, &m.StagingID, &m.ArchiveBytes, &planJSON, &resultJSON, &m.CredentialsEnc,
		&revealedAt, &m.Status, &m.Phase, &m.Error, &m.ClaimedBy, &claimedAt,
		&startedAt, &finishedAt, &m.CreatedAt, &m.UpdatedAt,
		&m.SourceState.FTPUser, &m.SourceState.BackupPID, &baseline, &m.SourceState.ArchiveName,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCpanelMigrationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan cpanel migration: %w", err)
	}
	if accountID.Valid {
		m.AccountID = &accountID.UUID
	}
	if nodeID.Valid {
		m.NodeID = &nodeID.UUID
	}
	if planID.Valid {
		m.PlanID = &planID.UUID
	}
	if len(baseline) > 0 {
		m.SourceState.BackupBaseline = []string(baseline)
	}
	if len(planJSON) > 0 {
		m.PlanJSON = json.RawMessage(planJSON)
	}
	if len(resultJSON) > 0 {
		m.ResultJSON = json.RawMessage(resultJSON)
	}
	if revealedAt.Valid {
		m.CredentialsRevealedAt = &revealedAt.Time
	}
	if claimedAt.Valid {
		m.ClaimedAt = &claimedAt.Time
	}
	if startedAt.Valid {
		m.StartedAt = &startedAt.Time
	}
	if finishedAt.Valid {
		m.FinishedAt = &finishedAt.Time
	}
	return &m, nil
}
