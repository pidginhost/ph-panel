package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type PlanRepo struct {
	db DBTX
}

func NewPlanRepo(db DBTX) *PlanRepo {
	return &PlanRepo{db: db}
}

func scanPlan(row interface {
	Scan(dest ...interface{}) error
}) (*models.Plan, error) {
	p := &models.Plan{}
	// description is nullable; scan through a NullString so a plan with a
	// NULL description does not fail the whole scan (it surfaces as "").
	var description sql.NullString
	err := row.Scan(
		&p.ID, &p.Name, &description, &p.Kind,
		&p.DiskSpaceMB, &p.BandwidthMB, &p.MemoryMB, &p.CPUCores,
		&p.MaxDomains, &p.MaxSubdomains, &p.MaxParkedDomains,
		&p.MaxEmailAccounts, &p.MaxEmailForwarders, &p.MaxEmailLists, &p.EmailQuotaMB,
		&p.OutboundMailPerHour, &p.RedisMaxMemoryMB,
		&p.MaxDatabases, &p.MaxDatabaseUsers,
		&p.AppsEnabled, &p.IsDefault,
		&p.CPULimit, &p.PmemMB, &p.VmemMB,
		&p.MaxEntryProcs, &p.Nproc, &p.IOLimit, &p.IOPSLimit,
		&p.InodesSoft, &p.InodesHard, &p.MysqlCPULimit, &p.MysqlIOLimit,
		&p.DedicatedIP, &p.CreatedBy,
		&p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	p.Description = description.String
	return p, nil
}

const planColumns = `id, name, description, kind,
	disk_space_mb, bandwidth_mb, memory_mb, cpu_cores,
	max_domains, max_subdomains, max_parked_domains,
	max_email_accounts, max_email_forwarders, max_email_lists, email_quota_mb,
	outbound_mail_per_hour, redis_max_memory_mb,
	max_databases, max_database_users,
	apps_enabled, is_default,
	cpu_limit, pmem_mb, vmem_mb,
	max_entry_procs, nproc, io_limit, iops_limit,
	inodes_soft, inodes_hard, mysql_cpu_limit, mysql_io_limit,
	dedicated_ip, created_by,
	created_at, updated_at`

func (r *PlanRepo) List(ctx context.Context, limit, offset int) ([]models.Plan, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plans`).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM plans ORDER BY created_at DESC LIMIT $1 OFFSET $2`, planColumns),
		limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var plans []models.Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, 0, err
		}
		plans = append(plans, *p)
	}
	return plans, total, rows.Err()
}

// ListByCreator returns plans created by a specific user.
func (r *PlanRepo) ListByCreator(ctx context.Context, creatorID uuid.UUID, limit, offset int) ([]models.Plan, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM plans WHERE created_by = $1`, creatorID,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM plans WHERE created_by = $1 ORDER BY created_at DESC LIMIT $2 OFFSET $3`, planColumns),
		creatorID, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var plans []models.Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, 0, err
		}
		plans = append(plans, *p)
	}
	return plans, total, rows.Err()
}

