package account

import "github.com/pidginhost/ph-panel/core/internal/repo"

// UseUserReader lets installer tests simulate a user removed after account lookup.
func (h *Handler) UseUserReader(db repo.DBTX) { h.users = repo.NewUserRepo(db) }
