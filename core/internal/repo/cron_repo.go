package repo

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type CronJobRepo struct {
	db DBTX
}

func NewCronJobRepo(db DBTX) *CronJobRepo {
	return &CronJobRepo{db: db}
}

const cronJobColumns = `id, account_id, schedule, command, comment, enabled, installed_app_id, created_at, updated_at`

func scanCronJob(row interface {
	Scan(dest ...interface{}) error
}) (*models.CronJob, error) {
	c := &models.CronJob{}
	err := row.Scan(&c.ID, &c.AccountID, &c.Schedule, &c.Command, &c.Comment, &c.Enabled, &c.InstalledAppID, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func (r *CronJobRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.CronJob, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM cron_jobs WHERE account_id=$1 ORDER BY created_at`, cronJobColumns),
		accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var jobs []models.CronJob
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, *j)
	}
	return jobs, rows.Err()
}

func (r *CronJobRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.CronJob, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM cron_jobs WHERE id=$1`, cronJobColumns), id)
	c, err := scanCronJob(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

// FindByIDForUpdate keeps a repair's snapshot current until delivery ends.
// Call on a transaction so edits and deletion wait for the row lock.
func (r *CronJobRepo) FindByIDForUpdate(ctx context.Context, id uuid.UUID) (*models.CronJob, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM cron_jobs WHERE id=$1 FOR UPDATE`, cronJobColumns), id)
	c, err := scanCronJob(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

func (r *CronJobRepo) Create(ctx context.Context, c *models.CronJob) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO cron_jobs (account_id, schedule, command, comment, enabled, installed_app_id)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at, updated_at`,
		c.AccountID, c.Schedule, c.Command, c.Comment, c.Enabled, c.InstalledAppID,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
}

func (r *CronJobRepo) Update(ctx context.Context, c *models.CronJob) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE cron_jobs SET schedule=$2, command=$3, comment=$4, enabled=$5, updated_at=NOW()
		 WHERE id=$1`,
		c.ID, c.Schedule, c.Command, c.Comment, c.Enabled)
	return err
}

func (r *CronJobRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id=$1`, id)
	return err
}

// ListByInstalledApp returns all cron jobs linked to an installed app.
func (r *CronJobRepo) ListByInstalledApp(ctx context.Context, installedAppID uuid.UUID) ([]*models.CronJob, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM cron_jobs WHERE installed_app_id=$1 ORDER BY created_at`, cronJobColumns),
		installedAppID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var jobs []*models.CronJob
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
