// Package pref is the Postgres-backed store for the webmail_pref table.
//
// Each row is a tenant-scoped key/value pair where value is opaque JSON
// supplied by the frontend (display.density, keyboard bindings, etc.).
// The repo only validates the tenant boundary; the JSON shape is the
// caller's responsibility. Bulk Get and Set keep the http layer's pref.get
// and pref.set RPC methods single-roundtrip.
package pref

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReservedKeySavedSearches is the canonical webmail_pref key Phase 2
// saved searches live under. SavedSearch/{get,set} owns reads + writes
// to it; the generic Pref/set handler refuses to touch this key so a
// hostile (or buggy) SPA cannot bypass the saved-search validation +
// 50-entry cap by writing the raw blob through the preference RPC.
const ReservedKeySavedSearches = "search.saved_searches"

// IsReservedKey reports whether a generic Pref/set caller is forbidden
// from writing the given key directly. HTTP callers must run normal key
// shape validation before this check so malformed reserved-like keys
// are reported as invalid keys, not as reserved keys. The reserved list
// lives next to the pref store rather than in the handler so future
// reserved keys all flow through the same gate.
func IsReservedKey(key string) bool {
	switch key {
	case ReservedKeySavedSearches:
		return true
	default:
		return false
	}
}

// savedSearchLockNamespace is mixed into the pg_advisory_xact_lock key
// used for serializing same-account saved-search writes. Picked once
// and frozen; changing it during a deploy lets old and new transactions
// use different locks for the same account until the old code drains.
const savedSearchLockNamespace = "WSCS" // webmail saved-search

// ErrInvalidAccountID is returned when a tenant-scoped call receives
// uuid.Nil for the email account id. Boundary check; bad input must not
// reach the SQL layer where it would otherwise scan every webmail_pref
// row whose email_account_id happens to be the all-zero UUID.
var ErrInvalidAccountID = errors.New("pref: invalid account id")

// Repo is the Postgres-backed store for webmail_pref rows. All reads and
// writes are scoped by email_account_id; there is no cross-tenant lookup.
type Repo struct{ pool *pgxpool.Pool }

// NewRepo constructs a Repo bound to the given pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

// Get returns the requested preference rows as a key->value map. A nil or
// empty keys slice returns every preference row for the account; a populated
// keys slice returns only those keys and silently drops unknown keys.
func (r *Repo) Get(ctx context.Context, accountID uuid.UUID, keys []string) (map[string]json.RawMessage, error) {
	if accountID == uuid.Nil {
		return nil, ErrInvalidAccountID
	}
	var filter any
	if len(keys) > 0 {
		filter = keys
	}
	rows, err := r.pool.Query(ctx, `
		SELECT key, value
		FROM webmail_pref
		WHERE email_account_id = $1
		  AND ($2::text[] IS NULL OR key = ANY($2::text[]))`,
		accountID, filter)
	if err != nil {
		return nil, fmt.Errorf("pref: query rows: %w", err)
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("pref: scan row: %w", err)
		}
		out[k] = append(json.RawMessage(nil), v...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pref: iterate rows: %w", err)
	}
	return out, nil
}

// UpdateSavedSearches applies fn to the current saved-searches JSON
// payload under a serialized transaction. It is the locked-update
// seam SavedSearch/{get,set} use; raw Pref/get + Pref/set cannot
// achieve this safely because two browser tabs can interleave a
// classic read-modify-write and lose updates.
//
// The function takes the current stored JSON (nil when the row does
// not yet exist) and returns the new JSON to persist. Returning a
// (nil, nil) pair commits a no-op; returning an error aborts the
// transaction without writing.
//
// Concurrency model:
//   - pg_advisory_xact_lock(lock_key_hi, lock_key_lo)
//     serializes every concurrent UpdateSavedSearches for the same
//     account inside one Postgres backend, even when the row does
//     not yet exist (SELECT ... FOR UPDATE cannot lock a missing
//     row).
//   - SELECT ... FOR UPDATE on the present row blocks any other
//     transaction that wants to write the same row even outside the
//     advisory lock window (e.g. a buggy direct UPDATE).
//   - Both locks release on COMMIT / ROLLBACK; nothing leaks across
//     transactions.
func (r *Repo) UpdateSavedSearches(
	ctx context.Context,
	accountID uuid.UUID,
	ownerEmail string,
	fn func(current []byte) ([]byte, error),
) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	if fn == nil {
		return fmt.Errorf("pref: UpdateSavedSearches requires a non-nil fn")
	}

	// pg_advisory_xact_lock takes two int32s here. Hashing the full
	// account UUID with a saved-search namespace gives this code path
	// a 64-bit collision space while still using Postgres' two-key
	// advisory-lock form.
	hi, lo := advisoryLockKey(accountID)

	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, hi, lo); err != nil {
			return fmt.Errorf("acquire advisory lock: %w", err)
		}
		var current []byte
		row := tx.QueryRow(ctx, `
			SELECT value
			FROM webmail_pref
			WHERE email_account_id = $1 AND key = $2
			FOR UPDATE`,
			accountID, ReservedKeySavedSearches)
		err := row.Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read saved searches: %w", err)
		}
		next, err := fn(current)
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO webmail_pref (email_account_id, owner_email, key, value)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (email_account_id, key)
			DO UPDATE SET owner_email = EXCLUDED.owner_email, value = EXCLUDED.value, updated_at = now()`,
			accountID, ownerEmail, ReservedKeySavedSearches, next); err != nil {
			return fmt.Errorf("persist saved searches: %w", err)
		}
		return nil
	})
}

// advisoryLockKey derives a stable namespaced (hi, lo) pair from the
// full UUID. The pair feeds pg_advisory_xact_lock(int4, int4).
func advisoryLockKey(accountID uuid.UUID) (int32, int32) {
	material := make([]byte, 0, len(savedSearchLockNamespace)+len(accountID))
	material = append(material, savedSearchLockNamespace...)
	material = append(material, accountID[:]...)
	sum := sha256.Sum256(material)
	// #nosec G115 -- PostgreSQL advisory lock halves are signed int32 values; reinterpreting digest bits is intentional.
	hi := int32(binary.BigEndian.Uint32(sum[0:4]))
	// #nosec G115 -- PostgreSQL advisory lock halves are signed int32 values; reinterpreting digest bits is intentional.
	lo := int32(binary.BigEndian.Uint32(sum[4:8]))
	return hi, lo
}

// Set upserts the given key/value pairs in a single transaction. An empty
// values map is treated as a committed no-op.
func (r *Repo) Set(ctx context.Context, accountID uuid.UUID, ownerEmail string, values map[string]json.RawMessage) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		for _, k := range keys {
			v := values[k]
			if _, err := tx.Exec(ctx, `
				INSERT INTO webmail_pref (email_account_id, owner_email, key, value)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (email_account_id, key)
				DO UPDATE SET owner_email = EXCLUDED.owner_email, value = EXCLUDED.value, updated_at = now()`,
				accountID, ownerEmail, k, []byte(v)); err != nil {
				return fmt.Errorf("upsert key %q: %w", k, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("pref: set values: %w", err)
	}
	return nil
}
