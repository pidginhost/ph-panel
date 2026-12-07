package methods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeSavedSearchRepo is the in-memory PrefRepo double the handler
// tests share. It mimics pref.Repo by storing the JSON blob under one
// row keyed by accountID.
type fakeSavedSearchRepo struct {
	mu       sync.Mutex
	stored   map[uuid.UUID][]byte
	updates  int
	updateFn func() // optional hook fired before fn runs, lets tests assert ordering
}

func newFakeSavedSearchRepo() *fakeSavedSearchRepo {
	return &fakeSavedSearchRepo{stored: map[uuid.UUID][]byte{}}
}

func (f *fakeSavedSearchRepo) Get(_ context.Context, accountID uuid.UUID, keys []string) (map[string]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, k := range keys {
		if k == pref.ReservedKeySavedSearches {
			if b, ok := f.stored[accountID]; ok {
				out[k] = append(json.RawMessage(nil), b...)
			}
		}
	}
	return out, nil
}

func (f *fakeSavedSearchRepo) UpdateSavedSearches(_ context.Context, accountID uuid.UUID, _ string, fn func([]byte) ([]byte, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates++
	if f.updateFn != nil {
		f.updateFn()
	}
	cur := f.stored[accountID]
	next, err := fn(cur)
	if err != nil {
		return err
	}
	if next == nil {
		return nil
	}
	f.stored[accountID] = append([]byte(nil), next...)
	return nil
}

// stubClock returns a per-handler generator so tests get deterministic
// output without sharing package-level mutable state.
func stubClock(t *testing.T, start time.Time, ids ...string) savedSearchGenerator {
	t.Helper()
	var mu sync.Mutex
	tick := start
	cursor := 0
	return savedSearchGenerator{
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			out := tick
			tick = tick.Add(time.Second)
			return out
		},
		id: func() string {
			mu.Lock()
			defer mu.Unlock()
			if cursor >= len(ids) {
				t.Fatalf("ran out of stub IDs at cursor %d", cursor)
				return ""
			}
			out := ids[cursor]
			cursor++
			return out
		},
	}
}

func savedSearchSetWithClock(t *testing.T, repo PrefRepo, start time.Time, ids ...string) wmhttp.Handler {
	t.Helper()
	return savedSearchSet(repo, stubClock(t, start, ids...))
}

func (f *fakeSavedSearchRepo) Set(context.Context, uuid.UUID, string, map[string]json.RawMessage) error {
	return errors.New("unexpected Set call")
}

func TestSavedSearchGet_EmptyReturnsEmptyList(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := SavedSearchGet(repo)
	out, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(SavedSearchGetOut)
	if len(body.List) != 0 || len(body.NotFound) != 0 {
		t.Fatalf("empty fetch should return empty: %+v", body)
	}
}

func TestSavedSearchSet_CreateRoundTripsToGet(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	hSet := savedSearchSetWithClock(t, repo, time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC), "ss-1")
	hGet := SavedSearchGet(repo)
	accID := uuid.New()
	ctx := emailSessionContextForAccount(t, accID)

	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"c1": {Name: "Invoices", Filter: Filter{InMailbox: "mbox-inbox", Subject: "invoice"}},
		},
	})
	out, err := hSet(ctx, raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.Created) != 1 || resp.Created["c1"].ID != "ss-1" {
		t.Fatalf("expected created with id ss-1, got %+v", resp.Created)
	}

	got, err := hGet(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	gotBody := got.(SavedSearchGetOut)
	if len(gotBody.List) != 1 || gotBody.List[0].Name != "Invoices" {
		t.Fatalf("round-trip mismatch: %+v", gotBody.List)
	}
}

func TestSavedSearchSet_CreateRejectsEmptyName(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "unused-id")
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"c1": {Name: "   ", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotCreated["c1"] != SavedSearchReasonInvalidName {
		t.Fatalf("expected invalid_name, got %+v", resp.NotCreated)
	}
}

