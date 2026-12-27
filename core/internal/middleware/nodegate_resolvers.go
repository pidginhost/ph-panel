package middleware

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AccountLookup is the narrow DB interface NodeIDFromAccountURL
// needs. *sql.DB satisfies it; tests can stub with an in-memory impl.
type AccountLookup interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// NodeIDFromAccountURL builds a resolver for routes where the URL
// carries an account identifier — e.g., /admin/accounts/{id}/domains
// or /account/domains (where the authenticated caller's account is
// implicit and surfaced via a separate resolver). The paramName
// argument is the chi URL parameter holding the account id.
//
// Lookup is a single indexed query; with the accounts table's PK
// index this is a sub-millisecond read and paid only on mutating
// requests (the middleware is opted in per route group).
//
// Returns ErrNodeGateSkip for accounts that are not bound to a node
// (legacy/in-migration records with node_id IS NULL) — those
// predate the new agent model and do not support the write gate.
func NodeIDFromAccountURL(db AccountLookup, paramName string) NodeResolver {
	return func(r *http.Request) (uuid.UUID, error) {
		raw := chi.URLParam(r, paramName)
		if raw == "" {
			return uuid.Nil, fmt.Errorf("missing URL param %q", paramName)
		}
		accountID, err := uuid.Parse(raw)
		if err != nil {
			return uuid.Nil, fmt.Errorf("invalid account id %q", raw)
		}
		var nodeID uuid.NullUUID
		err = db.QueryRowContext(r.Context(),
			`SELECT node_id FROM accounts WHERE id = $1`, accountID,
		).Scan(&nodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, fmt.Errorf("account %s not found", accountID)
		}
		if err != nil {
			return uuid.Nil, fmt.Errorf("account lookup: %w", err)
		}
		if !nodeID.Valid {
			return uuid.Nil, ErrNodeGateSkip
		}
		return nodeID.UUID, nil
	}
}

// NodeIDFromAccountURLOrSkip is like NodeIDFromAccountURL but treats
// every "not an account id" condition as a skip instead of an error:
// missing URL param, malformed UUID, and unknown id all land on
// ErrNodeGateSkip. Designed for subrouter-wide wiring where the same
// {id} may address non-account resources (plans, nodes, resellers) —
// those paths must fall through rather than returning 400.
//
// The strict NodeIDFromAccountURL is still the right choice for a
// specific account-only endpoint where an unknown id IS a client
// error worth surfacing immediately.
func NodeIDFromAccountURLOrSkip(db AccountLookup, paramName string) NodeResolver {
	return func(r *http.Request) (uuid.UUID, error) {
		raw := chi.URLParam(r, paramName)
		if raw == "" {
			return uuid.Nil, ErrNodeGateSkip
		}
		accountID, err := uuid.Parse(raw)
		if err != nil {
			return uuid.Nil, ErrNodeGateSkip
		}
		var nodeID uuid.NullUUID
		// Both "row found, node_id NULL" and "row not found" return
		// ErrNodeGateSkip. Accepting the small timing difference is
		// deliberate: this resolver only fires on authenticated,
		// role-gated admin/reseller paths where the caller already has
		// broad read access — the leak (is-this-uuid-an-account) is
		// strictly less than what /api/admin/accounts/{id} returns to
		// the same caller. Adding artificial latency would slow every
		// legitimate request without raising the bar against any real
		// adversary.
		err = db.QueryRowContext(r.Context(),
			`SELECT node_id FROM accounts WHERE id = $1`, accountID,
		).Scan(&nodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, ErrNodeGateSkip
		}
		if err != nil {
			return uuid.Nil, fmt.Errorf("account lookup: %w", err)
		}
		if !nodeID.Valid {
			return uuid.Nil, ErrNodeGateSkip
		}
		return nodeID.UUID, nil
	}
}

