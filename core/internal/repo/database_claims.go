package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// Claim kinds match the database_identifier_claims.kind CHECK constraint.
// Database names and user names are separate namespaces on MariaDB and
// PostgreSQL, so a database and a user may share a name.
const (
	claimKindDatabase = "database"
	claimKindUser     = "user"
)

// claimDatabaseIdentifier records accountID as the holder of name, or
// confirms it already is. It runs in the caller's transaction so the claim
// commits or rolls back with the row that needs it. A second transaction
// claiming the same name waits on the primary key until the first ends, then
// sees the committed holder.
func claimDatabaseIdentifier(ctx context.Context, tx DBTX, kind, name string, accountID uuid.UUID) error {
	// The no-op DO UPDATE exists for RETURNING: it yields the row only when
	// the name is new or already this account's, and nothing when another
	// account holds it.
	var holder uuid.UUID
	err := tx.QueryRowContext(ctx,
		`INSERT INTO database_identifier_claims (kind, name, account_id)
		 VALUES ($1, lower($2), $3)
		 ON CONFLICT (kind, name) DO UPDATE SET kind = EXCLUDED.kind
		 WHERE database_identifier_claims.account_id = EXCLUDED.account_id
		 RETURNING account_id`,
		kind, name, accountID,
	).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		if kind == claimKindUser {
			return fmt.Errorf("%w: %q", ErrDatabaseUserTaken, name)
		}
		return fmt.Errorf("%w: %q", ErrDatabaseNameTaken, name)
	}
	if err != nil {
		return fmt.Errorf("claim %s name %q: %w", kind, name, err)
	}
	return nil
}
