package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RecipientHit is one row from webmail_recipient_index shaped for the
// composer's Recipient/lookup RPC. The handler maps these into the
// wire-level RecipientSuggestionWire payload.
type RecipientHit struct {
	AccountID   uuid.UUID
	EmailLower  string
	DisplayName string
	HitCount    int64
	LastSeenAt  time.Time
}

// ContactHit is one row from webmail_contact_index shaped for the
// composer's Contact/query RPC. EmailsLower mirrors the JSONB array
// stored alongside the row.
type ContactHit struct {
	AccountID       uuid.UUID
	AddressbookSlug string
	ResourceName    string
	UID             string
	ETag            string
	FormattedName   string
	PrimaryEmail    string
	EmailsLower     []string
	UpdatedAt       time.Time
}

// Reader is the read-side surface the composer's Recipient/lookup +
// Contact/query handlers consume in the agent-only path. The methods
// package wires a *PGStore (which satisfies Store + Reader).
//
// Both methods are read-only and stateless: callers may share a
// single Reader across goroutines.
type Reader interface {
	RecipientLookup(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]RecipientHit, error)
	ContactQuery(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]ContactHit, error)
}

// recipientLookupCap defends Postgres against an SPA bug or an admin
// curl that asks for unbounded rows. The composer dropdown caps at
// 20 results in the wire today; 200 leaves headroom for power-user
// flows without letting a single query stream a whole account's
// recipient history.
const recipientLookupCap = 200

// contactQueryCap matches recipientLookupCap. Contact/query is the
// trigram-backed composer search, not a full addressbook dump.
const contactQueryCap = 200

const (
	maxSearchRunes        = 100
	minTrigramSearchRunes = 3
)

// normaliseQuery lower-cases + trims a composer query string. We
// keep the body verbatim other than that (no removal of @ or .) so
// the trigram index sees the same shape the SPA typed. Extremely
// long search strings are capped before they reach Postgres so a
// caller cannot force oversized LIKE patterns through the index.
func normaliseQuery(raw string) string {
	q := strings.ToLower(strings.TrimSpace(raw))
	if utf8.RuneCountInString(q) <= maxSearchRunes {
		return q
	}
	var b strings.Builder
	runes := 0
	for _, r := range q {
		if runes >= maxSearchRunes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	return b.String()
}

// effectiveLimit clamps the caller's limit into [1, cap]. A zero or
// negative limit collapses to cap so a forgotten field still returns
// rows rather than the empty list.
func effectiveLimit(limit, cap int) int {
	if cap <= 0 {
		cap = 1
	}
	if limit <= 0 || limit > cap {
		return cap
	}
	return limit
}

// RecipientLookup implements the Reader.RecipientLookup contract on
// PGStore. The query rules:
//
//   - Empty query → highest hit_count first, ties broken by recency.
//     Drives the composer's "your recent recipients" initial state.
//   - Non-empty query → substring match against email_lower OR
//     lower(display_name) once the query has at least one trigram.
//     One- and two-rune queries use prefix matching so Postgres can
//     use the short-query prefix indexes from 000090 instead of
//     scanning the account.
//
// The pg_trgm GIN indexes from 000090 satisfy the three-rune-and-up
// LIKE branches; the prefix indexes cover shorter searches, and the
// (account_id, hit_count DESC, last_seen_at DESC) covering index
// services the rank-only branch off-heap.
func (s *PGStore) RecipientLookup(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]RecipientHit, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("index: PGStore not initialised")
	}
	if accountID == uuid.Nil {
		return nil, errors.New("index: RecipientLookup requires account_id")
	}
	n := effectiveLimit(limit, recipientLookupCap)
	q := normaliseQuery(query)

	var (
		rows pgx.Rows
		err  error
	)
	if q == "" {
		rows, err = s.pool.Query(ctx, `
			SELECT account_id, email_lower, display_name, hit_count, last_seen_at
			  FROM webmail_recipient_index
			 WHERE account_id = $1
			 ORDER BY hit_count DESC, last_seen_at DESC, email_lower ASC
			 LIMIT $2`,
			accountID, n,
		)
	} else {
		like := indexedLikePattern(q)
		rows, err = s.pool.Query(ctx, `
			SELECT account_id, email_lower, display_name, hit_count, last_seen_at
			  FROM webmail_recipient_index
			 WHERE account_id = $1
			   AND (email_lower LIKE $2 ESCAPE '\'
			        OR lower(display_name) LIKE $2 ESCAPE '\')
			 ORDER BY hit_count DESC, last_seen_at DESC, email_lower ASC
			 LIMIT $3`,
			accountID, like, n,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("index: recipient lookup: %w", err)
	}
	defer rows.Close()

	out := make([]RecipientHit, 0, n)
	for rows.Next() {
		var hit RecipientHit
		if err := rows.Scan(&hit.AccountID, &hit.EmailLower, &hit.DisplayName, &hit.HitCount, &hit.LastSeenAt); err != nil {
			return nil, fmt.Errorf("index: scan recipient hit: %w", err)
		}
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("index: iterate recipient hits: %w", err)
	}
	return out, nil
}

