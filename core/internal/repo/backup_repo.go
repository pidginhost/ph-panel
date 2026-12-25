package repo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrBackupConfigNotFound = errors.New("backup config not found")
	ErrBackupNotFound       = errors.New("backup not found")
	// ErrBackupRepoHasSnapshots refuses a config save that would point a
	// node with tracked snapshots at another repository URL or passphrase:
	// restic could no longer open the snapshots the catalog lists.
	ErrBackupRepoHasSnapshots = errors.New("backup repository has snapshots; its URL and passphrase cannot change")
)

const (
	DefaultBackupRetentionDailyDays   = 7
	DefaultBackupRetentionWeeklyDays  = 28
	DefaultBackupRetentionMonthlyDays = 90
)

// BackupConfigRepo owns per-node backup_configs rows. S3 access /
// secret keys and the restic repo passphrase are stored as
// AES-256-GCM ciphertext using the panel master key (same envelope
// as csm_agent_secrets, providers.credentials_enc, etc.).
//
// Update semantics: empty plaintext on a credential field means
// "leave the existing ciphertext untouched". Explicit clears go
// through Disable, which sets enabled=false but keeps credentials
// so re-enabling doesn't require re-typing them.
type BackupConfigRepo struct {
	db      DBTX
	keyring *crypto.Keyring
}

func NewBackupConfigRepo(db DBTX, keyring *crypto.Keyring) *BackupConfigRepo {
	return &BackupConfigRepo{db: db, keyring: keyring}
}

// WithDB binds config reads and writes to the caller's transaction.
func (r *BackupConfigRepo) WithDB(db DBTX) *BackupConfigRepo {
	return NewBackupConfigRepo(db, r.keyring)
}

// GetLocked holds settings stable during a transactional snapshot handoff.
func (r *BackupConfigRepo) GetLocked(ctx context.Context, nodeID uuid.UUID) (*models.BackupConfig, error) {
	var id uuid.UUID
	if err := r.db.QueryRowContext(ctx, `SELECT node_id FROM backup_configs WHERE node_id = $1 FOR SHARE NOWAIT`, nodeID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBackupConfigNotFound
		}
		return nil, fmt.Errorf("lock backup config: %w", err)
	}
	return r.Get(ctx, nodeID)
}

