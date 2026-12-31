package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type AccountRepo struct {
	db DBTX
}

func NewAccountRepo(db DBTX) *AccountRepo {
	return &AccountRepo{db: db}
}

// BillingManaged checks who owns the limits while the caller holds the account lock.
func (r *AccountRepo) BillingManaged(ctx context.Context, a *models.Account) (bool, error) {
	if a.Kind != models.KindStatic {
		return false, nil
	}
	var managed bool
	err := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM service_accounts WHERE account_id=$1)", a.ID).Scan(&managed)
	return managed, err
}

const accountColumns = `id, user_id, reseller_id, plan_id, node_id, main_domain, home_dir, status, kind,
	billing_hold, suspension_reason, disk_used_mb, bandwidth_used_mb,
	cpu_pct_5min, concurrent_procs, error_count_5min,
	memory_used_mb, memory_limit_mb,
	override_disk_space_mb, override_bandwidth_mb,
	override_max_domains, override_max_subdomains,
	override_max_email_accounts, override_max_databases,
	override_redis_max_memory_mb,
	redis_used_mb,
	runtime_name, runtime_version, php_ini_overrides,
	spam_filter_mode, spam_subject_prefix,
	spam_allowlist, spam_blocklist, spam_score_threshold,
	db_cluster_id,
	created_at, updated_at`

func scanAccount(row interface {
	Scan(dest ...interface{}) error
}) (*models.Account, error) {
	a := &models.Account{}
	var phpOverrides []byte
	err := row.Scan(
		&a.ID, &a.UserID, &a.ResellerID, &a.PlanID, &a.NodeID, &a.MainDomain, &a.HomeDir, &a.Status, &a.Kind,
		&a.BillingHold, &a.SuspensionReason, &a.DiskUsedMB, &a.BandwidthUsedMB,
		&a.CPUPct5Min, &a.ConcurrentProcs, &a.ErrorCount5Min,
		&a.MemoryUsedMB, &a.MemoryLimitMB,
		&a.OverrideDiskSpaceMB, &a.OverrideBandwidthMB,
		&a.OverrideMaxDomains, &a.OverrideMaxSubdomains,
		&a.OverrideMaxEmailAccounts, &a.OverrideMaxDatabases,
		&a.OverrideRedisMaxMemoryMB,
		&a.RedisUsedMB,
		&a.RuntimeName, &a.RuntimeVersion, &phpOverrides,
		&a.SpamFilterMode, &a.SpamSubjectPrefix,
		(*pq.StringArray)(&a.SpamAllowlist), (*pq.StringArray)(&a.SpamBlocklist), &a.SpamScoreThreshold,
		&a.DbClusterID,
		&a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return a, err
	}
	if len(phpOverrides) > 0 {
		// Silent on malformed JSON — write path validates.
		_ = json.Unmarshal(phpOverrides, &a.PHPIniOverrides)
	}
	return a, nil
}

func (r *AccountRepo) List(ctx context.Context, limit, offset int) ([]models.Account, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE status != 'deleted'`,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE status != 'deleted'
		 ORDER BY created_at DESC LIMIT $1 OFFSET $2`, accountColumns),
		limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var accounts []models.Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, 0, err
		}
		accounts = append(accounts, *a)
	}
	return accounts, total, rows.Err()
}

func (r *AccountRepo) ListByReseller(ctx context.Context, resellerID uuid.UUID, limit, offset int) ([]models.Account, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE reseller_id=$1 AND status != 'deleted'`, resellerID,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE reseller_id=$1 AND status != 'deleted'
		 ORDER BY created_at DESC LIMIT $2 OFFSET $3`, accountColumns),
		resellerID, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var accounts []models.Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, 0, err
		}
		accounts = append(accounts, *a)
	}
	return accounts, total, rows.Err()
}

func (r *AccountRepo) ListByNode(ctx context.Context, nodeID uuid.UUID, limit, offset int) ([]models.Account, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE node_id=$1 AND status != 'deleted'`, nodeID,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE node_id=$1 AND status != 'deleted'
		 ORDER BY created_at DESC LIMIT $2 OFFSET $3`, accountColumns),
		nodeID, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var accounts []models.Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, 0, err
		}
		accounts = append(accounts, *a)
	}
	return accounts, total, rows.Err()
}

