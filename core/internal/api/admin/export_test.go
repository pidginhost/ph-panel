package admin

import (
	"context"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// WithApplyDialer routes the handler's agent pushes through dial so tests
// can stand in for the agents.
func (h *Handler) WithApplyDialer(dial service.AgentDialer) *Handler {
	h.applyPusher.WithDialer(dial)
	return h
}

func (h *Handler) WithAccountDB(db repo.DBTX) {
	h.accounts = repo.NewAccountRepo(db)
}

// WithNameserverLookup replaces the A/AAAA resolver behind the
// nameserver warnings.
func (h *Handler) WithNameserverLookup(lookup nameserverLookup) *Handler {
	h.nsLookup = lookup
	return h
}

// WithCAAReconcile replaces the pass that republishes every zone's CAA
// records after an issuer change.
func (h *Handler) WithCAAReconcile(fn func(ctx context.Context) error) *Handler {
	h.caaReconcile = fn
	return h
}