func (r *BackupConfigRepo) Get(ctx context.Context, nodeID uuid.UUID) (*models.BackupConfig, error) {
	if nodeID == uuid.Nil {
		return nil, ErrBackupConfigNotFound
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT node_id, enabled, s3_endpoint, s3_bucket, s3_region, repo_url,
		       s3_access_key_enc, s3_secret_key_enc, repo_passphrase_enc,
		       retention_daily_days, retention_weekly_days, retention_monthly_days,
		       created_at, updated_at
		  FROM backup_configs
		 WHERE node_id = $1`, nodeID)
	var (
		c                                         models.BackupConfig
		accessKeyEnc, secretKeyEnc, passphraseEnc []byte
	)
	if err := row.Scan(&c.NodeID, &c.Enabled, &c.S3Endpoint, &c.S3Bucket, &c.S3Region, &c.RepoURL,
		&accessKeyEnc, &secretKeyEnc, &passphraseEnc,
		&c.RetentionDailyDays, &c.RetentionWeeklyDays, &c.RetentionMonthlyDays,
		&c.CreatedAt, &c.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBackupConfigNotFound
		}
		return nil, fmt.Errorf("get backup config: %w", err)
	}
	if len(accessKeyEnc) > 0 {
		v, err := r.decrypt("s3_access_key", accessKeyEnc)
		if err != nil {
			return nil, err
		}
		c.S3AccessKey = v
	}
	if len(secretKeyEnc) > 0 {
		v, err := r.decrypt("s3_secret_key", secretKeyEnc)
		if err != nil {
			return nil, err
		}
		c.S3SecretKey = v
	}
	if len(passphraseEnc) > 0 {
		v, err := r.decrypt("repo_passphrase", passphraseEnc)
		if err != nil {
			return nil, err
		}
		c.RepoPassphrase = v
	}
	normaliseBackupConfigRetention(&c)
	return &c, nil
}

// Upsert writes node config, encrypting any credential fields that
// carry a non-empty plaintext. Empty credential plaintext preserves
// the prior ciphertext (read-modify-write). Generates a fresh repo
// passphrase on first insert if the caller leaves RepoPassphrase empty.
// The read and write share one transaction holding the row lock, and a change to
// the repository URL or passphrase is refused with
// ErrBackupRepoHasSnapshots while the node has snapshots or a backup
// in flight.
func (r *BackupConfigRepo) Upsert(ctx context.Context, c *models.BackupConfig) error {
	if c == nil {
		return errors.New("repo: nil BackupConfig")
	}
	if c.NodeID == uuid.Nil {
		return errors.New("repo: BackupConfig.NodeID is required")
	}
	normaliseBackupConfigRetention(c)

	return inTx(ctx, r.db, func(db DBTX) error {
		return r.WithDB(db).upsertLocked(ctx, c)
	})
}

func (r *BackupConfigRepo) upsertLocked(ctx context.Context, c *models.BackupConfig) error {
	// A row lock cannot serialize first saves until the row exists. This
	// insert waits for a competing creator before we read its credentials.
	res, err := r.db.ExecContext(ctx, `INSERT INTO backup_configs (node_id) VALUES ($1)
		ON CONFLICT (node_id) DO NOTHING`, c.NodeID)
	if err != nil {
		return fmt.Errorf("create backup config: %w", err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check backup config creation: %w", err)
	}
	var locked uuid.UUID
	err = r.db.QueryRowContext(ctx, `SELECT node_id FROM backup_configs WHERE node_id = $1 FOR UPDATE`, c.NodeID).Scan(&locked)
	if err != nil {
		return fmt.Errorf("lock backup config: %w", err)
	}
	var prev *models.BackupConfig
	if inserted == 0 {
		prev, err = r.Get(ctx, c.NodeID)
		if err != nil {
			return err
		}
	}
	if prev != nil && (c.RepoURL != prev.RepoURL || (c.RepoPassphrase != "" && c.RepoPassphrase != prev.RepoPassphrase)) {
		var tracked bool
		// A pending or running backup writes with the current passphrase
		// too, so it counts as a snapshot already.
		if err := r.db.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM backups WHERE node_id = $1
			                  AND (restic_snapshot_id <> '' OR status IN ('pending', 'running')))
			    OR EXISTS (SELECT 1 FROM backup_pending_forgets WHERE node_id = $1)`, c.NodeID).Scan(&tracked); err != nil {
			return fmt.Errorf("check backup snapshots: %w", err)
		}
		if tracked {
			return ErrBackupRepoHasSnapshots
		}
	}

	accessEnc, err := r.encryptOrCarry("s3_access_key", c.S3AccessKey, prev, func(p *models.BackupConfig) string { return p.S3AccessKey })
	if err != nil {
		return err
	}
	secretEnc, err := r.encryptOrCarry("s3_secret_key", c.S3SecretKey, prev, func(p *models.BackupConfig) string { return p.S3SecretKey })
	if err != nil {
		return err
	}
	if c.RepoPassphrase == "" && prev == nil {
		gen, err := generateRepoPassphrase()
		if err != nil {
			return err
		}
		c.RepoPassphrase = gen
	}
	passphraseEnc, err := r.encryptOrCarry("repo_passphrase", c.RepoPassphrase, prev, func(p *models.BackupConfig) string { return p.RepoPassphrase })
	if err != nil {
		return err
	}

	err = r.db.QueryRowContext(ctx, `
		UPDATE backup_configs SET
		    enabled             = $2,
		    s3_endpoint         = $3,
		    s3_bucket           = $4,
		    s3_region           = $5,
		    repo_url            = $6,
		    s3_access_key_enc   = $7,
		    s3_secret_key_enc   = $8,
		    repo_passphrase_enc = $9,
		    retention_daily_days = $10,
		    retention_weekly_days = $11,
		    retention_monthly_days = $12,
		    updated_at          = NOW()
		WHERE node_id = $1
		RETURNING created_at, updated_at`,
		c.NodeID, c.Enabled, c.S3Endpoint, c.S3Bucket, c.S3Region, c.RepoURL,
		accessEnc, secretEnc, passphraseEnc,
		c.RetentionDailyDays, c.RetentionWeeklyDays, c.RetentionMonthlyDays,
	).Scan(&c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert backup config: %w", err)
	}
	return nil
}

