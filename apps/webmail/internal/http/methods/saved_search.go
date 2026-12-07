// Saved-search RPC methods for Phase 2.
//
// SavedSearch/get returns the per-email-account list of named filter
// trees stored under the reserved pref key search.saved_searches.
// SavedSearch/set applies create/update/destroy operations in one
// transaction guarded by pref.Repo.UpdateSavedSearches' advisory lock
// + SELECT ... FOR UPDATE so two browser tabs cannot interleave a
// classic read-modify-write and lose a save.
//
// Server-side invariants:
//
//   - Each entry's ID + timestamps are server-generated; clients must
//     not be able to forge them.
//   - Names are trimmed, 1..MaxSavedSearchNameLen bytes, no control
//     chars, unique case-insensitively per account.
//   - Filter is validated against the same validateFilter the
//     Email/query handler uses, plus the root mailbox ID must be
//     canonical; a Filter that would 400 Email/query must not survive
//     a SavedSearch/set.
//   - At most MaxSavedSearches entries per account; exceeding the cap
//     surfaces as a stable too_many_saved_searches reason code.
//   - Unknown IDs in update / destroy yield per-item not_found errors
//     without wiping the rest of the list.

package methods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

const (
	// MaxSavedSearches caps the list size per email account. Pinned
	// here so tests + SPA agree on the boundary.
	MaxSavedSearches = 50
	// MaxSavedSearchNameLen caps the byte length of a saved-search
	// name (after trimming). Aligned with reasonable inline UI.
	MaxSavedSearchNameLen = 80
)

// Stable saved-search reason codes. Frontend pins to these strings;
// detail text is informational only.
const (
	SavedSearchReasonInvalidName     = "invalid_name"
	SavedSearchReasonDuplicateName   = "duplicate_name"
	SavedSearchReasonInvalidFilter   = "invalid_filter"
	SavedSearchReasonTooMany         = "too_many_saved_searches"
	SavedSearchReasonNotFound        = "not_found"
	SavedSearchReasonInternal        = "internal"
	SavedSearchReasonMalformedStored = "malformed_stored_blob"
)

