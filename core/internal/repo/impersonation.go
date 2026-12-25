package repo

import (
	"context"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ResolveActor returns the immediate operator only while every operator
// in the chain can still act for the user directly below them. An owner
// can enter a reseller's session before the reseller enters a tenant's.
func (r *UserRepo) ResolveActor(ctx context.Context, actor *auth.Actor, targetID uuid.UUID) (*models.User, error) {
	var immediate *models.User
	for ; actor != nil; actor = actor.Parent {
		user, err := r.FindByID(ctx, actor.UserID)
		if err != nil || !actor.Valid(user) {
			return nil, err
		}
		if user.Role == models.RoleReseller {
			account, err := NewAccountRepo(r.db).FindByUserID(ctx, targetID)
			if err != nil {
				return nil, err
			}
			if account == nil || account.Status == models.StatusDeleted || account.ResellerID != user.ID {
				return nil, nil
			}
		}
		if immediate == nil {
			immediate = user
		}
		targetID = user.ID
	}
	return immediate, nil
}
