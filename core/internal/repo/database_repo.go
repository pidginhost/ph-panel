package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrDbClusterCapacity    = errors.New("db cluster capacity reached")
	ErrDbClusterUnavailable = errors.New("db cluster unavailable")
	// ErrDatabaseNameTaken and ErrDatabaseUserTaken mean another account
	// holds the name in database_identifier_claims.
	ErrDatabaseNameTaken = errors.New("database name belongs to another account")
	ErrDatabaseUserTaken = errors.New("database user name belongs to another account")
)

// DatabaseRepo is the panel's first-class database-record repo.
type DatabaseRepo struct {
	db DBTX
}

func NewDatabaseRepo(db DBTX) *DatabaseRepo {
	return &DatabaseRepo{db: db}
}

// Create inserts a new row. The database name, and the owner user name when
// set, must be claimable by the account: ErrDatabaseNameTaken and
// ErrDatabaseUserTaken report a name another account holds. A duplicate
// within the account still surfaces as SQLSTATE 23505 from
// UNIQUE(account_id, name) so callers can tell it apart. The cluster
// capacity check, the claims and the insert share one transaction: the
// repo's own, or the caller's when the repo was built on one.
func (r *DatabaseRepo) Create(ctx context.Context, d *models.Database) error {
	if d == nil {
		return errors.New("repo: nil Database")
	}
	if d.AccountID == uuid.Nil {
		return errors.New("repo: Database.AccountID is required")
	}
	if d.Name == "" {
		return errors.New("repo: Database.Name is required")
	}
	if d.Engine == "" {
		return errors.New("repo: Database.Engine is required")
	}
	return inTx(ctx, r.db, func(tx DBTX) error {
		if err := r.requireClusterCapacity(ctx, tx, d.AccountID, d.Engine); err != nil {
			return err
		}
		if err := claimDatabaseIdentifier(ctx, tx, claimKindDatabase, d.Name, d.AccountID); err != nil {
			return err
		}
		if d.Username != "" {
			if err := claimDatabaseIdentifier(ctx, tx, claimKindUser, d.Username, d.AccountID); err != nil {
				return err
			}
		}
		err := tx.QueryRowContext(ctx,
			`INSERT INTO databases (account_id, domain_id, install_path, document_root, name, engine, username)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)
			 RETURNING id, created_at, updated_at`,
			d.AccountID, d.DomainID, d.InstallPath, d.DocumentRoot, d.Name, d.Engine, d.Username,
		).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
		if err != nil {
			return fmt.Errorf("create database: %w", err)
		}
		return nil
	})
}

func (r *DatabaseRepo) requireClusterCapacity(ctx context.Context, tx DBTX, accountID uuid.UUID, engine string) error {
	clusterEngine := dbClusterEngineForDatabase(engine)
	if clusterEngine == "" {
		return nil
	}

	var clusterID uuid.UUID
	var maxDatabases int
	var status string
	err := tx.QueryRowContext(ctx,
		`SELECT c.id, c.max_databases, c.status
		   FROM accounts a
		   JOIN db_clusters c ON c.id = a.db_cluster_id
		  WHERE a.id = $1
		    AND c.engine = $2
		  FOR UPDATE OF c`,
		accountID, clusterEngine,
	).Scan(&clusterID, &maxDatabases, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read account db cluster: %w", err)
	}
	if status != models.DbClusterStatusActive {
		return ErrDbClusterUnavailable
	}

	var hasMember bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM db_cluster_members WHERE cluster_id = $1
		 )`,
		clusterID,
	).Scan(&hasMember); err != nil {
		return fmt.Errorf("check db cluster members: %w", err)
	}
	if !hasMember {
		return ErrDbClusterUnavailable
	}

	if maxDatabases == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(d.id)
		   FROM databases d
		   JOIN accounts a ON a.id = d.account_id
		  WHERE a.db_cluster_id = $1
		    AND a.status != 'deleted'
		    AND (
		      d.engine = $2
		      OR ($2 = 'mariadb' AND d.engine = 'mysql')
		    )`,
		clusterID, clusterEngine,
	).Scan(&count); err != nil {
		return fmt.Errorf("count db cluster databases: %w", err)
	}
	if count >= maxDatabases {
		return ErrDbClusterCapacity
	}
	return nil
}