// SavedSearch is one row in the per-account saved-search list.
type SavedSearch struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Filter    Filter    `json:"filter"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SavedSearchGetIn is the JMAP-shape get arguments. An empty IDs
// slice returns the full list; a populated slice filters to those
// IDs and records the missing ones under NotFound.
type SavedSearchGetIn struct {
	IDs []string `json:"ids,omitempty"`
}

// SavedSearchGetOut returns the filtered list plus any requested
// IDs that did not resolve.
type SavedSearchGetOut struct {
	List     []SavedSearch `json:"list"`
	NotFound []string      `json:"not_found,omitempty"`
}

// SavedSearchCreate is one entry in SavedSearchSetIn.Create. The map
// key is a client-chosen creation reference so SavedSearchSetOut can
// echo the server-assigned ID back in Created[ref].
type SavedSearchCreate struct {
	Name   string `json:"name"`
	Filter Filter `json:"filter"`
}

// SavedSearchPatch applies a partial update. Either or both fields
// may be set.
type SavedSearchPatch struct {
	Name   *string `json:"name,omitempty"`
	Filter *Filter `json:"filter,omitempty"`
}

// SavedSearchSetIn carries the three operation buckets. Create map
// key is a client reference; Update map key is the saved-search ID;
// Destroy is the list of IDs to remove. All three buckets run inside
// one transaction.
type SavedSearchSetIn struct {
	Create  map[string]SavedSearchCreate `json:"create,omitempty"`
	Update  map[string]SavedSearchPatch  `json:"update,omitempty"`
	Destroy []string                     `json:"destroy,omitempty"`
}

// SavedSearchSetOut mirrors the JMAP /set response shape.
type SavedSearchSetOut struct {
	Created      map[string]SavedSearch `json:"created,omitempty"`
	Updated      []string               `json:"updated,omitempty"`
	Destroyed    []string               `json:"destroyed,omitempty"`
	NotCreated   map[string]string      `json:"not_created,omitempty"`
	NotUpdated   map[string]string      `json:"not_updated,omitempty"`
	NotDestroyed map[string]string      `json:"not_destroyed,omitempty"`
}

// savedSearchGenerator keeps ID and clock sources explicit. Production
// uses the default generator; tests pass a per-handler generator so
// parallel cases cannot clobber package-level mutable state.
type savedSearchGenerator struct {
	now func() time.Time
	id  func() string
}

var defaultSavedSearchGenerator = savedSearchGenerator{
	now: func() time.Time { return time.Now().UTC() },
	id:  func() string { return uuid.NewString() },
}

func (g savedSearchGenerator) timestamp() time.Time {
	if g.now == nil {
		return time.Now().UTC()
	}
	return g.now().UTC()
}

func (g savedSearchGenerator) newID() string {
	if g.id == nil {
		return uuid.NewString()
	}
	return g.id()
}

// SavedSearchGet returns the SavedSearch/get dispatcher handler.
func SavedSearchGet(repo PrefRepo) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if repo == nil {
			return nil, internalProblem("SavedSearch/get is not wired")
		}
		var in SavedSearchGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed SavedSearch/get arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}
		current, err := loadSavedSearches(ctx, repo, s.EmailAccountID)
		if err != nil {
			return nil, err
		}
		if len(in.IDs) == 0 {
			return SavedSearchGetOut{List: current}, nil
		}
		byID := make(map[string]SavedSearch, len(current))
		for _, e := range current {
			byID[e.ID] = e
		}
		out := SavedSearchGetOut{}
		for _, id := range in.IDs {
			if entry, ok := byID[id]; ok {
				out.List = append(out.List, entry)
			} else {
				out.NotFound = append(out.NotFound, id)
			}
		}
		return out, nil
	}
}

// SavedSearchSet returns the SavedSearch/set dispatcher handler.
func SavedSearchSet(repo PrefRepo) wmhttp.Handler {
	return savedSearchSet(repo, defaultSavedSearchGenerator)
}

func savedSearchSet(repo PrefRepo, gen savedSearchGenerator) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (out any, err error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if repo == nil {
			return nil, internalProblem("SavedSearch/set is not wired")
		}
		defer func() {
			if r := recover(); r != nil {
				out = nil
				err = internalProblem("SavedSearch/set panicked")
			}
		}()
		var in SavedSearchSetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "malformed SavedSearch/set arguments",
					Status: 400,
					Detail: err.Error(),
				}
			}
		}

		response := SavedSearchSetOut{}
		err = repo.UpdateSavedSearches(ctx, s.EmailAccountID, s.OwnerEmail, func(stored []byte) ([]byte, error) {
			list, parseErr := parseStoredList(stored)
			if parseErr != nil {
				return nil, parseErr
			}
			// Apply ops in order: destroy -> update -> create.
			// Destroying first frees name slots that later
			// creates / renames may want; an unknown ID in
			// destroy is a per-item not_found, not a global
			// rollback.
			list, response.Destroyed, response.NotDestroyed = applyDestroys(list, in.Destroy)
			list, response.Updated, response.NotUpdated = applyUpdates(list, in.Update, gen)
			list, response.Created, response.NotCreated = applyCreates(list, in.Create, gen)
			if len(list) > MaxSavedSearches {
				// applyCreates already enforces the cap on
				// each individual create; this is the belt
				// for any path that bypassed the check.
				return nil, errSavedSearchCap
			}
			return encodeStoredList(list)
		})
		if err != nil {
			if errors.Is(err, errSavedSearchCap) {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "saved-search cap exceeded",
					Status: 400,
					Detail: SavedSearchReasonTooMany,
				}
			}
			var malformed *malformedStoredError
			if errors.As(err, &malformed) {
				return nil, internalProblem("stored saved searches are malformed")
			}
			return nil, fmt.Errorf("SavedSearch/set: %w", err)
		}
		return response, nil
	}
}

// loadSavedSearches reads the reserved key directly. SavedSearch/get is
// read-committed: a get racing a still-open SavedSearch/set transaction
// may return the previous committed list, while any get after a
// successful set response observes that committed write. Returns an
// empty slice when the row does not yet exist or the stored value is
// null.
func loadSavedSearches(ctx context.Context, repo PrefRepo, accountID uuid.UUID) ([]SavedSearch, error) {
	rows, err := repo.Get(ctx, accountID, []string{pref.ReservedKeySavedSearches})
	if err != nil {
		return nil, internalProblem("could not read saved searches")
	}
	stored, ok := rows[pref.ReservedKeySavedSearches]
	if !ok || len(stored) == 0 {
		return []SavedSearch{}, nil
	}
	list, parseErr := parseStoredList(stored)
	if parseErr != nil {
		return nil, internalProblem("stored saved searches are malformed")
	}
	return list, nil
}

// errSavedSearchCap is the sentinel the inner UpdateSavedSearches
// callback returns when a create would push the list past
// MaxSavedSearches; the handler maps it to too_many_saved_searches.
var errSavedSearchCap = errors.New("saved search cap exceeded")

// malformedStoredError is returned when the stored JSON cannot be
// parsed. The handler refuses to overwrite a malformed row rather
// than silently dropping the user's data.
type malformedStoredError struct{ inner error }

func (e *malformedStoredError) Error() string { return "malformed stored saved searches" }

func (e *malformedStoredError) Unwrap() error { return e.inner }

func parseStoredList(raw []byte) ([]SavedSearch, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []SavedSearch{}, nil
	}
	var out []SavedSearch
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, &malformedStoredError{inner: err}
	}
	if len(out) == 0 {
		return []SavedSearch{}, nil
	}
	if err := validateStoredSavedSearches(out); err != nil {
		return nil, &malformedStoredError{inner: err}
	}
	return out, nil
}

func encodeStoredList(list []SavedSearch) ([]byte, error) {
	return json.Marshal(list)
}

func validateStoredSavedSearches(list []SavedSearch) error {
	if len(list) > MaxSavedSearches {
		return fmt.Errorf("too many entries: %d > %d", len(list), MaxSavedSearches)
	}
	ids := make(map[string]struct{}, len(list))
	names := make(map[string]string, len(list))
	for i, e := range list {
		if strings.TrimSpace(e.ID) == "" {
			return fmt.Errorf("entry %d has empty id", i)
		}
		if _, exists := ids[e.ID]; exists {
			return fmt.Errorf("entry %d duplicates id %q", i, e.ID)
		}
		ids[e.ID] = struct{}{}

		name, reason := normalizeName(e.Name)
		if reason != "" || name != e.Name {
			return fmt.Errorf("entry %d has invalid name", i)
		}
		nameKey := strings.ToLower(name)
		if prevID, exists := names[nameKey]; exists {
			return fmt.Errorf("entry %d duplicates name owned by %s", i, prevID)
		}
		names[nameKey] = e.ID

		if err := validateSavedSearchFilter(e.Filter); err != nil {
			return fmt.Errorf("entry %d has invalid filter: %w", i, err)
		}
		if e.CreatedAt.IsZero() {
			return fmt.Errorf("entry %d has empty created_at", i)
		}
		if e.UpdatedAt.IsZero() {
			return fmt.Errorf("entry %d has empty updated_at", i)
		}
		if e.UpdatedAt.Before(e.CreatedAt) {
			return fmt.Errorf("entry %d updated_at precedes created_at", i)
		}
	}
	return nil
}

// applyDestroys removes IDs from the list, recording successes in
// destroyed and failures in notDestroyed.
func applyDestroys(list []SavedSearch, ids []string) ([]SavedSearch, []string, map[string]string) {
	if len(ids) == 0 {
		return list, nil, nil
	}
	destroyed := make([]string, 0, len(ids))
	notDestroyed := map[string]string{}
	have := make(map[string]int, len(list))
	for i, e := range list {
		have[e.ID] = i
	}
	keep := make([]bool, len(list))
	for i := range keep {
		keep[i] = true
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		idx, ok := have[id]
		if !ok || !keep[idx] {
			notDestroyed[id] = SavedSearchReasonNotFound
			continue
		}
		keep[idx] = false
		destroyed = append(destroyed, id)
	}
	out := list[:0:len(list)]
	for i, e := range list {
		if keep[i] {
			out = append(out, e)
		}
	}
	return out, destroyed, notDestroyed
}

type savedSearchUpdateCandidate struct {
	idx    int
	name   string
	filter Filter
}

// applyUpdates rewrites entries in place. Per-item validation
// failures land in notUpdated without affecting siblings. Validation
// priority is name syntax, filter syntax, then final batch name
// uniqueness. Name uniqueness is checked against the post-update list,
// so rename chains and swaps do not depend on sorted UUID order.
func applyUpdates(list []SavedSearch, patches map[string]SavedSearchPatch, gen savedSearchGenerator) ([]SavedSearch, []string, map[string]string) {
	if len(patches) == 0 {
		return list, nil, nil
	}
	updated := make([]string, 0, len(patches))
	notUpdated := map[string]string{}
	candidates := make(map[string]savedSearchUpdateCandidate, len(patches))
	byID := make(map[string]int, len(list))
	for i, e := range list {
		byID[e.ID] = i
	}
	// Stable ordering helps tests; iterate over patch keys sorted.
	for _, id := range sortedPatchKeys(patches) {
		patch := patches[id]
		idx, ok := byID[id]
		if !ok {
			notUpdated[id] = SavedSearchReasonNotFound
			continue
		}
		current := list[idx]
		newName := current.Name
		newFilter := current.Filter
		if patch.Name != nil {
			n, reason := normalizeName(*patch.Name)
			if reason != "" {
				notUpdated[id] = reason
				continue
			}
			newName = n
		}
		if patch.Filter != nil {
			if err := validateSavedSearchFilter(*patch.Filter); err != nil {
				notUpdated[id] = SavedSearchReasonInvalidFilter
				continue
			}
			newFilter = *patch.Filter
		}
		candidates[id] = savedSearchUpdateCandidate{
			idx:    idx,
			name:   newName,
			filter: newFilter,
		}
	}
	rejectConflictingSavedSearchUpdates(list, candidates, notUpdated)
	for _, id := range sortedUpdateCandidateKeys(candidates) {
		candidate := candidates[id]
		current := list[candidate.idx]
		list[candidate.idx] = SavedSearch{
			ID:        current.ID,
			Name:      candidate.name,
			Filter:    candidate.filter,
			CreatedAt: current.CreatedAt,
			UpdatedAt: gen.timestamp(),
		}
		updated = append(updated, id)
	}
	return list, updated, notUpdated
}

func rejectConflictingSavedSearchUpdates(list []SavedSearch, candidates map[string]savedSearchUpdateCandidate, notUpdated map[string]string) {
	for len(candidates) > 0 {
		nameCounts := make(map[string]int, len(list))
		for _, entry := range list {
			name := entry.Name
			if candidate, ok := candidates[entry.ID]; ok {
				name = candidate.name
			}
			nameCounts[strings.ToLower(name)]++
		}

		conflicted := make([]string, 0)
		for id, candidate := range candidates {
			if nameCounts[strings.ToLower(candidate.name)] > 1 {
				conflicted = append(conflicted, id)
			}
		}
		if len(conflicted) == 0 {
			return
		}
		sort.Strings(conflicted)
		for _, id := range conflicted {
			delete(candidates, id)
			notUpdated[id] = SavedSearchReasonDuplicateName
		}
	}
}

// applyCreates appends new entries; per-item failures land in
// notCreated without affecting siblings.
func applyCreates(list []SavedSearch, creates map[string]SavedSearchCreate, gen savedSearchGenerator) ([]SavedSearch, map[string]SavedSearch, map[string]string) {
	if len(creates) == 0 {
		return list, nil, nil
	}
	created := map[string]SavedSearch{}
	notCreated := map[string]string{}
	for _, ref := range sortedCreateKeys(creates) {
		c := creates[ref]
		name, reason := normalizeName(c.Name)
		if reason != "" {
			notCreated[ref] = reason
			continue
		}
		if reason := nameUniqueExcept(list, name, ""); reason != "" {
			notCreated[ref] = reason
			continue
		}
		if err := validateSavedSearchFilter(c.Filter); err != nil {
			notCreated[ref] = SavedSearchReasonInvalidFilter
			continue
		}
		if len(list) >= MaxSavedSearches {
			notCreated[ref] = SavedSearchReasonTooMany
			continue
		}
		now := gen.timestamp()
		entry := SavedSearch{
			ID:        gen.newID(),
			Name:      name,
			Filter:    c.Filter,
			CreatedAt: now,
			UpdatedAt: now,
		}
		list = append(list, entry)
		created[ref] = entry
	}
	return list, created, notCreated
}

func validateSavedSearchFilter(f Filter) error {
	if err := validateFilter(f); err != nil {
		return err
	}
	if !isCanonicalMailboxID(f.InMailbox) {
		return errors.New("root mailbox id is not canonical")
	}
	return nil
}

// normalizeName trims + validates a saved-search name. On failure
// returns ("", reason); otherwise returns (trimmedName, "").
func normalizeName(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", SavedSearchReasonInvalidName
	}
	if len(name) > MaxSavedSearchNameLen {
		return "", SavedSearchReasonInvalidName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", SavedSearchReasonInvalidName
		}
	}
	return name, ""
}

// nameUniqueExcept checks case-insensitive name uniqueness. exceptID
// is empty for creates and the updating ID for updates.
func nameUniqueExcept(list []SavedSearch, name, exceptID string) string {
	lower := strings.ToLower(name)
	for _, e := range list {
		if e.ID == exceptID {
			continue
		}
		if strings.ToLower(e.Name) == lower {
			return SavedSearchReasonDuplicateName
		}
	}
	return ""
}

func sortedPatchKeys(m map[string]SavedSearchPatch) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedCreateKeys(m map[string]SavedSearchCreate) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedUpdateCandidateKeys(m map[string]savedSearchUpdateCandidate) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