// Disable flips enabled=false without touching credentials, so a
// re-enable later doesn't force the operator to re-type S3 keys.
func (r *BackupConfigRepo) Disable(ctx context.Context, nodeID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE backup_configs SET enabled = FALSE, updated_at = NOW() WHERE node_id = $1`, nodeID)
	if err != nil {
		return fmt.Errorf("disable backup config: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrBackupConfigNotFound
	}
	return nil
}

func (r *BackupConfigRepo) encryptOrCarry(field, plaintext string, prev *models.BackupConfig, prevField func(*models.BackupConfig) string) ([]byte, error) {
	if plaintext == "" {
		if prev == nil || prevField(prev) == "" {
			return nil, nil
		}
		// Re-encrypt the previous plaintext so the row carries
		// fresh nonce bytes (cheap, GCM nonce is 12 bytes; preserves
		// the property that every UPDATE rotates nonces even if the
		// caller didn't supply a new value).
		return r.keyring.Encrypt([]byte(prevField(prev)))
	}
	enc, err := r.keyring.Encrypt([]byte(plaintext))
	if err != nil {
		return nil, fmt.Errorf("encrypt backup %s: %w", field, err)
	}
	return enc, nil
}

func (r *BackupConfigRepo) decrypt(field string, enc []byte) (string, error) {
	plain, err := r.keyring.Decrypt(enc)
	if err != nil {
		return "", fmt.Errorf("decrypt backup %s: %w", field, err)
	}
	return string(plain), nil
}

func generateRepoPassphrase() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate repo passphrase: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func normaliseBackupConfigRetention(c *models.BackupConfig) {
	if c.RetentionDailyDays <= 0 {
		c.RetentionDailyDays = DefaultBackupRetentionDailyDays
	}
	if c.RetentionWeeklyDays <= 0 {
		c.RetentionWeeklyDays = DefaultBackupRetentionWeeklyDays
	}
	if c.RetentionMonthlyDays <= 0 {
		c.RetentionMonthlyDays = DefaultBackupRetentionMonthlyDays
	}
}

// BackupRepo is the catalog of restic snapshots the panel knows
// about. The agent reports a snapshot id back at the end of every
// successful BackupTenant; the retention sweep walks this table to
// pick which ids to ForgetBackup.
type BackupRepo struct {
	db DBTX
}

func NewBackupRepo(db DBTX) *BackupRepo {
	return &BackupRepo{db: db}
}

func (r *BackupRepo) List(ctx context.Context, limit int) ([]*models.Backup, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, node_id, restic_snapshot_id, bytes, sha256,
		       retention_class, status, error, taken_at, finished_at
		  FROM backups
		 ORDER BY taken_at DESC
		 LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list backups: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	return scanBackups(rows)
}

func (r *BackupRepo) Insert(ctx context.Context, b *models.Backup) error {
	if b == nil {
		return errors.New("repo: nil Backup")
	}
	if b.TenantID == uuid.Nil || b.NodeID == uuid.Nil {
		return errors.New("repo: Backup.TenantID and NodeID are required")
	}
	if b.RetentionClass == "" {
		b.RetentionClass = models.BackupRetentionDaily
	}
	if b.Status == "" {
		b.Status = models.BackupStatusPending
	}
	if b.TakenAt.IsZero() {
		b.TakenAt = time.Now().UTC()
	}
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO backups
		    (tenant_id, node_id, restic_snapshot_id, bytes, sha256,
		     retention_class, status, error, taken_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id`,
		b.TenantID, b.NodeID, b.ResticSnapshotID, b.Bytes, b.SHA256,
		b.RetentionClass, b.Status, b.Error, b.TakenAt, b.FinishedAt,
	).Scan(&b.ID)
	if err != nil {
		return fmt.Errorf("insert backup: %w", err)
	}
	return nil
}