func (r *AccountRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Account, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE id = $1`, accountColumns), id,
	)
	a, err := scanAccount(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

// FindByIDForUpdate loads the account and holds a row lock on it until the
// caller's transaction ends. It serializes account edits and their
// predecessor snapshots, and plan-limited creates so that concurrent creates
// for one account count and insert one at a time. The repository must be
// bound to a transaction that commits before events fire. NO KEY UPDATE is
// enough for both and still lets other transactions insert rows that
// reference the account.
func (r *AccountRepo) FindByIDForUpdate(ctx context.Context, id uuid.UUID) (*models.Account, error) {
	return r.findByIDLocked(ctx, id, "FOR NO KEY UPDATE")
}

// FindByIDForShare loads the account and holds off its edits, plan changes
// and jobs until the caller's transaction ends, without excluding others that
// only need it unchanged.
func (r *AccountRepo) FindByIDForShare(ctx context.Context, id uuid.UUID) (*models.Account, error) {
	return r.findByIDLocked(ctx, id, "FOR SHARE")
}

func (r *AccountRepo) findByIDLocked(ctx context.Context, id uuid.UUID, lock string) (*models.Account, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE id = $1 %s`, accountColumns, lock), id,
	)
	a, err := scanAccount(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

func (r *AccountRepo) FindByUserID(ctx context.Context, userID uuid.UUID) (*models.Account, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM accounts WHERE user_id = $1`, accountColumns), userID,
	)
	a, err := scanAccount(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

// Create inserts an account. A caller that has already committed to the id
// sets it -- the cPanel import does, because a node's staging slot is labelled
// with the destination tenant id before the account exists and the node
// refuses to apply the archive to any other tenant. Everyone else leaves it
// zero and the database generates one. Read back the runtime so the
// account-created push carries exactly what the first insert stored.
func (r *AccountRepo) Create(ctx context.Context, a *models.Account) error {
	var id any
	if a.ID != uuid.Nil {
		id = a.ID
	}
	if a.Kind == "" {
		a.Kind = models.KindHosting
	}
	const insert = `INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, main_domain, home_dir, status, db_cluster_id, kind, runtime_name, runtime_version)
		VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, $9, $10, `
	const returning = `) RETURNING id, created_at, updated_at, runtime_name, runtime_version`
	query := insert + "DEFAULT, DEFAULT" + returning
	if a.Kind == models.KindStatic {
		query = insert + "'static', ''" + returning
	}
	return AccountPlacementError(r.db.QueryRowContext(ctx, query,
		id, a.UserID, a.ResellerID, a.PlanID, a.NodeID, a.MainDomain, a.HomeDir, a.Status, a.DbClusterID, a.Kind,
	).Scan(&a.ID, &a.CreatedAt, &a.UpdatedAt, &a.RuntimeName, &a.RuntimeVersion))
}

// AccountPlacementError handles a plan or node that changed after preflight.
func AccountPlacementError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "23514" {
		switch pg.Constraint {
		case "accounts_node_kind":
			return models.ErrNodeKindMismatch
		case "accounts_plan_kind":
			return models.ErrPlanKindMismatch
		}
	}
	return err
}

// Update writes the account's editable fields. A status change drops the
// suspension reason: whoever changes the status owns the new state, so a
// later suspension is never taken for the bandwidth enforcer's. A stale
// snapshot may preserve the current reason, but cannot restore a cleared one.
func (r *AccountRepo) Update(ctx context.Context, a *models.Account) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		// Lock the account before the namespace, as domain creation does.
		// Unrelated edits must still work for legacy main domains.
		var changed, moved bool
		if err := db.QueryRowContext(ctx, `SELECT main_domain IS DISTINCT FROM $2, node_id IS DISTINCT FROM $3
			FROM accounts WHERE id=$1 FOR NO KEY UPDATE`, a.ID, a.MainDomain, a.NodeID).Scan(&changed, &moved); err != nil {
			return fmt.Errorf("lock account for update: %w", err)
		}
		if changed && a.MainDomain != "" {
			if err := lockDomainNames(ctx, db); err != nil {
				return err
			}
			if err := NewDomainRepo(db).CheckMainDomain(ctx, a.ID, a.MainDomain); err != nil {
				return err
			}
		}
		if err := NewAccountRepo(db).updateLocked(ctx, a); err != nil || !moved {
			return err
		}
		return NewStaticRevisionsRepo(db).Reopen(ctx, a.ID)
	})
}

func (r *AccountRepo) updateLocked(ctx context.Context, a *models.Account) error {
	overrides, err := json.Marshal(orEmptyMap(a.PHPIniOverrides))
	if err != nil {
		return err
	}
	err = r.db.QueryRowContext(ctx,
		`UPDATE accounts SET plan_id=$2, node_id=$3, main_domain=$4, home_dir=$5, status=$6,
			suspension_reason=CASE WHEN status=$6 AND $19<>'' THEN suspension_reason ELSE '' END,
			override_disk_space_mb=$7, override_bandwidth_mb=$8,
			override_max_domains=$9, override_max_subdomains=$10,
			override_max_email_accounts=$11, override_max_databases=$12,
			override_redis_max_memory_mb=$13,
			runtime_name=$14, runtime_version=$15, php_ini_overrides=$16,
			spam_filter_mode=$17, spam_subject_prefix=$18,
			updated_at=NOW()
		 WHERE id=$1 RETURNING suspension_reason`,
		a.ID, a.PlanID, a.NodeID, a.MainDomain, a.HomeDir, a.Status,
		a.OverrideDiskSpaceMB, a.OverrideBandwidthMB,
		a.OverrideMaxDomains, a.OverrideMaxSubdomains,
		a.OverrideMaxEmailAccounts, a.OverrideMaxDatabases,
		a.OverrideRedisMaxMemoryMB,
		a.RuntimeName, a.RuntimeVersion, overrides,
		a.SpamFilterMode, a.SpamSubjectPrefix, a.SuspensionReason,
	).Scan(&a.SuspensionReason)
	return AccountPlacementError(err)
}

// SetDbCluster points an account's databases at a Patroni HA cluster (or
// clears the pointer when clusterID is nil, restoring node-local placement).
// It is the panel-pointer flip step of a db cluster migration; AccountRepo.Update
// deliberately does not touch db_cluster_id so routine account edits never move
// placement.
func (r *AccountRepo) SetDbCluster(ctx context.Context, accountID uuid.UUID, clusterID *uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET db_cluster_id=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		accountID, clusterID,
	)
	if err != nil {
		return fmt.Errorf("set account db cluster: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("set account db cluster: account %s not found", accountID)
	}
	return nil
}

// MoveSuspendedAccount points the account at nodeID and keeps it suspended,
// for the node migration that holds the account. It writes only those
// columns, so it cannot write back other fields from the caller's earlier
// read. The new node has to confirm the account's choice of static revisions.
func (r *AccountRepo) MoveSuspendedAccount(ctx context.Context, accountID, nodeID uuid.UUID) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		res, err := db.ExecContext(ctx,
			`UPDATE accounts SET node_id=$2, status='suspended', updated_at=NOW() WHERE id=$1`,
			accountID, nodeID,
		)
		if err != nil {
			return fmt.Errorf("move account %s to node %s: %w", accountID, nodeID, err)
		}
		if err := requireOneRow(res, sql.ErrNoRows); err != nil {
			return err
		}
		return NewStaticRevisionsRepo(db).Reopen(ctx, accountID)
	})
}

func (r *AccountRepo) UpdateSpamPolicy(ctx context.Context, accountID uuid.UUID, mode, subjectPrefix string, allowlist, blocklist []string, scoreThreshold float64) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts
		    SET spam_filter_mode=$2, spam_subject_prefix=$3,
		        spam_allowlist=$4, spam_blocklist=$5, spam_score_threshold=$6,
		        updated_at=NOW()
		  WHERE id=$1 AND status!='deleted'`,
		accountID, mode, subjectPrefix,
		pq.Array(allowlist), pq.Array(blocklist), scoreThreshold,
	)
	if err != nil {
		return fmt.Errorf("update account spam policy: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read account spam policy update count: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// UpdateRuntimeForAccounts returns the full updated rows so event payloads
// cannot be lost to a failed reload after commit. Callers validate runtime
// availability first and emit events only after the transaction commits.
func (r *AccountRepo) UpdateRuntimeForAccounts(ctx context.Context, ids []uuid.UUID, name, version string) ([]models.Account, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var updated []models.Account
	err := inTx(ctx, r.db, func(db DBTX) error {
		rows, err := db.QueryContext(ctx,
			`UPDATE accounts
			    SET runtime_name=$2, runtime_version=$3, updated_at=NOW()
			  WHERE id = ANY($1)
			    AND status != 'deleted'
			  RETURNING `+accountColumns,
			pq.Array(ids), name, version,
		)
		if err != nil {
			return fmt.Errorf("update account runtimes: %w", err)
		}
		defer rows.Close() //nolint:errcheck
		for rows.Next() {
			account, err := scanAccount(rows)
			if err != nil {
				return fmt.Errorf("scan updated account runtime: %w", err)
			}
			updated = append(updated, *account)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read updated account runtimes: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdatePHPIniOverrides writes only the override map (narrow path).
func (r *AccountRepo) UpdatePHPIniOverrides(ctx context.Context, accountID uuid.UUID, overrides map[string]string) error {
	payload, err := json.Marshal(orEmptyMap(overrides))
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE accounts SET php_ini_overrides=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		accountID, payload,
	)
	return err
}

func orEmptyMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// SoftDelete marks the account as deleted without removing the row,
// keeping a paper trail for audit. The record is filtered out of
// every "active" query (List / FindByID / etc. all check
// `status != 'deleted'` on the read side), so a soft-deleted
// account is invisible to operators but the row survives long
// enough to support post-mortem investigation.
//
// The actual cascade — agent deprovision + panel-side rows for
// domains / dbs / emails / etc. — happens in
// AccountService.TerminateAccount; this method is the database
// commit at the end of that flow.
func (r *AccountRepo) SoftDelete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET status='deleted', updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// HardDelete removes the account row outright. Every child table that
// references accounts.id has ON DELETE CASCADE (domains, email_accounts,
// email_forwarders, subdomains, databases, database_users, cron_jobs,
// domain_redirects, protected_directories, backups, app_connections,
// account_migrations, account_webhooks, ...) so this transaction
// wipes the tenant's panel-side state in one transaction. The agent's
// disk-side state is deprovisioned separately via EventTenantDeleted.
// The account's snapshots stay in their restic repositories, so they are
// queued in backup_pending_forgets in the same transaction for the
// retention sweep to forget.
//
// Returns sql.ErrNoRows when the row was not present so callers can
// treat "already deleted" as a no-op without inventing a sentinel.
func (r *AccountRepo) HardDelete(ctx context.Context, id uuid.UUID) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		// The DNS fleet lock comes before the account row lock; a caller
		// that locked the account already holds it.
		if err := LockDNSFleetActivation(ctx, db); err != nil {
			return err
		}
		// The cascade reaches the static sites, whose rows come before the
		// account's everywhere.
		if err := NewStaticSiteRepo(db).LockOfAccount(ctx, id); err != nil {
			return err
		}
		// Block new FK-backed catalog inserts before taking the cleanup
		// snapshot. Inserts already in flight must commit before this read.
		var lockedID uuid.UUID
		if err := db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR UPDATE`, id).Scan(&lockedID); err != nil {
			return fmt.Errorf("lock account for deletion: %w", err)
		}
		// The cascade below removes the account's zones.
		if err := RecordZoneDeletions(ctx, db, uuid.Nil, id, true); err != nil {
			return err
		}
		// Deleting the catalog rows here rather than by cascade returns
		// the snapshot id a backup finishing concurrently just wrote; one
		// finishing later finds no row and queues its snapshot itself.
		if _, err := db.ExecContext(ctx, `
			WITH gone AS (
				DELETE FROM backups WHERE tenant_id = $1
				RETURNING node_id, tenant_id, restic_snapshot_id
			)
			INSERT INTO backup_pending_forgets (node_id, tenant_id, snapshot_id)
			SELECT node_id, tenant_id, restic_snapshot_id FROM gone WHERE restic_snapshot_id <> ''
			ON CONFLICT (node_id, snapshot_id) DO NOTHING`, id); err != nil {
			return fmt.Errorf("queue backup snapshots of account %s: %w", id, err)
		}
		res, err := db.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (r *AccountRepo) CountAll(ctx context.Context) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE status != 'deleted'`,
	).Scan(&count)
	return count, err
}

// AccountHome places an account relative to the node reporting on it.
// Soft-deleted accounts are unknown: nothing an agent reports about
// them is applied.
func (r *AccountRepo) AccountHome(ctx context.Context, nodeID, accountID uuid.UUID) (models.ResourceHome, error) {
	var owner uuid.NullUUID
	err := r.db.QueryRowContext(ctx,
		`SELECT node_id FROM accounts WHERE id=$1 AND status!='deleted'`, accountID,
	).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ResourceUnknown, nil
	}
	if err != nil {
		return models.ResourceUnknown, err
	}
	return models.HomeFor(nodeID, owner), nil
}

// The usage writers below take the figures the agent on nodeID reports
// in its tenant_usage events. The agent is authoritative for its own
// tenants, so each write stamps the current snapshot rather than
// incrementing. nodeID is part of every WHERE clause: an account homed
// on another node, soft-deleted, or missing matches no row and the
// writer returns sql.ErrNoRows.

// UpdateDiskUsed rolls the account's disk_used_mb column forward.
func (r *AccountRepo) UpdateDiskUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET disk_used_mb=$3, updated_at=NOW()
		 WHERE id=$1 AND node_id=$2 AND status!='deleted'`,
		accountID, nodeID, mb,
	)
	if err != nil {
		return err
	}
	return requireOneRow(res, sql.ErrNoRows)
}

// UpdateRuntimeUsage rolls forward the per-tenant runtime metrics
// fed by the agent's CPU + error reporters. Pass a negative value (-1)
// for any field to leave it unchanged; this lets the CPU reporter
// (which doesn't know about errors) and the error reporter (which
// doesn't know CPU) update independently without overwriting each
// other's recent values with stale zeros.
func (r *AccountRepo) UpdateRuntimeUsage(ctx context.Context, nodeID, accountID uuid.UUID, cpuPct float64, procs int, errorCount int) error {
	res, err := r.db.ExecContext(ctx,
		// $3 is cast explicitly: without it Postgres infers the
		// parameter's type from "$3 < 0" against an integer literal,
		// pins it to integer, and lib/pq then sends a fractional CPU
		// reading as text for an integer column. The statement failed
		// with 22P02 and took concurrent_procs and error_count_5min
		// down with it, so no runtime usage was ever recorded.
		`UPDATE accounts
		 SET cpu_pct_5min = CASE WHEN $3::double precision < 0 THEN cpu_pct_5min ELSE $3::double precision END,
		     concurrent_procs = CASE WHEN $4::integer < 0 THEN concurrent_procs ELSE $4::integer END,
		     error_count_5min = CASE WHEN $5::integer < 0 THEN error_count_5min ELSE $5::integer END,
		     updated_at = NOW()
		 WHERE id = $1 AND node_id = $2 AND status != 'deleted'`,
		accountID, nodeID, cpuPct, procs, errorCount,
	)
	if err != nil {
		return err
	}
	return requireOneRow(res, sql.ErrNoRows)
}

// UpdateMemoryUsage writes the tenant's memory footprint. A negative
// value for either column leaves it untouched (mirrors
// UpdateRuntimeUsage) so a reporter that only knows one figure does
// not clobber the other with a stale zero.
func (r *AccountRepo) UpdateMemoryUsage(ctx context.Context, nodeID, accountID uuid.UUID, usedMB, limitMB int64) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts
		 SET memory_used_mb = CASE WHEN $3::bigint < 0 THEN memory_used_mb ELSE $3::bigint END,
		     memory_limit_mb = CASE WHEN $4::bigint < 0 THEN memory_limit_mb ELSE $4::bigint END,
		     updated_at = NOW()
		 WHERE id = $1 AND node_id = $2 AND status != 'deleted'`,
		accountID, nodeID, usedMB, limitMB,
	)
	if err != nil {
		return err
	}
	return requireOneRow(res, sql.ErrNoRows)
}

