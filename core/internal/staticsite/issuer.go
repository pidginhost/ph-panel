package staticsite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

var ErrInvalidIssuer = errors.New("the issuer no longer has access to this site")

type ServiceIssuer struct {
	ClientID, CredentialID uuid.UUID
	Ref, Owner             string
}

// Lock before taking the site and account locks. A concurrent transfer or
// credential revocation must either see the new grant or prevent its creation.
func (i ServiceIssuer) Lock(ctx context.Context, tx *sql.Tx, account uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT id FROM service_credentials
 WHERE id=$1 AND client_id=$2 AND revoked_at IS NULL
 AND (expires_at IS NULL OR expires_at>clock_timestamp()) FOR SHARE`, i.CredentialID, i.ClientID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidIssuer
	}
	if err != nil {
		return fmt.Errorf("lock service credential: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM service_accounts
 WHERE account_id=$1 AND client_id=$2 AND ref=$3 AND owner=$4 AND wanted!='removed' FOR SHARE`, account, i.ClientID, i.Ref, i.Owner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidIssuer
	}
	if err != nil {
		return fmt.Errorf("lock service account: %w", err)
	}
	return nil
}

func lockDeployToken(ctx context.Context, tx *sql.Tx, token *uuid.UUID, user uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, "SELECT id FROM api_tokens WHERE id=$1 AND user_id=$2 AND (expires_at IS NULL OR expires_at>clock_timestamp()) FOR SHARE", token, user).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidIssuer
	}
	if err != nil {
		return fmt.Errorf("lock deploy token: %w", err)
	}
	return nil
}
