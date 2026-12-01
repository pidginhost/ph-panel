package reseller

import (
	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/phpanel/core/internal/api/cpanelmig"
	"github.com/pidginhost/phpanel/core/internal/cpanel"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// WithAgentDial supplies the mTLS client config the migration routes dial
// destination nodes with, to release a staging slot on cancel or delete.
// Without it a cancel still cancels; the node reclaims the slot on its own
// sweep and the miss is logged.
func (h *Handler) WithAgentDial(nodeTLS *agentclient.NodeTLS) *Handler {
	h.cpanelMigrations = h.newCpanelMigrationHandler(service.NewApplyChangePusher(h.db, nil, nodeTLS))
	return h
}

func (h *Handler) newCpanelMigrationHandler(pusher *service.ApplyChangePusher) *cpanelmig.Handler {
	return cpanelmig.New(cpanelmig.Deps{
		Jobs:    repo.NewCpanelMigrationRepo(h.db),
		Service: cpanel.NewMigrationServiceFromDB(h.db, h.encKeyring, pusher),
		Users:   h.users,
		Plans:   h.plans,
		Nodes:   repo.NewNodeRepo(h.db),
		Audit:   h.audit,
	})
}

// cpanelMigrationRoutes mounts the reseller half of the cPanel import API.
// The routes read the caller's identity from the request, so a reseller here
// can only ever act for themselves.
func (h *Handler) cpanelMigrationRoutes(r chi.Router) {
	h.cpanelMigrations.Routes(r)
}

// ArchiveRoutes mounts the cPanel archive upload. The router mounts it apart
// from Routes so the upload's slices stay outside the mutation limit.
func (h *Handler) ArchiveRoutes(r chi.Router) {
	h.cpanelMigrations.ArchiveRoutes(r)
}