// UpdateRedisUsed rolls the account's redis_used_mb column forward.
func (r *AccountRepo) UpdateRedisUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET redis_used_mb=$3, updated_at=NOW()
		 WHERE id=$1 AND node_id=$2 AND status!='deleted'`,
		accountID, nodeID, mb,
	)
	if err != nil {
		return err
	}
	return requireOneRow(res, sql.ErrNoRows)
}

// UpdateBandwidthUsed rolls the account's bandwidth_used_mb column
// forward.
func (r *AccountRepo) UpdateBandwidthUsed(ctx context.Context, nodeID, accountID uuid.UUID, mb int64) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET bandwidth_used_mb=$3, updated_at=NOW()
		 WHERE id=$1 AND node_id=$2 AND status!='deleted'`,
		accountID, nodeID, mb,
	)
	if err != nil {
		return err
	}
	return requireOneRow(res, sql.ErrNoRows)
}

func (r *AccountRepo) TotalDiskUsed(ctx context.Context) (int64, error) {
	var total int64
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(disk_used_mb), 0) FROM accounts WHERE status != 'deleted'`,
	).Scan(&total)
	return total, err
}

func (r *AccountRepo) TotalBandwidthUsed(ctx context.Context) (int64, error) {
	var total int64
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(bandwidth_used_mb), 0) FROM accounts WHERE status != 'deleted'`,
	).Scan(&total)
	return total, err
}