func dbClusterEngineForDatabase(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql", models.DbClusterEngineMariaDB:
		return models.DbClusterEngineMariaDB
	case models.DbClusterEnginePostgreSQL:
		return models.DbClusterEnginePostgreSQL
	default:
		return ""
	}
}

const databaseByID = `SELECT id, account_id, domain_id, install_path, document_root, files_state, name, engine, username, created_at, updated_at
	FROM databases WHERE id = $1`

// FindByID returns the database row, or (nil, nil) if not found.
func (r *DatabaseRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Database, error) {
	return scanDatabase(r.db.QueryRowContext(ctx, databaseByID, id))
}

// FindByIDForUpdate prevents deletion until the caller's transaction ends.
// App installs can still take a foreign key reference to the database.
func (r *DatabaseRepo) FindByIDForUpdate(ctx context.Context, id uuid.UUID) (*models.Database, error) {
	return scanDatabase(r.db.QueryRowContext(ctx, databaseByID+" FOR NO KEY UPDATE", id))
}

func scanDatabase(row *sql.Row) (*models.Database, error) {
	d := &models.Database{}
	err := row.Scan(&d.ID, &d.AccountID, &d.DomainID, &d.InstallPath, &d.DocumentRoot, &d.FilesState, &d.Name, &d.Engine, &d.Username, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find database: %w", err)
	}
	return d, nil
}

// ListByDomain returns every database whose domain_id matches. Used
// by the domain delete cascade to drop the right DBs alongside the
// domain. Empty slice with nil error means no DBs were attached.
func (r *DatabaseRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.Database, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, install_path, document_root, files_state, name, engine, username, created_at, updated_at
		 FROM databases WHERE domain_id = $1 ORDER BY install_path, name`, domainID)
	if err != nil {
		return nil, fmt.Errorf("list databases by domain: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.Database
	for rows.Next() {
		var d models.Database
		if err := rows.Scan(&d.ID, &d.AccountID, &d.DomainID, &d.InstallPath, &d.DocumentRoot, &d.FilesState, &d.Name, &d.Engine, &d.Username, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan database: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListByAccount returns every database for accountID, sorted by name
// so operators see a stable order in any UI that renders the list.
// An empty slice with a nil error means "no databases", which is a
// legitimate state for a freshly-provisioned account.
func (r *DatabaseRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.Database, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, install_path, document_root, files_state, name, engine, username, created_at, updated_at
		 FROM databases WHERE account_id = $1 ORDER BY name`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list databases by account: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.Database
	for rows.Next() {
		var d models.Database
		if err := rows.Scan(&d.ID, &d.AccountID, &d.DomainID, &d.InstallPath, &d.DocumentRoot, &d.FilesState, &d.Name, &d.Engine, &d.Username, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan database: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate databases: %w", err)
	}
	return out, nil
}

// CountByAccount returns the number of databases the account owns,
// used by the plan-limit checker. Indexed scan on account_id → cheap.
func (r *DatabaseRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM databases WHERE account_id = $1`, accountID,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count databases by account: %w", err)
	}
	return n, nil
}

// Delete removes a database row. Missing rows are NOT an error —
// repeated deletes idempotent-ly result in zero rows, matching the
// agent-side semantics of a DELETE ApplyChange against a missing
// resource.
func (r *DatabaseRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM databases WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete database: %w", err)
	}
	return nil
}

// SetFilesState records what became of the files of the WordPress install the
// database belongs to, one of the models.DatabaseFiles values.
func (r *DatabaseRepo) SetFilesState(ctx context.Context, id uuid.UUID, state string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE databases SET files_state = $2, updated_at = NOW() WHERE id = $1`, id, state)
	if err != nil {
		return fmt.Errorf("set database files state: %w", err)
	}
	return nil
}

// Touch records a metadata-only mutation, such as credential rotation.
// Database passwords are never stored in the panel, but updated_at should still
// reflect that a tenant-visible database change happened. While a removal of
// files has no answer, updated_at tells how old that removal is, and stays.
func (r *DatabaseRepo) Touch(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE databases SET updated_at = NOW() WHERE id = $1 AND files_state IS DISTINCT FROM $2`,
		id, models.DatabaseFilesRemoving)
	if err != nil {
		return fmt.Errorf("touch database: %w", err)
	}
	return nil
}