// FindRunning returns the tenant's newest backup that runs with a heartbeat at
// or after liveAfter, or nil.
func (r *BackupRepo) FindRunning(ctx context.Context, tenantID uuid.UUID, liveAfter time.Time) (*models.Backup, error) {
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx, `
		SELECT id FROM backups
		 WHERE tenant_id = $1 AND status IN ('pending', 'running') AND heartbeat_at >= $2
		 ORDER BY taken_at DESC LIMIT 1`, tenantID, liveAfter).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find running backup: %w", err)
	}
	return r.FindByID(ctx, id)
}

// InsertUnlessRunning inserts b, or returns the tenant's running backup as
// FindRunning does. Callers that come at the same time wait for each other.
func (r *BackupRepo) InsertUnlessRunning(ctx context.Context, b *models.Backup, liveAfter time.Time) (running *models.Backup, err error) {
	err = inTx(ctx, r.db, func(tx DBTX) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
			"tenant_backup:"+b.TenantID.String()); err != nil {
			return fmt.Errorf("lock tenant backups: %w", err)
		}
		locked := NewBackupRepo(tx)
		if running, err = locked.FindRunning(ctx, b.TenantID, liveAfter); err != nil || running != nil {
			return err
		}
		return locked.Insert(ctx, b)
	})
	return running, err
}

func (r *BackupRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Backup, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, node_id, restic_snapshot_id, bytes, sha256,
		       retention_class, status, error, taken_at, finished_at
		  FROM backups
		 WHERE id = $1`, id)
	var b models.Backup
	if err := row.Scan(&b.ID, &b.TenantID, &b.NodeID, &b.ResticSnapshotID, &b.Bytes, &b.SHA256,
		&b.RetentionClass, &b.Status, &b.Error, &b.TakenAt, &b.FinishedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrBackupNotFound
		}
		return nil, fmt.Errorf("find backup: %w", err)
	}
	return &b, nil
}

// MarkResult finalises a previously-pending row. Used by the agent
// callback path: panel inserted a pending row at run start, agent
// reports back with the snapshot id + bytes + sha256 (or an error
// string).
func (r *BackupRepo) MarkResult(ctx context.Context, id uuid.UUID, status, snapshotID, sha256, errMsg string, bytes int64) error {
	if status == models.BackupStatusSuccess && snapshotID == "" {
		return errors.New("repo: successful backup requires restic snapshot id")
	}
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		UPDATE backups
		   SET status = $2,
		       restic_snapshot_id = COALESCE(NULLIF($3, ''), restic_snapshot_id),
		       sha256 = COALESCE(NULLIF($4, ''), sha256),
		       bytes = CASE WHEN $5::bigint > 0 THEN $5 ELSE bytes END,
		       error = $6,
		       finished_at = $7
		 WHERE id = $1`,
		id, status, snapshotID, sha256, bytes, errMsg, now,
	)
	if err != nil {
		return fmt.Errorf("mark backup result: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrBackupNotFound
	}
	return nil
}

func (r *BackupRepo) ListByTenant(ctx context.Context, tenantID uuid.UUID, limit int) ([]*models.Backup, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, node_id, restic_snapshot_id, bytes, sha256,
		       retention_class, status, error, taken_at, finished_at
		  FROM backups
		 WHERE tenant_id = $1
		 ORDER BY taken_at DESC
		 LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list tenant backups: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	return scanBackups(rows)
}

func (r *BackupRepo) ListByNode(ctx context.Context, nodeID uuid.UUID, limit int) ([]*models.Backup, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, node_id, restic_snapshot_id, bytes, sha256,
		       retention_class, status, error, taken_at, finished_at
		  FROM backups
		 WHERE node_id = $1
		 ORDER BY taken_at DESC
		 LIMIT $2`, nodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("list node backups: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	return scanBackups(rows)
}

// Heartbeat records that the run owning a pending or running row is still
// alive. ErrJobNotRunning means the row has finished or a sweep failed it, so
// the caller no longer owns it.
func (r *BackupRepo) Heartbeat(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backups
		   SET heartbeat_at = NOW()
		 WHERE id = $1
		   AND status IN ('pending', 'running')`, id)
	if err != nil {
		return fmt.Errorf("backup heartbeat: %w", err)
	}
	return jobRowTouched(res)
}

