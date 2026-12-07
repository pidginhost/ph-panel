package admin

import (
	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/core/internal/api/cpanelmig"
	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func (h *Handler) newCpanelMigrationHandler() *cpanelmig.Handler {
	return cpanelmig.New(cpanelmig.Deps{
		Jobs:    repo.NewCpanelMigrationRepo(h.db),
		Service: cpanel.NewMigrationServiceFromDB(h.db, h.encKeyring, h.applyPusher),
		Users:   h.users,
		Plans:   h.plans,
		Nodes:   h.nodes,
		Audit:   h.audit,
	})
}

// cpanelMigrationRoutes mounts the owner half of the cPanel import API. It is
// the same handler set the reseller mount serves; an owner is separated from a
// reseller only by the role on the request, which is what lets an owner name
// another operator as the imported account's owner.
func (h *Handler) cpanelMigrationRoutes(r chi.Router) {
	h.cpanelMigrations.Routes(r)
}

// ArchiveRoutes mounts the cPanel archive upload. The router mounts it apart
// from Routes so the upload's slices stay outside the mutation limit.
func (h *Handler) ArchiveRoutes(r chi.Router) {
	h.cpanelMigrations.ArchiveRoutes(r)
}
