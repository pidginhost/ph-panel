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

type DatabaseUserRepo struct {
	db DBTX
}

func NewDatabaseUserRepo(db DBTX) *DatabaseUserRepo {
	return &DatabaseUserRepo{db: db}
}

// Create inserts a database user. The user name must be claimable by the
// account (ErrDatabaseUserTaken otherwise); a duplicate within the account
// surfaces as SQLSTATE 23505 from UNIQUE(account_id, engine, username). The
// claim and the insert share one transaction: the repo's own, or the
// caller's when the repo was built on one.
func (r *DatabaseUserRepo) Create(ctx context.Context, user *models.DatabaseUser) error {
	if user == nil {
		return errors.New("repo: nil DatabaseUser")
	}
	if user.AccountID == uuid.Nil {
		return errors.New("repo: DatabaseUser.AccountID is required")
	}
	if user.Engine == "" {
		return errors.New("repo: DatabaseUser.Engine is required")
	}
	if user.Username == "" {
		return errors.New("repo: DatabaseUser.Username is required")
	}
	return inTx(ctx, r.db, func(tx DBTX) error {
		if err := claimDatabaseIdentifier(ctx, tx, claimKindUser, user.Username, user.AccountID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx,
			`INSERT INTO database_users (account_id, engine, username)
			 VALUES ($1, $2, $3)
			 RETURNING id, created_at, updated_at`,
			user.AccountID, user.Engine, user.Username,
		).Scan(&user.ID, &user.CreatedAt, &user.UpdatedAt)
		if err != nil {
			return fmt.Errorf("create database user: %w", err)
		}
		return nil
	})
}

func (r *DatabaseUserRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DatabaseUser, error) {
	user := &models.DatabaseUser{}
	err := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, engine, username, created_at, updated_at
		 FROM database_users WHERE id = $1`, id,
	).Scan(&user.ID, &user.AccountID, &user.Engine, &user.Username, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find database user: %w", err)
	}
	grants, err := r.ListGrants(ctx, id)
	if err != nil {
		return nil, err
	}
	user.Grants = grants
	return user, nil
}

func (r *DatabaseUserRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.DatabaseUser, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, engine, username, created_at, updated_at
		 FROM database_users WHERE account_id = $1 ORDER BY engine, username`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list database users: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.DatabaseUser
	for rows.Next() {
		var user models.DatabaseUser
		if err := rows.Scan(&user.ID, &user.AccountID, &user.Engine, &user.Username, &user.CreatedAt, &user.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan database user: %w", err)
		}
		out = append(out, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate database users: %w", err)
	}
	for i := range out {
		grants, err := r.ListGrants(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Grants = grants
	}
	return out, nil
}

func (r *DatabaseUserRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM database_users WHERE account_id = $1`, accountID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count database users: %w", err)
	}
	return n, nil
}

func (r *DatabaseUserRepo) Delete(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM database_users WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete database user: %w", err)
	}
	return nil
}

func (r *DatabaseUserRepo) Touch(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE database_users SET updated_at = NOW() WHERE id = $1`, id); err != nil {
		return fmt.Errorf("touch database user: %w", err)
	}
	return nil
}

func (r *DatabaseUserRepo) ListGrants(ctx context.Context, userID uuid.UUID) ([]models.DatabaseGrant, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT g.database_id, d.name, g.privileges, g.created_at, g.updated_at
		 FROM database_user_grants g
		 JOIN databases d ON d.id = g.database_id
		 WHERE g.user_id = $1
		 ORDER BY d.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("list database user grants: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.DatabaseGrant
	for rows.Next() {
		var grant models.DatabaseGrant
		if err := rows.Scan(&grant.DatabaseID, &grant.DatabaseName, pq.Array(&grant.Privileges), &grant.CreatedAt, &grant.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan database user grant: %w", err)
		}
		out = append(out, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate database user grants: %w", err)
	}
	return out, nil
}

func (r *DatabaseUserRepo) SetGrants(ctx context.Context, userID uuid.UUID, grants []models.DatabaseGrant) error {
	return inTx(ctx, r.db, func(tx DBTX) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM database_user_grants WHERE user_id = $1`, userID); err != nil {
			return fmt.Errorf("clear database user grants: %w", err)
		}
		for _, grant := range grants {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO database_user_grants (user_id, database_id, privileges)
				 VALUES ($1, $2, $3)`,
				userID, grant.DatabaseID, pq.Array(grant.Privileges),
			); err != nil {
				return fmt.Errorf("insert database user grant: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE database_users SET updated_at = NOW() WHERE id = $1`, userID); err != nil {
			return fmt.Errorf("touch database user after grants: %w", err)
		}
		return nil
	})
}
