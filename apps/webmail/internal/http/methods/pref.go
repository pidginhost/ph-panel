package methods

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// PrefRepo is the narrow surface Pref/* method handlers consume. The
// production *pref.Repo satisfies it directly; the interface keeps
// tests lean and pins the tenant-scoped contract.
type PrefRepo interface {
	Get(ctx context.Context, accountID uuid.UUID, keys []string) (map[string]json.RawMessage, error)
	Set(ctx context.Context, accountID uuid.UUID, ownerEmail string, values map[string]json.RawMessage) error
	UpdateSavedSearches(ctx context.Context, accountID uuid.UUID, ownerEmail string, fn func(current []byte) ([]byte, error)) error
}

// Compile-time check that the production *pref.Repo satisfies the
// narrow PrefRepo surface the handlers expect.
var _ PrefRepo = (*pref.Repo)(nil)

// PrefGetIn is the JMAP-shape Pref/get arguments. An empty Keys slice
// returns every preference for the mailbox; a populated slice returns
// only those keys (unknown keys are silently dropped, matching the
// pref.Repo contract).
type PrefGetIn struct {
	Keys []string `json:"keys"`
}

// PrefGetOut is the JMAP-shape Pref/get response. Values is always
// present (possibly empty) so the SPA can rely on the field's shape.
type PrefGetOut struct {
	Values map[string]json.RawMessage `json:"values"`
}

// PrefGet returns the Pref/get dispatcher handler. The handler rejects
// missing sessions and uuid.Nil account ids before reading any row.
func PrefGet(repo PrefRepo) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if repo == nil {
			return nil, internalProblem("Pref/get is not wired")
		}
		var in PrefGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Pref/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		if bad, ok := firstInvalidPrefKeyInList(in.Keys); !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Pref/get rejected an invalid key",
				Status: 400,
				Detail: bad,
			}
		}
		got, err := repo.Get(ctx, s.EmailAccountID, in.Keys)
		if err != nil {
			if errors.Is(err, pref.ErrInvalidAccountID) {
				return nil, internalProblem("session has no account id")
			}
			return nil, internalProblem("could not read preferences")
		}
		if got == nil {
			got = map[string]json.RawMessage{}
		}
		return PrefGetOut{Values: got}, nil
	}
}

// PrefSetIn is the JMAP-shape Pref/set arguments. Values is a flat
// key->raw-JSON map; the repo upserts every entry inside one
// transaction so partial state never lands.
type PrefSetIn struct {
	Values map[string]json.RawMessage `json:"values"`
}

// PrefSetOut is the JMAP-shape Pref/set response. Ok=true means the
// transaction committed; the SPA can use this as the trigger to refresh
// its local cache from Pref/get.
type PrefSetOut struct {
	OK bool `json:"ok"`
}

// PrefSet returns the Pref/set dispatcher handler. Keys are validated
// up-front (non-empty, no control characters) before any row is written
// so a bad key cannot land in the table and confuse later Get calls.
// The whole subop is wrapped in defer/recover so a panicking repo cannot
// surface as a raw goroutine crash.
func PrefSet(repo PrefRepo) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (out any, err error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if repo == nil {
			return nil, internalProblem("Pref/set is not wired")
		}
		defer func() {
			if r := recover(); r != nil {
				out = nil
				err = internalProblem("Pref/set panicked")
			}
		}()
		var in PrefSetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed Pref/set arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		if bad, ok := firstInvalidPrefKey(in.Values); !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Pref/set rejected an invalid key",
				Status: 400,
				Detail: bad,
			}
		}
		if bad, ok := firstReservedPrefKey(in.Values); !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Pref/set cannot write reserved key",
				Status: 400,
				Detail: bad,
			}
		}
		if bad, ok := firstInvalidPrefValue(in.Values); !ok {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "Pref/set rejected an invalid value",
				Status: 400,
				Detail: bad,
			}
		}
		if err := repo.Set(ctx, s.EmailAccountID, s.OwnerEmail, in.Values); err != nil {
			if errors.Is(err, pref.ErrInvalidAccountID) {
				return nil, internalProblem("session has no account id")
			}
			return nil, internalProblem("could not write preferences")
		}
		return PrefSetOut{OK: true}, nil
	}
}

// firstInvalidPrefKey returns the first key that fails the closed
// allowlist of acceptable characters. We allow letters, digits,
// dot, dash, underscore so SPA-namespaced keys ("display.density")
// keep working, but reject anything that could break a UI cache key.
func firstInvalidPrefKey(values map[string]json.RawMessage) (string, bool) {
	for _, key := range sortedKeys(values) {
		if !validPrefKey(key) {
			return key, false
		}
	}
	return "", true
}

func firstInvalidPrefKeyInList(keys []string) (string, bool) {
	for _, key := range keys {
		if !validPrefKey(key) {
			return key, false
		}
	}
	return "", true
}

// firstReservedPrefKey rejects any Pref/set write to a reserved key.
// Reserved keys have dedicated RPC methods that enforce the right
// schema + invariants; routing them through the generic key/value
// path would lose those guards.
func firstReservedPrefKey(values map[string]json.RawMessage) (string, bool) {
	for _, key := range sortedKeys(values) {
		if pref.IsReservedKey(key) {
			return key, false
		}
	}
	return "", true
}

func validPrefKey(key string) bool {
	const maxPrefKeyLen = 128
	if key == "" {
		return false
	}
	if len(key) > maxPrefKeyLen {
		return false
	}
	for _, r := range key {
		if r == '.' || r == '-' || r == '_' ||
			(r >= '0' && r <= '9') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z') {
			continue
		}
		return false
	}
	return true
}

// firstInvalidPrefValue rejects values that are not syntactically valid
// JSON. Anything else is opaque to the server; the SPA owns the schema
// of each preference row.
func firstInvalidPrefValue(values map[string]json.RawMessage) (string, bool) {
	const maxPrefValueBytes = 64 * 1024
	for _, key := range sortedKeys(values) {
		v := values[key]
		if len(v) == 0 {
			return key, false
		}
		if len(v) > maxPrefValueBytes {
			return key, false
		}
		trimmed := strings.TrimSpace(string(v))
		if trimmed == "" {
			return key, false
		}
		if !json.Valid(v) {
			return key, false
		}
	}
	return "", true
}