func (r *PlanRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Plan, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM plans WHERE id = $1`, planColumns), id,
	)
	p, err := scanPlan(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// IsPlanNameConflict reports whether err is the unique-name violation on
// plans, so handlers can answer with a code the UI explains.
func IsPlanNameConflict(err error) bool {
	var pgErr *pq.Error
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == "plans_name_key"
}

func (r *PlanRepo) Create(ctx context.Context, p *models.Plan) error {
	// apps_enabled is NOT NULL with a '{}' default, but pq.Array(nil)
	// emits a SQL NULL — every Create with a request that omits the
	// field would fail the constraint. Coalesce nil to an empty slice
	// so the constraint is satisfied without forcing every caller to
	// remember to initialise the field.
	apps := p.AppsEnabled
	if apps == nil {
		apps = []string{}
	}
	if p.Kind == "" {
		p.Kind = models.KindHosting
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO plans (name, description,
			disk_space_mb, bandwidth_mb, memory_mb, cpu_cores,
			max_domains, max_subdomains, max_parked_domains,
			max_email_accounts, max_email_forwarders, max_email_lists, email_quota_mb,
			outbound_mail_per_hour, redis_max_memory_mb,
			max_databases, max_database_users,
			apps_enabled, is_default,
			cpu_limit, pmem_mb, vmem_mb,
			max_entry_procs, nproc, io_limit, iops_limit,
			inodes_soft, inodes_hard, mysql_cpu_limit, mysql_io_limit,
			dedicated_ip, created_by, kind)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,
		         $18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33)
		 RETURNING id, created_at, updated_at`,
		p.Name, p.Description,
		p.DiskSpaceMB, p.BandwidthMB, p.MemoryMB, p.CPUCores,
		p.MaxDomains, p.MaxSubdomains, p.MaxParkedDomains,
		p.MaxEmailAccounts, p.MaxEmailForwarders, p.MaxEmailLists, p.EmailQuotaMB,
		p.OutboundMailPerHour, p.RedisMaxMemoryMB,
		p.MaxDatabases, p.MaxDatabaseUsers,
		pq.Array(apps), p.IsDefault,
		p.CPULimit, p.PmemMB, p.VmemMB,
		p.MaxEntryProcs, p.Nproc, p.IOLimit, p.IOPSLimit,
		p.InodesSoft, p.InodesHard, p.MysqlCPULimit, p.MysqlIOLimit,
		p.DedicatedIP, p.CreatedBy, p.Kind,
	).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt)
}

func (r *PlanRepo) Update(ctx context.Context, p *models.Plan) error {
	// apps_enabled is NOT NULL; pq.Array(nil) emits a SQL NULL, so an
	// update whose request omits the field would fail the constraint
	// (the same guard Create applies). Coalesce nil to an empty slice.
	apps := p.AppsEnabled
	if apps == nil {
		apps = []string{}
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE plans SET name=$2, description=$3,
			disk_space_mb=$4, bandwidth_mb=$5, memory_mb=$6, cpu_cores=$7,
			max_domains=$8, max_subdomains=$9, max_parked_domains=$10,
			max_email_accounts=$11, max_email_forwarders=$12, max_email_lists=$13, email_quota_mb=$14,
			outbound_mail_per_hour=$15, redis_max_memory_mb=$16,
			max_databases=$17, max_database_users=$18,
			apps_enabled=$19, is_default=$20,
			cpu_limit=$21, pmem_mb=$22, vmem_mb=$23,
			max_entry_procs=$24, nproc=$25, io_limit=$26, iops_limit=$27,
			inodes_soft=$28, inodes_hard=$29, mysql_cpu_limit=$30, mysql_io_limit=$31,
			dedicated_ip=$32, kind=COALESCE(NULLIF($33, ''), kind), updated_at=NOW()
		 WHERE id=$1`,
		p.ID, p.Name, p.Description,
		p.DiskSpaceMB, p.BandwidthMB, p.MemoryMB, p.CPUCores,
		p.MaxDomains, p.MaxSubdomains, p.MaxParkedDomains,
		p.MaxEmailAccounts, p.MaxEmailForwarders, p.MaxEmailLists, p.EmailQuotaMB,
		p.OutboundMailPerHour, p.RedisMaxMemoryMB,
		p.MaxDatabases, p.MaxDatabaseUsers,
		pq.Array(apps), p.IsDefault,
		p.CPULimit, p.PmemMB, p.VmemMB,
		p.MaxEntryProcs, p.Nproc, p.IOLimit, p.IOPSLimit,
		p.InodesSoft, p.InodesHard, p.MysqlCPULimit, p.MysqlIOLimit,
		p.DedicatedIP, p.Kind,
	)
	return err
}

func (r *PlanRepo) Delete(ctx context.Context, id uuid.UUID) error {
	// Check if any accounts use this plan
	var count int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE plan_id = $1 AND status != 'deleted'`, id,
	).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("cannot delete plan: %d active accounts use it", count)
	}

	_, err := r.db.ExecContext(ctx, `DELETE FROM plans WHERE id = $1`, id)
	return err
}

func (r *PlanRepo) AccountCount(ctx context.Context, planID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts WHERE plan_id = $1 AND status != 'deleted'`, planID,
	).Scan(&count)
	return count, err
}