func TestSavedSearchSet_CreateRejectsInvalidFilter(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "unused-id")
	// Filter without in_mailbox is invalid per validateFilter.
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"c1": {Name: "Bad", Filter: Filter{Subject: "x"}},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotCreated["c1"] != SavedSearchReasonInvalidFilter {
		t.Fatalf("expected invalid_filter, got %+v", resp.NotCreated)
	}
}

func TestSavedSearchSet_CreateRejectsNonCanonicalMailbox(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now())
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"c1": {Name: "Inbox", Filter: Filter{InMailbox: "INBOX"}},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotCreated["c1"] != SavedSearchReasonInvalidFilter {
		t.Fatalf("expected invalid_filter, got %+v", resp.NotCreated)
	}
	if len(resp.Created) != 0 {
		t.Fatalf("non-canonical mailbox created entry: %+v", resp.Created)
	}
}

func TestSavedSearchSet_CreateEnforcesNameUniqueness(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1", "ss-2")
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "Receipts", Filter: Filter{InMailbox: "mbox-inbox"}},
			"b": {Name: "RECEIPTS", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.Created) != 1 {
		t.Fatalf("expected 1 create to succeed, got %+v / %+v", resp.Created, resp.NotCreated)
	}
	if len(resp.NotCreated) != 1 {
		t.Fatalf("expected 1 dup rejection, got %+v", resp.NotCreated)
	}
	for _, reason := range resp.NotCreated {
		if reason != SavedSearchReasonDuplicateName {
			t.Fatalf("expected duplicate_name, got %s", reason)
		}
	}
}