// NodeIDFromAccountCtx resolves the node from the account id placed
// in context by the AccountScope middleware. Used by the /api/account
// route group where the authenticated caller's account is implicit
// (there is no {id} in the URL — it comes from the JWT / API token).
// Unauthenticated paths or owner/reseller traversals that leave the
// account context unset skip the gate silently — they either have no
// node to target, or they target multiple.
func NodeIDFromAccountCtx(db AccountLookup) NodeResolver {
	return func(r *http.Request) (uuid.UUID, error) {
		// Dedicated site creation commits a placeholder in the panel. The
		// node can receive it on resync after a heartbeat gap.
		if r.Method == http.MethodPost && r.URL.Path == "/api/account/domains" && AccountKindFromCtx(r.Context()) == models.KindStatic {
			return uuid.Nil, ErrNodeGateSkip
		}
		// The choice of earlier versions is stored in the panel, and the node
		// confirms it once it is back.
		if r.Method == http.MethodPut && r.URL.Path == "/api/account/static-revisions" {
			return uuid.Nil, ErrNodeGateSkip
		}
		acctID := AccountIDFromCtx(r.Context())
		if acctID == uuid.Nil {
			return uuid.Nil, ErrNodeGateSkip
		}
		var nodeID uuid.NullUUID
		err := db.QueryRowContext(r.Context(),
			`SELECT node_id FROM accounts WHERE id = $1`, acctID,
		).Scan(&nodeID)
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.Nil, ErrNodeGateSkip
		}
		if err != nil {
			return uuid.Nil, fmt.Errorf("account lookup: %w", err)
		}
		if !nodeID.Valid {
			return uuid.Nil, ErrNodeGateSkip
		}
		return nodeID.UUID, nil
	}
}

// ResolverChain runs the supplied resolvers in order and returns the
// first concrete (non-Nil, non-skip) node id. A hard error from any
// resolver short-circuits the chain so clients see the most precise
// failure. An all-skip / all-Nil walk is itself a skip, letting the
// middleware pass the request through.
//
// Typical use is composing a subrouter-wide gate:
//
//	NodeGate(NodeGateConfig{
//	    Resolver: ResolverChain(
//	        NodeIDFromAccountURLOrSkip(db, "id"), // account-scoped routes
//	        NodeIDFromBody("node_id"),            // create-account routes
//	    ),
//	    ...
//	})
func ResolverChain(resolvers ...NodeResolver) NodeResolver {
	return func(r *http.Request) (uuid.UUID, error) {
		for _, resolver := range resolvers {
			id, err := resolver(r)
			if errors.Is(err, ErrNodeGateSkip) {
				continue
			}
			if err != nil {
				return uuid.Nil, err
			}
			if id == uuid.Nil {
				continue
			}
			return id, nil
		}
		return uuid.Nil, ErrNodeGateSkip
	}
}

// maxGatedBodyBytes bounds the body NodeIDFromBody reads. The read happens
// before any handler can bound it, so without a cap one authenticated request
// holds as much panel memory as it sends. Every admin and reseller mutation
// behind the gate is a JSON document far below this; the cPanel archive
// upload, the one bulk body, is mounted outside the gate.
const maxGatedBodyBytes = 1 << 20

// ErrNodeGateBodyTooLarge reports a gated request body over the cap.
// NodeGate answers it with 413.
var ErrNodeGateBodyTooLarge = errors.New("request body too large")

// NodeIDFromBody builds a resolver for routes that create a new
// account (or similar) and carry the target node_id as a field in
// the JSON request body. The field argument is the JSON key name
// (typically "node_id"). The body is consumed and restored via a
// TeeReader-style restore so the downstream handler still reads its
// own JSON normally — without this, the handler would see an empty
// body.
//
// Skips the gate (ErrNodeGateSkip) when the field is absent or
// empty; fleet-wide calls that don't target a specific node should
// not be rejected here.
func NodeIDFromBody(field string) NodeResolver {
	return func(r *http.Request) (uuid.UUID, error) {
		if r.Body == nil {
			return uuid.Nil, ErrNodeGateSkip
		}
		buf, err := io.ReadAll(io.LimitReader(r.Body, maxGatedBodyBytes+1))
		if err != nil {
			return uuid.Nil, fmt.Errorf("read body: %w", err)
		}
		if len(buf) > maxGatedBodyBytes {
			return uuid.Nil, ErrNodeGateBodyTooLarge
		}
		// Restore body for downstream handlers.
		r.Body = io.NopCloser(bytes.NewReader(buf))

		if len(buf) == 0 {
			return uuid.Nil, ErrNodeGateSkip
		}
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(buf, &envelope); err != nil {
			// Malformed body is not our concern — the handler will
			// reject it with its own validation error. Skip the gate.
			return uuid.Nil, ErrNodeGateSkip
		}
		raw, ok := envelope[field]
		if !ok {
			return uuid.Nil, ErrNodeGateSkip
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || s == "" {
			return uuid.Nil, ErrNodeGateSkip
		}
		id, err := uuid.Parse(s)
		if err != nil {
			return uuid.Nil, fmt.Errorf("invalid %s: %w", field, err)
		}
		return id, nil
	}
}