// ContactQuery implements Reader.ContactQuery on PGStore. The match
// rule is the union of three lower-cased tests using the same
// one/two-rune prefix and three-rune-and-up substring pattern as
// RecipientLookup:
//
//   - lower(formatted_name) LIKE query-pattern
//   - lower(primary_email) LIKE query-pattern
//   - any element of emails_lower (JSONB array of lower-cased strings)
//     matches query-pattern
//
// Rows are deduplicated on the (account_id, addressbook_slug,
// resource_name) primary key. An empty query returns the most recently
// updated contacts so the composer can preview the address book
// before the user types. Same UX as the legacy Phase 5 list, but
// account-scoped because the agent-side index does not project
// addressbook ids.
func (s *PGStore) ContactQuery(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]ContactHit, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("index: PGStore not initialised")
	}
	if accountID == uuid.Nil {
		return nil, errors.New("index: ContactQuery requires account_id")
	}
	n := effectiveLimit(limit, contactQueryCap)
	q := normaliseQuery(query)

	var (
		rows pgx.Rows
		err  error
	)
	if q == "" {
		rows, err = s.pool.Query(ctx, `
			SELECT account_id, addressbook_slug, resource_name, uid, etag,
			       formatted_name, primary_email, emails_lower, updated_at
			  FROM webmail_contact_index
			 WHERE account_id = $1
			 ORDER BY updated_at DESC, resource_name ASC
			 LIMIT $2`,
			accountID, n,
		)
	} else {
		like := indexedLikePattern(q)
		rows, err = s.pool.Query(ctx, `
			SELECT account_id, addressbook_slug, resource_name, uid, etag,
			       formatted_name, primary_email, emails_lower, updated_at
			  FROM webmail_contact_index
			 WHERE account_id = $1
			   AND (
			        lower(formatted_name) LIKE $2 ESCAPE '\'
			        OR lower(primary_email) LIKE $2 ESCAPE '\'
			        OR EXISTS (
			            SELECT 1
			              FROM jsonb_array_elements_text(emails_lower) AS e(addr)
			             WHERE addr LIKE $2 ESCAPE '\'
			        )
			   )
			 ORDER BY updated_at DESC, resource_name ASC
			 LIMIT $3`,
			accountID, like, n,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("index: contact query: %w", err)
	}
	defer rows.Close()

	out := make([]ContactHit, 0, n)
	for rows.Next() {
		var (
			hit       ContactHit
			emailsRaw []byte
		)
		if err := rows.Scan(
			&hit.AccountID, &hit.AddressbookSlug, &hit.ResourceName, &hit.UID, &hit.ETag,
			&hit.FormattedName, &hit.PrimaryEmail, &emailsRaw, &hit.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("index: scan contact hit: %w", err)
		}
		hit.EmailsLower, err = decodeEmailsLower(emailsRaw)
		if err != nil {
			return nil, fmt.Errorf("index: decode emails_lower: %w", err)
		}
		out = append(out, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("index: iterate contact hits: %w", err)
	}
	return out, nil
}

func decodeEmailsLower(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, err
	}
	if arr == nil {
		return []string{}, nil
	}
	return arr, nil
}

func indexedLikePattern(q string) string {
	escaped := likeEscape(q)
	if utf8.RuneCountInString(q) < minTrigramSearchRunes {
		return escaped + "%"
	}
	return "%" + escaped + "%"
}

// likeEscape doubles the backslash, percent, and underscore so a
// user-typed string cannot turn into a wildcard. Paired with
// `ESCAPE '\'` in the queries above so the planner uses the trigram
// GIN index rather than falling back to a full scan.
func likeEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