// FailStaleRunning fails pending and running rows whose heartbeat is older
// than staleBefore. The run that owned such a row died with its panel
// process; left alone the row would suppress the tenant's next scheduled
// backup.
func (r *BackupRepo) FailStaleRunning(ctx context.Context, staleBefore time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backups
		   SET status = 'failed', error = $2, finished_at = NOW()
		 WHERE status IN ('pending', 'running')
		   AND heartbeat_at < $1`, staleBefore, StaleJobError)
	if err != nil {
		return 0, fmt.Errorf("fail stale backups: %w", err)
	}
	return res.RowsAffected()
}

// HasRecentSnapshot reports whether a tenant already has an in-flight
// or successful snapshot for the retention class at or after since.
// Failed rows are intentionally ignored so a transient agent/S3
// failure can be retried later the same day. A pending or running row
// counts only while its heartbeat is at or after liveAfter: one whose
// run died is not in flight and must not block the retry.
func (r *BackupRepo) HasRecentSnapshot(ctx context.Context, tenantID uuid.UUID, retentionClass string, since, liveAfter time.Time) (bool, error) {
	if retentionClass == "" {
		retentionClass = models.BackupRetentionDaily
	}
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			  FROM backups
			 WHERE tenant_id = $1
			   AND retention_class = $2
			   AND taken_at >= $3
			   AND (status = 'success'
			        OR (status IN ('pending', 'running') AND heartbeat_at >= $4))
		)`,
		tenantID, retentionClass, since, liveAfter,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check recent backup: %w", err)
	}
	return exists, nil
}

// ListExpired returns backups whose taken_at is older than the
// per-class retention cutoff, except each tenant's keepNewest newest
// successful snapshots (0 keeps none). Returns rows in oldest-first
// order so a partial sweep prunes the stalest snapshots first.
func (r *BackupRepo) ListExpired(ctx context.Context, dailyCutoff, weeklyCutoff, monthlyCutoff time.Time, keepNewest int) ([]*models.Backup, error) {
	return r.listExpired(ctx, nil, dailyCutoff, weeklyCutoff, monthlyCutoff, keepNewest)
}

// ListExpiredForNode is the node-scoped form of ListExpired. It lets
// the scheduler apply the retention policy from the node's backup
// config without accidentally pruning snapshots from other nodes.
func (r *BackupRepo) ListExpiredForNode(ctx context.Context, nodeID uuid.UUID, dailyCutoff, weeklyCutoff, monthlyCutoff time.Time, keepNewest int) ([]*models.Backup, error) {
	return r.listExpired(ctx, &nodeID, dailyCutoff, weeklyCutoff, monthlyCutoff, keepNewest)
}