func TestSavedSearchSet_CapEnforced(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	// Seed up to the cap. Names must be unique (the stored list is
	// rejected as malformed on a duplicate name), so derive them from
	// the index rather than a random suffix that can collide.
	list := make([]SavedSearch, MaxSavedSearches)
	for i := range list {
		list[i] = SavedSearch{
			ID:        uuid.NewString(),
			Name:      fmt.Sprintf("Saved %d", i),
			Filter:    Filter{InMailbox: "mbox-inbox"},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
	}
	blob, _ := json.Marshal(list)
	accID := uuid.New()
	repo.stored[accID] = blob

	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-new")
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"new": {Name: "Over The Cap", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	out, err := h(emailSessionContextForAccount(t, accID), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotCreated["new"] != SavedSearchReasonTooMany {
		t.Fatalf("expected too_many_saved_searches, got %+v", resp.NotCreated)
	}
}

func TestSavedSearchSet_DestroyUnknownReturnsNotFound(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	ctx := emailSessionContextForAccount(t, uuid.New())

	// First create one entry so the list is non-empty.
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "Inbox A", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	destroyRaw, _ := json.Marshal(SavedSearchSetIn{
		Destroy: []string{"ghost", "ss-1"},
	})
	out, err := h(ctx, destroyRaw)
	if err != nil {
		t.Fatalf("destroy: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.Destroyed) != 1 || resp.Destroyed[0] != "ss-1" {
		t.Fatalf("expected ss-1 destroyed, got %+v", resp.Destroyed)
	}
	if resp.NotDestroyed["ghost"] != SavedSearchReasonNotFound {
		t.Fatalf("expected not_found for ghost, got %+v", resp.NotDestroyed)
	}
}

func TestSavedSearchSet_DestroyDuplicateIDsOnlyReportsOnce(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	ctx := emailSessionContextForAccount(t, uuid.New())

	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "Inbox A", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	destroyRaw, _ := json.Marshal(SavedSearchSetIn{
		Destroy: []string{"ss-1", "ss-1", "ghost", "ghost"},
	})
	out, err := h(ctx, destroyRaw)
	if err != nil {
		t.Fatalf("destroy: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.Destroyed) != 1 || resp.Destroyed[0] != "ss-1" {
		t.Fatalf("expected ss-1 destroyed once, got %+v", resp.Destroyed)
	}
	if len(resp.NotDestroyed) != 1 || resp.NotDestroyed["ghost"] != SavedSearchReasonNotFound {
		t.Fatalf("expected one not_found for ghost, got %+v", resp.NotDestroyed)
	}
}

func TestSavedSearchSet_UpdateRejectsInvalidFilter(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "X", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	bad := Filter{Subject: "no mailbox"}
	updateRaw, _ := json.Marshal(SavedSearchSetIn{
		Update: map[string]SavedSearchPatch{
			"ss-1": {Filter: &bad},
		},
	})
	out, err := h(ctx, updateRaw)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotUpdated["ss-1"] != SavedSearchReasonInvalidFilter {
		t.Fatalf("expected invalid_filter, got %+v", resp.NotUpdated)
	}
}

func TestSavedSearchSet_UpdateRejectsNonCanonicalMailbox(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "X", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	bad := Filter{InMailbox: "INBOX"}
	updateRaw, _ := json.Marshal(SavedSearchSetIn{
		Update: map[string]SavedSearchPatch{
			"ss-1": {Filter: &bad},
		},
	})
	out, err := h(ctx, updateRaw)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotUpdated["ss-1"] != SavedSearchReasonInvalidFilter {
		t.Fatalf("expected invalid_filter, got %+v", resp.NotUpdated)
	}
}

func TestSavedSearchSet_UpdateInvalidNameBeatsInvalidFilter(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "X", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	badName := " "
	badFilter := Filter{Subject: "missing mailbox"}
	updateRaw, _ := json.Marshal(SavedSearchSetIn{
		Update: map[string]SavedSearchPatch{
			"ss-1": {Name: &badName, Filter: &badFilter},
		},
	})
	out, err := h(ctx, updateRaw)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if resp.NotUpdated["ss-1"] != SavedSearchReasonInvalidName {
		t.Fatalf("expected invalid_name before invalid_filter, got %+v", resp.NotUpdated)
	}
}

func TestSavedSearchSet_UpdateRenameChainUsesFinalNames(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "z-id", "a-id")
	hGet := SavedSearchGet(repo)
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "A", Filter: Filter{InMailbox: "mbox-inbox"}},
			"b": {Name: "B", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}

	nameForZ := "C"
	nameForA := "A"
	updateRaw, _ := json.Marshal(SavedSearchSetIn{
		Update: map[string]SavedSearchPatch{
			"z-id": {Name: &nameForZ},
			"a-id": {Name: &nameForA},
		},
	})
	out, err := h(ctx, updateRaw)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.NotUpdated) != 0 {
		t.Fatalf("rename chain should not conflict: %+v", resp.NotUpdated)
	}
	if len(resp.Updated) != 2 {
		t.Fatalf("expected both entries updated, got %+v", resp.Updated)
	}

	got, err := hGet(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := got.(SavedSearchGetOut)
	names := map[string]string{}
	for _, entry := range body.List {
		names[entry.ID] = entry.Name
	}
	if names["z-id"] != "C" || names["a-id"] != "A" {
		t.Fatalf("final names: %+v", names)
	}
}

func TestSavedSearchSet_DestroyUpdatePreserveOtherEntries(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1", "ss-2", "ss-3")
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "A", Filter: Filter{InMailbox: "mbox-inbox"}},
			"b": {Name: "B", Filter: Filter{InMailbox: "mbox-inbox"}},
			"c": {Name: "C", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := h(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}
	// destroy a + update c + destroy ghost; b unchanged
	newName := "C renamed"
	mixedRaw, _ := json.Marshal(SavedSearchSetIn{
		Destroy: []string{"ss-1", "ghost"},
		Update: map[string]SavedSearchPatch{
			"ss-3": {Name: &newName},
		},
	})
	out, err := h(ctx, mixedRaw)
	if err != nil {
		t.Fatalf("mixed: %v", err)
	}
	resp := out.(SavedSearchSetOut)
	if len(resp.Destroyed) != 1 || resp.Destroyed[0] != "ss-1" {
		t.Fatalf("destroyed: %+v", resp.Destroyed)
	}
	if resp.NotDestroyed["ghost"] != SavedSearchReasonNotFound {
		t.Fatalf("not_destroyed: %+v", resp.NotDestroyed)
	}
	if len(resp.Updated) != 1 || resp.Updated[0] != "ss-3" {
		t.Fatalf("updated: %+v", resp.Updated)
	}
	// Final state via get: b + renamed c.
	hGet := SavedSearchGet(repo)
	g, err := hGet(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := g.(SavedSearchGetOut)
	if len(body.List) != 2 {
		t.Fatalf("expected 2 entries, got %+v", body.List)
	}
	for _, e := range body.List {
		if e.ID == "ss-3" && e.Name != "C renamed" {
			t.Fatalf("update did not stick: %+v", e)
		}
	}
}

func TestSavedSearchSet_MalformedStoredBlobSurfacesInternal(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	accID := uuid.New()
	malformed := []byte(`{not json`)
	repo.stored[accID] = malformed
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-1")
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "X", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	_, err := h(emailSessionContextForAccount(t, accID), raw)
	if err == nil {
		t.Fatal("expected malformed-stored error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if p.Detail != "" {
		t.Fatalf("malformed DB content leaked in problem detail: %q", p.Detail)
	}
	if string(repo.stored[accID]) != string(malformed) {
		t.Fatalf("malformed row was overwritten: %s", repo.stored[accID])
	}
}

func TestSavedSearchSet_MalformedStoredEntrySurfacesInternal(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	accID := uuid.New()
	malformed := []byte(`[{"id":"ss-1"}]`)
	repo.stored[accID] = malformed
	h := savedSearchSetWithClock(t, repo, time.Now(), "ss-new")
	raw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "X", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	_, err := h(emailSessionContextForAccount(t, accID), raw)
	if err == nil {
		t.Fatal("expected malformed-stored entry error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if p.Detail != "" {
		t.Fatalf("malformed DB content leaked in problem detail: %q", p.Detail)
	}
	if string(repo.stored[accID]) != string(malformed) {
		t.Fatalf("malformed row was overwritten: %s", repo.stored[accID])
	}
}

func TestSavedSearchGet_MalformedStoredEntrySurfacesInternal(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	accID := uuid.New()
	repo.stored[accID] = []byte(`[{"id":"ss-1"}]`)
	h := SavedSearchGet(repo)
	_, err := h(emailSessionContextForAccount(t, accID), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected malformed-stored entry error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if p.Detail != "" {
		t.Fatalf("malformed DB content leaked in problem detail: %q", p.Detail)
	}
}

func TestSavedSearchGet_FiltersByIDs(t *testing.T) {
	repo := newFakeSavedSearchRepo()
	hSet := savedSearchSetWithClock(t, repo, time.Now(), "ss-1", "ss-2")
	hGet := SavedSearchGet(repo)
	ctx := emailSessionContextForAccount(t, uuid.New())
	createRaw, _ := json.Marshal(SavedSearchSetIn{
		Create: map[string]SavedSearchCreate{
			"a": {Name: "A", Filter: Filter{InMailbox: "mbox-inbox"}},
			"b": {Name: "B", Filter: Filter{InMailbox: "mbox-inbox"}},
		},
	})
	if _, err := hSet(ctx, createRaw); err != nil {
		t.Fatalf("create: %v", err)
	}
	getRaw, _ := json.Marshal(SavedSearchGetIn{IDs: []string{"ss-2", "ghost"}})
	out, err := hGet(ctx, getRaw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(SavedSearchGetOut)
	if len(body.List) != 1 || body.List[0].ID != "ss-2" {
		t.Fatalf("expected ss-2 only, got %+v", body.List)
	}
	if len(body.NotFound) != 1 || body.NotFound[0] != "ghost" {
		t.Fatalf("expected ghost in NotFound, got %+v", body.NotFound)
	}
}
