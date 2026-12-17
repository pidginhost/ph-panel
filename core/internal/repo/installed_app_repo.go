package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// InstalledAppRepo is the panel's record of which app is installed on
// which domain/path. One row per (domain_id, install_path) pair; the
// UNIQUE index enforces this at the DB layer so callers can distinguish
// a collision (SQLSTATE 23505) from other errors.
type InstalledAppRepo struct {
	db DBTX
}

func NewInstalledAppRepo(db DBTX) *InstalledAppRepo {
	return &InstalledAppRepo{db: db}
}

// scanInstalledApp scans a single installed_apps row into an InstalledApp.
// database_id and subdomain_id are nullable so we scan into *uuid.UUID,
// and document_root into *string.
// agent_job_id is nullable text so we scan through sql.NullString.
func scanInstalledApp(row interface {
	Scan(dest ...any) error
}) (*models.InstalledApp, error) {
	var a models.InstalledApp
	var dbID *uuid.UUID
	var subID *uuid.UUID
	var agentJobID sql.NullString
	err := row.Scan(
		&a.ID, &a.AccountID, &a.DomainID, &subID,
		&a.AppSlug, &a.AppVersion, &a.InstallPath, &a.DocumentRoot, &a.WroteNothing,
		&dbID, &a.DatabaseOwned,
		&a.Status, &a.URL, &agentJobID,
		&a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	a.DatabaseID = dbID
	a.SubdomainID = subID
	if agentJobID.Valid {
		a.AgentJobID = agentJobID.String
	}
	return &a, nil
}

// Create inserts a new installed_app row. The UNIQUE(domain_id,
// install_path) constraint surfaces duplicates as SQLSTATE 23505 so
// callers can detect a collision.
func (r *InstalledAppRepo) Create(ctx context.Context, a *models.InstalledApp) error {
	if a == nil {
		return errors.New("repo: nil InstalledApp")
	}
	if a.AccountID == uuid.Nil {
		return errors.New("repo: InstalledApp.AccountID is required")
	}
	if a.DomainID == uuid.Nil {
		return errors.New("repo: InstalledApp.DomainID is required")
	}
	if a.AppSlug == "" {
		return errors.New("repo: InstalledApp.AppSlug is required")
	}
	if a.AppVersion == "" {
		return errors.New("repo: InstalledApp.AppVersion is required")
	}

	err := r.db.QueryRowContext(ctx,
		`INSERT INTO installed_apps
		 (account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, database_id, database_owned, status, url, agent_job_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		 RETURNING id, created_at, updated_at`,
		a.AccountID, a.DomainID, a.SubdomainID, a.AppSlug, a.AppVersion,
		a.InstallPath, a.DocumentRoot, a.DatabaseID, a.DatabaseOwned, a.Status, a.URL,
		sql.NullString{String: a.AgentJobID, Valid: a.AgentJobID != ""},
	).Scan(&a.ID, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create installed_app: %w", err)
	}
	return nil
}

// ListByDomain returns every installed app whose domain_id matches.
// An empty slice with nil error means no apps are installed on that
// domain, which is a legitimate state.
func (r *InstalledAppRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.InstalledApp, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, wrote_nothing,
		        database_id, database_owned, status, url, agent_job_id, created_at, updated_at
		   FROM installed_apps
		  WHERE domain_id = $1
		  ORDER BY install_path, app_slug`, domainID)
	if err != nil {
		return nil, fmt.Errorf("list installed_apps by domain: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.InstalledApp
	for rows.Next() {
		a, err := scanInstalledApp(rows)
		if err != nil {
			return nil, fmt.Errorf("scan installed_app: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate installed_apps: %w", err)
	}
	return out, nil
}

// ListByAccount returns every installed app for accountID, sorted by
// domain_id then install_path so operators see a stable order.
func (r *InstalledAppRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.InstalledApp, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, wrote_nothing,
		        database_id, database_owned, status, url, agent_job_id, created_at, updated_at
		   FROM installed_apps
		  WHERE account_id = $1
		  ORDER BY domain_id, install_path, app_slug`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list installed_apps by account: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.InstalledApp
	for rows.Next() {
		a, err := scanInstalledApp(rows)
		if err != nil {
			return nil, fmt.Errorf("scan installed_app: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate installed_apps: %w", err)
	}
	return out, nil
}

// FindByDomainPath returns the installed app at (domainID, installPath) where
// subdomain_id IS NULL (domain-level installs only), or (nil, nil) when no
// row exists — mirroring the not-found convention used throughout this package.
func (r *InstalledAppRepo) FindByDomainPath(ctx context.Context, domainID uuid.UUID, installPath string) (*models.InstalledApp, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, wrote_nothing,
		        database_id, database_owned, status, url, agent_job_id, created_at, updated_at
		   FROM installed_apps
		  WHERE domain_id = $1 AND install_path = $2 AND subdomain_id IS NULL`, domainID, installPath)
	a, err := scanInstalledApp(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find installed_app: %w", err)
	}
	return a, nil
}

// FindBySubdomainPath returns the installed app at (subdomainID, installPath),
// or (nil, nil) when no row exists. Mirrors FindByDomainPath for subdomain installs.
func (r *InstalledAppRepo) FindBySubdomainPath(ctx context.Context, subdomainID uuid.UUID, installPath string) (*models.InstalledApp, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, wrote_nothing,
		        database_id, database_owned, status, url, agent_job_id, created_at, updated_at
		   FROM installed_apps
		  WHERE subdomain_id = $1 AND install_path = $2`, subdomainID, installPath)
	a, err := scanInstalledApp(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find installed_app by subdomain path: %w", err)
	}
	return a, nil
}

// FindByID returns the installed app with the given primary key, or
// (nil, nil) when no row exists.
func (r *InstalledAppRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.InstalledApp, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, subdomain_id, app_slug, app_version, install_path, document_root, wrote_nothing,
		        database_id, database_owned, status, url, agent_job_id, created_at, updated_at
		   FROM installed_apps
		  WHERE id = $1`, id)
	a, err := scanInstalledApp(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find installed_app by id: %w", err)
	}
	return a, nil
}

// MarkReady transitions an installed_apps row from installing→ready and sets
// the final URL. The WHERE clause guards on status='installing' so the update
// is a no-op when a concurrent poll has already finalized the row. Returns
// (true, nil) when a row was affected (this caller wins), (false, nil) when
// the row was already in a terminal state (no-op, idempotent). wroteNothing
// says that the app's files were there before the install.
func (r *InstalledAppRepo) MarkReady(ctx context.Context, id uuid.UUID, url string, wroteNothing bool) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE installed_apps
		    SET status = 'ready', url = $2, wrote_nothing = $3, updated_at = NOW()
		  WHERE id = $1 AND status = 'installing'`,
		id, url, wroteNothing,
	)
	if err != nil {
		return false, fmt.Errorf("mark installed_app ready: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark installed_app ready: rows affected: %w", err)
	}
	return n > 0, nil
}

