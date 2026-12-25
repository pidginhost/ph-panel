// Package impersonation mints and consumes one-time codes that carry an
// impersonation grant across the panel's two web origins. The admin SPA
// (owner/reseller) and the account SPA (tenant) are served on separate
// origins, so a token minted in one cannot be read from the other's
// localStorage. Instead the impersonate endpoints mint a short-lived,
// single-use code; the operator's browser is redirected to the account
// SPA, which exchanges the code for the impersonated session. Only the
// actor and target identities are persisted under the code — never a
// token — and the code is burned on first use.
package impersonation

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
)

// DefaultTTL is the lifetime of a handoff code. It only has to cover a
// single cross-origin redirect plus the exchange call, so it is kept
// deliberately short to minimise the window in which a leaked code is
// useful.
const DefaultTTL = 60 * time.Second

// Store is the subset of the Redis store the handoff needs. Create
// persists payload under code for ttl; Consume atomically returns and
// deletes it (single-use), yielding (nil, nil) when the code is unknown,
// expired, or already consumed.
type Store interface {
	CreateImpersonationHandoff(ctx context.Context, code string, payload []byte, ttl time.Duration) error
	ConsumeImpersonationHandoff(ctx context.Context, code string) ([]byte, error)
}

// grant is the payload stored under a handoff code. No token is kept at
// rest: the exchange endpoint re-loads the target user and mints a fresh
// session, so a compromised store yields identities, not credentials.
type grant struct {
	Actor    auth.Actor `json:"actor"`
	TargetID uuid.UUID  `json:"target_id"`
}

// Create mints a single-use handoff code authorising actor to assume
// target's identity. The returned code is the capability handed to the
// browser; the store keeps only its hash (see the Store implementation).
func Create(ctx context.Context, store Store, actor auth.Actor, targetID uuid.UUID, ttl time.Duration) (string, error) {
	code, err := generateCode()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(grant{Actor: actor, TargetID: targetID})
	if err != nil {
		return "", fmt.Errorf("impersonation: marshal grant: %w", err)
	}
	if err := store.CreateImpersonationHandoff(ctx, code, body, ttl); err != nil {
		return "", fmt.Errorf("impersonation: store handoff: %w", err)
	}
	return code, nil
}

// Consume validates and burns a handoff code, returning the actor and
// target it authorised. ok is false (with no error) when the code is
// empty, unknown, expired, or already used.
func Consume(ctx context.Context, store Store, code string) (actor auth.Actor, targetID uuid.UUID, ok bool, err error) {
	if code == "" {
		return auth.Actor{}, uuid.Nil, false, nil
	}
	body, err := store.ConsumeImpersonationHandoff(ctx, code)
	if err != nil {
		return auth.Actor{}, uuid.Nil, false, fmt.Errorf("impersonation: consume handoff: %w", err)
	}
	if body == nil {
		return auth.Actor{}, uuid.Nil, false, nil
	}
	var g grant
	if err := json.Unmarshal(body, &g); err != nil {
		return auth.Actor{}, uuid.Nil, false, fmt.Errorf("impersonation: unmarshal grant: %w", err)
	}
	return g.Actor, g.TargetID, g.Actor.UserID != uuid.Nil, nil
}

// generateCode returns 32 cryptographically-random bytes encoded as
// unpadded base64url (43 chars, URL-safe so it survives a query param).
func generateCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("impersonation: generate code: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
