package repo

import (
	"context"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Contacts takes only IDs from the caller's authorized account page.
func (r *AccountRepo) Contacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*models.AccountContact, error) {
	out := make(map[uuid.UUID]*models.AccountContact)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,contact_first_name,contact_last_name,contact_email FROM accounts
 WHERE id=ANY($1) AND (contact_first_name<>'' OR contact_last_name<>'' OR contact_email<>'')`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id uuid.UUID
		var c models.AccountContact
		if err := rows.Scan(&id, &c.FirstName, &c.LastName, &c.Email); err != nil {
			return nil, err
		}
		out[id] = &c
	}
	return out, rows.Err()
}

// SetContact runs in the same transaction as creation or ownership transfer.
func (r *AccountRepo) SetContact(ctx context.Context, id uuid.UUID, c models.AccountContact) error {
	_, err := r.db.ExecContext(ctx, "UPDATE accounts SET contact_first_name=$2,contact_last_name=$3,contact_email=$4 WHERE id=$1", id, c.FirstName, c.LastName, c.Email)
	return err
}