// listExpired ranks a tenant's snapshots across every node, so a tenant that
// moved keeps its newest ones wherever they are. Age alone would leave a
// tenant whose backups stopped or kept failing with none at all. A deleted
// tenant is no longer backed up, so its snapshots expire by age only.
func (r *BackupRepo) listExpired(ctx context.Context, nodeID *uuid.UUID, dailyCutoff, weeklyCutoff, monthlyCutoff time.Time, keepNewest int) ([]*models.Backup, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT b.id, b.tenant_id, b.node_id, b.restic_snapshot_id, b.bytes, b.sha256,
		       b.retention_class, b.status, b.error, b.taken_at, b.finished_at
		  FROM (SELECT *, row_number() OVER (PARTITION BY tenant_id ORDER BY taken_at DESC, id DESC) AS newest
		          FROM backups
		         WHERE status = 'success'
		           AND restic_snapshot_id <> '') b
		  JOIN accounts a ON a.id = b.tenant_id
		 WHERE ($4::uuid IS NULL OR b.node_id = $4)
		   AND (b.newest > $5 OR a.status = 'deleted')
		   AND (b.retain_until IS NULL OR b.retain_until < NOW())
		   AND ((b.retention_class = 'daily'   AND b.taken_at < $1)
		     OR (b.retention_class = 'weekly'  AND b.taken_at < $2)
		     OR (b.retention_class = 'monthly' AND b.taken_at < $3))
		 ORDER BY b.taken_at ASC`,
		dailyCutoff, weeklyCutoff, monthlyCutoff, nodeID, keepNewest)
	if err != nil {
		return nil, fmt.Errorf("list expired backups: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	return scanBackups(rows)
}

// sameRepositoryNodes selects node $1 and every node whose backup config
// names the same repository. Local repositories with the same path on
// separate hosts match too, which only errs towards treating them as one.
const sameRepositoryNodes = `
	SELECT $1::uuid AS node_id
	UNION
	SELECT peer.node_id
	  FROM backup_configs own
	  JOIN backup_configs peer
	    ON peer.repo_url = own.repo_url
	 WHERE own.node_id = $1`

// RepositoryInUse reports whether a backup, a full restore, or an account
// migration is running against the repository of nodeID's backup config.
// Forget prunes under an exclusive repository lock, which fails such a job
// or removes the snapshot a restore is reading. Rows whose heartbeat is
// older than liveAfter belong to a dead run and do not count.
func (r *BackupRepo) RepositoryInUse(ctx context.Context, nodeID uuid.UUID, liveAfter time.Time) (bool, error) {
	var busy bool
	err := r.db.QueryRowContext(ctx, `
		WITH repo_nodes AS (`+sameRepositoryNodes+`)
		SELECT EXISTS (
			SELECT 1 FROM backups
			 WHERE node_id IN (SELECT node_id FROM repo_nodes)
			   AND status IN ('pending', 'running')
			   AND heartbeat_at >= $2
		) OR EXISTS (
			SELECT 1
			  FROM backup_restores br
			  JOIN accounts a ON a.id = br.tenant_id
			  LEFT JOIN backups b ON b.id = br.backup_id
			 WHERE br.status = 'running'
			   AND br.heartbeat_at >= $2
			   AND (a.node_id IN (SELECT node_id FROM repo_nodes)
			        OR b.node_id IN (SELECT node_id FROM repo_nodes))
		) OR EXISTS (
			SELECT 1 FROM account_migrations
			 WHERE status = 'running'
			   AND heartbeat_at >= $2
			   AND (source_node_id IN (SELECT node_id FROM repo_nodes)
			        OR dest_node_id IN (SELECT node_id FROM repo_nodes))
		)`, nodeID, liveAfter).Scan(&busy)
	if err != nil {
		return false, fmt.Errorf("check backup repository use: %w", err)
	}
	return busy, nil
}

// QueueForget records a snapshot that is still in nodeID's repository
// although its catalog row is gone. Queueing the same snapshot twice is a
// no-op.
func (r *BackupRepo) QueueForget(ctx context.Context, nodeID, tenantID uuid.UUID, snapshotID string) error {
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO backup_pending_forgets (node_id, tenant_id, snapshot_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id, snapshot_id) DO NOTHING`, nodeID, tenantID, snapshotID); err != nil {
		return fmt.Errorf("queue backup forget: %w", err)
	}
	return nil
}

