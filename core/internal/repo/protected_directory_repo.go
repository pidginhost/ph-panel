package repo

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type ProtectedDirectoryRepo struct {
	db DBTX
}

func NewProtectedDirectoryRepo(db DBTX) *ProtectedDirectoryRepo {
	return &ProtectedDirectoryRepo{db: db}
}

const protectedDirectoryColumns = `id, account_id, domain_id, path, realm, created_at, updated_at`

func scanProtectedDirectory(row interface {
	Scan(dest ...interface{}) error
}) (*models.ProtectedDirectory, error) {
	p := &models.ProtectedDirectory{}
	err := row.Scan(&p.ID, &p.AccountID, &p.DomainID, &p.Path, &p.Realm, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (r *ProtectedDirectoryRepo) ListByDomain(ctx context.Context, accountID, domainID uuid.UUID) ([]models.ProtectedDirectory, error) {
	dirs, err := r.ListPathsByDomain(ctx, accountID, domainID)
	if err != nil {
		return nil, err
	}
	for i := range dirs {
		dirs[i].Users, err = r.ListUsers(ctx, dirs[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return dirs, nil
}

// ListPathsByDomain omits user data for folder conflict checks.
func (r *ProtectedDirectoryRepo) ListPathsByDomain(ctx context.Context, accountID, domainID uuid.UUID) ([]models.ProtectedDirectory, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM protected_directories WHERE account_id=$1 AND domain_id=$2 ORDER BY path`, protectedDirectoryColumns),
		accountID, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.ProtectedDirectory
	for rows.Next() {
		p, err := scanProtectedDirectory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *ProtectedDirectoryRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.ProtectedDirectory, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM protected_directories WHERE account_id=$1 ORDER BY domain_id, path`, protectedDirectoryColumns),
		accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.ProtectedDirectory
	for rows.Next() {
		p, err := scanProtectedDirectory(rows)
		if err != nil {
			return nil, err
		}
		users, err := r.ListUsers(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		p.Users = users
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *ProtectedDirectoryRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.ProtectedDirectory, error) {
	p, err := scanProtectedDirectory(r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM protected_directories WHERE id=$1`, protectedDirectoryColumns), id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	users, err := r.ListUsers(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	p.Users = users
	return p, nil
}

func (r *ProtectedDirectoryRepo) Create(ctx context.Context, p *models.ProtectedDirectory, users []models.ProtectedDirectoryUser) error {
	return inTx(ctx, r.db, func(tx DBTX) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO protected_directories (account_id, domain_id, path, realm)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id, created_at, updated_at`,
			p.AccountID, p.DomainID, p.Path, p.Realm,
		).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return err
		}
		for i := range users {
			users[i].ProtectedDirectoryID = p.ID
			if err := insertProtectedDirectoryUser(ctx, tx, &users[i]); err != nil {
				return err
			}
		}
		p.Users = users
		return nil
	})
}

func (r *ProtectedDirectoryRepo) Update(ctx context.Context, p *models.ProtectedDirectory, users []models.ProtectedDirectoryUser) error {
	return inTx(ctx, r.db, func(tx DBTX) error {
		if err := tx.QueryRowContext(ctx,
			`UPDATE protected_directories
		 SET path=$2, realm=$3, updated_at=NOW()
		 WHERE id=$1
		 RETURNING created_at, updated_at`,
			p.ID, p.Path, p.Realm,
		).Scan(&p.CreatedAt, &p.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM protected_directory_users WHERE protected_directory_id=$1`, p.ID); err != nil {
			return err
		}
		for i := range users {
			users[i].ProtectedDirectoryID = p.ID
			if err := insertProtectedDirectoryUser(ctx, tx, &users[i]); err != nil {
				return err
			}
		}
		p.Users = users
		return nil
	})
}

func (r *ProtectedDirectoryRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM protected_directories WHERE id=$1`, id)
	return err
}

func (r *ProtectedDirectoryRepo) ListUsers(ctx context.Context, dirID uuid.UUID) ([]models.ProtectedDirectoryUser, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, protected_directory_id, username, password_hash, created_at, updated_at
		 FROM protected_directory_users
		 WHERE protected_directory_id=$1
		 ORDER BY username`, dirID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.ProtectedDirectoryUser
	for rows.Next() {
		var u models.ProtectedDirectoryUser
		if err := rows.Scan(&u.ID, &u.ProtectedDirectoryID, &u.Username, &u.PasswordHash, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

type txExec interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func insertProtectedDirectoryUser(ctx context.Context, tx txExec, u *models.ProtectedDirectoryUser) error {
	return tx.QueryRowContext(ctx,
		`INSERT INTO protected_directory_users (protected_directory_id, username, password_hash)
		 VALUES ($1, $2, $3)
		 RETURNING id, created_at, updated_at`,
		u.ProtectedDirectoryID, u.Username, u.PasswordHash,
	).Scan(&u.ID, &u.CreatedAt, &u.UpdatedAt)
}
