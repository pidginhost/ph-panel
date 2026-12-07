// Package methods owns the JMAP-envelope RPC handlers the dispatcher in
// http/rpc.go routes to. Each handler resolves its own DTO from
// json.RawMessage, calls into the relevant domain service, and returns a
// value the dispatcher can marshal -- per-call failures come back as a
// *http.Problem so the dispatcher surfaces a meaningful problem type.
//
// This file re-exports the session-from-context accessor so handlers use
// the same authenticated session value as the HTTP middleware.
package methods

import (
	"context"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// SessionFromContext returns the authenticated session stamped onto ctx
// by the webmail HTTP SessionMiddleware.
func SessionFromContext(ctx context.Context) (session.Session, bool) {
	return wmhttp.SessionFromContext(ctx)
}