// ListPendingForgets pages queued forgets by creation time, oldest first.
// A cursor advances past failed or busy rows without starving later work.
func (r *BackupRepo) ListPendingForgets(ctx context.Context, limit int, after *models.PendingBackupForget) ([]*models.PendingBackupForget, error) {
	var afterTime *time.Time
	var afterID uuid.UUID
	if after != nil {
		afterTime, afterID = &after.CreatedAt, after.ID
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, node_id, snapshot_id, tenant_id, attempts, last_error, created_at
		  FROM backup_pending_forgets
		 WHERE ($2::timestamptz IS NULL OR (created_at, id) > ($2, $3::uuid))
		 ORDER BY created_at, id
		 LIMIT $1`, limit, afterTime, afterID)
	if err != nil {
		return nil, fmt.Errorf("list pending backup forgets: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []*models.PendingBackupForget
	for rows.Next() {
		var p models.PendingBackupForget
		if err := rows.Scan(&p.ID, &p.NodeID, &p.SnapshotID, &p.TenantID, &p.Attempts, &p.LastError, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan pending backup forget: %w", err)
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// RecordPendingForgetFailure keeps a queued forget for the next sweep and
// records why this attempt failed.
func (r *BackupRepo) RecordPendingForgetFailure(ctx context.Context, id uuid.UUID, errMsg string) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE backup_pending_forgets
		   SET attempts = attempts + 1, last_error = $2, updated_at = NOW()
		 WHERE id = $1`, id, errMsg); err != nil {
		return fmt.Errorf("record pending backup forget failure: %w", err)
	}
	return nil
}

// DeletePendingForget drops a queued forget once its snapshot is gone.
func (r *BackupRepo) DeletePendingForget(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM backup_pending_forgets WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete pending backup forget: %w", err)
	}
	return nil
}

// MoveNodeSnapshots hands every catalog row and queued forget of from to
// to, a node that shares from's repository, so they outlive from.
func (r *BackupRepo) MoveNodeSnapshots(ctx context.Context, from, to uuid.UUID) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		if _, err := db.ExecContext(ctx, `UPDATE backups SET node_id = $2 WHERE node_id = $1`, from, to); err != nil {
			return fmt.Errorf("move backup catalog rows: %w", err)
		}
		if _, err := db.ExecContext(ctx, `
			WITH moved AS (
				DELETE FROM backup_pending_forgets WHERE node_id = $1 RETURNING *
			)
			INSERT INTO backup_pending_forgets (id, node_id, snapshot_id, tenant_id, attempts, last_error, created_at)
			SELECT id, $2, snapshot_id, tenant_id, attempts, last_error, created_at FROM moved
			ON CONFLICT (node_id, snapshot_id) DO NOTHING`, from, to); err != nil {
			return fmt.Errorf("move pending backup forgets: %w", err)
		}
		return nil
	})
}

// PreserveNodeRetention prevents a handoff to a shorter peer policy from
// expiring snapshots early, including snapshots handed off more than once.
func (r *BackupRepo) PreserveNodeRetention(ctx context.Context, nodeID uuid.UUID, daily, weekly, monthly int) error {
	_, err := r.db.ExecContext(ctx, `UPDATE backups SET retain_until = GREATEST(retain_until,
		taken_at + make_interval(days => CASE retention_class
			WHEN 'daily' THEN $2::integer WHEN 'weekly' THEN $3::integer ELSE $4::integer END))
		WHERE node_id = $1 AND restic_snapshot_id <> ''`, nodeID, daily, weekly, monthly)
	if err != nil {
		return fmt.Errorf("preserve backup retention: %w", err)
	}
	return nil
}

// CountNodeSnapshots counts the snapshots nodeID's repository holds that the
// panel still tracks: catalog rows with a snapshot and queued forgets.
func (r *BackupRepo) CountNodeSnapshots(ctx context.Context, nodeID uuid.UUID) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM backups WHERE node_id = $1 AND restic_snapshot_id <> '')
		     + (SELECT COUNT(*) FROM backup_pending_forgets WHERE node_id = $1)`, nodeID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count node backup snapshots: %w", err)
	}
	return n, nil
}

func (r *BackupRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM backups WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete backup: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrBackupNotFound
	}
	return nil
}

func scanBackups(rows *sql.Rows) ([]*models.Backup, error) {
	var out []*models.Backup
	for rows.Next() {
		var b models.Backup
		if err := rows.Scan(&b.ID, &b.TenantID, &b.NodeID, &b.ResticSnapshotID, &b.Bytes, &b.SHA256,
			&b.RetentionClass, &b.Status, &b.Error, &b.TakenAt, &b.FinishedAt); err != nil {
			return nil, fmt.Errorf("scan backup: %w", err)
		}
		out = append(out, &b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
