// Package middleware also hosts the write-gate middleware that
// refuses mutations targeted at an offline node. See NodeGate below
// for the design notes.
package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
)

// NodeResolver extracts the target node_id from an incoming request.
// Different routes need different strategies — an /accounts/{id}/...
// path looks up the account's node_id; a body field carries it for
// account-creation calls; node-scoped endpoints read it from the URL
// directly — so the middleware is parameterised on a resolver.
//
// A zero uuid with nil error means "no node to check": the
// middleware lets the request pass through. That case covers
// fleet-wide operations that legitimately touch no single node. A
// non-nil error aborts the request with 400 because resolution
// failed for a reason the handler cannot know how to recover from
// (account not found, malformed body, etc.).
//
// Callers return ErrNodeGateSkip to explicitly opt a request out of
// the check — useful for the rare handler that knows it will touch
// multiple nodes and wants to gate each one itself.
type NodeResolver func(r *http.Request) (uuid.UUID, error)

// ErrNodeGateSkip signals that the handler has domain knowledge the
// middleware lacks and the gate should pass through without checking.
var ErrNodeGateSkip = errors.New("nodegate: skip")

// isReadMethod reports whether the HTTP method is safe for the gate
// to bypass. Limited to the RFC-9110 "safe" methods plus OPTIONS; we
// do not include TRACE because we don't serve it.
func isReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// NodeHealthReader is the narrow interface used by the middleware to
// consult node health. Matches repo.NodeHealthRepo.IsFresh so the
// real repo drops in directly, while tests can substitute a stub
// without a live database.
type NodeHealthReader interface {
	IsFresh(ctx context.Context, nodeID uuid.UUID, window time.Duration) (bool, error)
}

// NodeGateConfig bundles the middleware's dependencies.
type NodeGateConfig struct {
	// Resolver extracts the target node_id. Required.
	Resolver NodeResolver

	// Health is the health-lookup source. Required.
	Health NodeHealthReader

	// Window is how old the last heartbeat can be before the gate
	// refuses the request. Must be positive; 30 seconds is the
	// default in Config.HeartbeatStaleAfter.
	Window time.Duration

	// Logger is optional; nil falls back to slog.Default().
	Logger *slog.Logger
}

// NodeGate returns a chi-compatible middleware that consults the
// resolver for each request, looks up the target node's latest
// heartbeat, and refuses the request with 503 Service Unavailable
// when the node is offline. A Retry-After header carrying the
// staleness window lets clients back off intelligently.
//
// The middleware deliberately does NOT try to reach the agent on
// demand — it trusts the heartbeat record because the heartbeat
// cadence is short (15s default) and reaching-over-RPC adds latency
// to every user write, which would hurt UX on the happy path for
// rare benefit on the sad path.
func NodeGate(cfg NodeGateConfig) (func(http.Handler) http.Handler, error) {
	if cfg.Resolver == nil {
		return nil, errors.New("nodegate: Resolver is required")
	}
	if cfg.Health == nil {
		return nil, errors.New("nodegate: Health is required")
	}
	if cfg.Window <= 0 {
		return nil, fmt.Errorf("nodegate: Window must be positive, got %s", cfg.Window)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The gate is explicitly a WRITE gate — reads still work
			// when the agent is offline because they touch only the
			// panel's own DB. Gating GETs would break read-only UIs
			// during a node outage, which is worse UX than allowing
			// the user to inspect state they cannot currently mutate.
			if isReadMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}

			nodeID, err := cfg.Resolver(r)
			switch {
			case errors.Is(err, ErrNodeGateSkip):
				next.ServeHTTP(w, r)
				return
			case errors.Is(err, ErrNodeGateBodyTooLarge):
				httputil.RespondError(w, http.StatusRequestEntityTooLarge, "request_body_too_large")
				return
			case err != nil:
				httputil.RespondError(w, http.StatusBadRequest, err.Error())
				return
			case nodeID == uuid.Nil:
				// Resolver explicitly said "no node to check" — this
				// is a fleet-wide or stateless request.
				next.ServeHTTP(w, r)
				return
			}

			fresh, err := cfg.Health.IsFresh(r.Context(), nodeID, cfg.Window)
			if err != nil {
				logger.Error("nodegate health lookup failed",
					"node_id", nodeID, "error", err)
				httputil.RespondError(w, http.StatusInternalServerError,
					"node health lookup failed")
				return
			}
			if !fresh {
				w.Header().Set("Retry-After", strconv.Itoa(int(cfg.Window.Seconds())))
				logger.Warn("nodegate refusing write to offline node",
					"node_id", nodeID, "path", r.URL.Path)
				httputil.RespondError(w, http.StatusServiceUnavailable,
					"target node is offline")
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}
