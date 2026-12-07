package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// WithResourceLock serializes resource delivery with plan-limited creates
// and other deliveries, including those in another panel process. A deleted
// account has no resources to deliver. Callers must use db for reads that
// validate an event, and finish delivery before returning from fn.
func (r *AccountRepo) WithResourceLock(ctx context.Context, id uuid.UUID, fn func(DBTX) error) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		account, err := NewAccountRepo(db).FindByIDForUpdate(ctx, id)
		if err != nil {
			return fmt.Errorf("lock resource account %s: %w", id, err)
		}
		if account == nil || account.Status == models.StatusDeleted {
			return nil
		}
		return fn(db)
	})
}