// MarkEnded stores how an install ended that did not become ready: failed, or
// unconfirmed when nobody can tell. Like MarkReady it changes only a row that
// is still installing, and returns false when another request was first. A
// failure, which is certain, also replaces unconfirmed. Nothing here changes
// document_root: it records where the install went.
func (r *InstalledAppRepo) MarkEnded(ctx context.Context, id uuid.UUID, status string, wroteNothing bool) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE installed_apps
		    SET status = $2::text, wrote_nothing = $3, updated_at = NOW()
		  WHERE id = $1 AND (status = 'installing' OR (status = 'unconfirmed' AND $2::text = 'failed'))`,
		id, status, wroteNothing,
	)
	if err != nil {
		return false, fmt.Errorf("mark installed_app %s: %w", status, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark installed_app %s: rows affected: %w", status, err)
	}
	return n > 0, nil
}

// Delete removes an installed_app row. Missing rows are NOT an error —
// repeated deletes are idempotent, matching agent-side DELETE semantics.
func (r *InstalledAppRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM installed_apps WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete installed_app: %w", err)
	}
	return nil
}

// SetJobID stores the node's job id on a row still installing. It returns
// sql.ErrNoRows when the row is gone or has already ended.
func (r *InstalledAppRepo) SetJobID(ctx context.Context, id uuid.UUID, jobID string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE installed_apps SET agent_job_id=NULLIF($2, ''), updated_at=NOW()
		WHERE id=$1 AND status='installing'`, id, jobID)
	if err != nil {
		return fmt.Errorf("store install job id: %w", err)
	}
	return requireOneRow(res, sql.ErrNoRows)
}

// EndAbandoned marks the row unconfirmed when it is installing without a job id
// and older than models.InstallStartTimeout, and reports whether it did.
// Rows with a job id are left to the status poll, however long the install
// runs.
func (r *InstalledAppRepo) EndAbandoned(ctx context.Context, id uuid.UUID) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE installed_apps SET status='unconfirmed', updated_at=NOW()
		WHERE id=$1 AND status='installing' AND NULLIF(agent_job_id, '') IS NULL AND created_at < NOW() - $2::interval`,
		id, intervalArg(models.InstallStartTimeout))
	if err != nil {
		return false, fmt.Errorf("end abandoned install: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("end abandoned install: %w", err)
	}
	return n > 0, nil
}
