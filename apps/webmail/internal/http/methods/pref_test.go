package methods

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakePrefRepo is the in-memory PrefRepo double the tests share. Recorded
// call lists let the assertion path verify the handler forwards the
// session's accountID + ownerEmail to every method.
type fakePrefRepo struct {
	mu sync.Mutex

	getCalls []fakePrefGet
	getOut   map[string]json.RawMessage
	getErr   error

	setCalls []fakePrefSet
	setErr   error

	panicOnSet bool
}

type fakePrefGet struct {
	Account uuid.UUID
	Keys    []string
}

type fakePrefSet struct {
	Account    uuid.UUID
	OwnerEmail string
	Values     map[string]json.RawMessage
}

func (f *fakePrefRepo) Get(_ context.Context, accountID uuid.UUID, keys []string) (map[string]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls = append(f.getCalls, fakePrefGet{Account: accountID, Keys: append([]string(nil), keys...)})
	if f.getErr != nil {
		return nil, f.getErr
	}
	out := map[string]json.RawMessage{}
	for k, v := range f.getOut {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out, nil
}

func (f *fakePrefRepo) Set(_ context.Context, accountID uuid.UUID, ownerEmail string, values map[string]json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicOnSet {
		panic("pref set boom")
	}
	copied := map[string]json.RawMessage{}
	for k, v := range values {
		copied[k] = append(json.RawMessage(nil), v...)
	}
	f.setCalls = append(f.setCalls, fakePrefSet{Account: accountID, OwnerEmail: ownerEmail, Values: copied})
	return f.setErr
}

func (f *fakePrefRepo) UpdateSavedSearches(context.Context, uuid.UUID, string, func([]byte) ([]byte, error)) error {
	return errors.New("unexpected UpdateSavedSearches call")
}

func TestPrefGetHappyPath(t *testing.T) {
	repo := &fakePrefRepo{
		getOut: map[string]json.RawMessage{
			"display.density": json.RawMessage(`"compact"`),
			"keyboard.j":      json.RawMessage(`"next"`),
		},
	}
	h := PrefGet(repo)
	raw, _ := json.Marshal(map[string]any{"keys": []string{"display.density", "keyboard.j"}})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, ok := out.(PrefGetOut)
	if !ok {
		t.Fatalf("expected PrefGetOut, got %T", out)
	}
	if len(body.Values) != 2 {
		t.Fatalf("expected 2 entries, got %+v", body.Values)
	}
	if got := string(body.Values["display.density"]); got != `"compact"` {
		t.Fatalf("display.density mismatch: %s", got)
	}
	if len(repo.getCalls) != 1 || len(repo.getCalls[0].Keys) != 2 {
		t.Fatalf("forwarding broken: %+v", repo.getCalls)
	}
	if repo.getCalls[0].Account == uuid.Nil {
		t.Fatal("expected non-nil accountID forwarded to Get")
	}
}

func TestPrefGetEmptyKeysReturnsEverything(t *testing.T) {
	repo := &fakePrefRepo{
		getOut: map[string]json.RawMessage{"a": json.RawMessage(`1`)},
	}
	h := PrefGet(repo)
	out, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(PrefGetOut)
	if len(body.Values) != 1 {
		t.Fatalf("expected 1 value, got %+v", body.Values)
	}
	if len(repo.getCalls[0].Keys) != 0 {
		t.Fatalf("expected no keys filter, got %v", repo.getCalls[0].Keys)
	}
}

func TestPrefGetMissingSession(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefGet(repo)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
	if len(repo.getCalls) != 0 {
		t.Fatalf("missing session must not reach repo, got %d get calls", len(repo.getCalls))
	}
}

func TestPrefGetRejectsNilAccount(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefGet(repo)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected nil account rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if len(repo.getCalls) != 0 {
		t.Fatalf("nil account must not reach repo, got %d get calls", len(repo.getCalls))
	}
}

func TestPrefGetBadJSON(t *testing.T) {
	h := PrefGet(&fakePrefRepo{})
	_, err := h(emailSessionContext(t), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestPrefGetRejectsInvalidKey(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefGet(repo)
	raw, _ := json.Marshal(map[string]any{"keys": []string{"display.density", "bad key"}})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected invalid key error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalid args, got %v", err)
	}
	if len(repo.getCalls) != 0 {
		t.Fatalf("invalid key must not reach repo, got %d get calls", len(repo.getCalls))
	}
}

func TestPrefSetHappyPath(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{
			"display.density": "compact",
			"keyboard.j":      map[string]any{"binding": "next"},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body, ok := out.(PrefSetOut)
	if !ok || !body.OK {
		t.Fatalf("expected PrefSetOut{OK:true}, got %+v", out)
	}
	if len(repo.setCalls) != 1 {
		t.Fatalf("expected 1 set call, got %d", len(repo.setCalls))
	}
	if len(repo.setCalls[0].Values) != 2 {
		t.Fatalf("expected 2 values upserted, got %+v", repo.setCalls[0].Values)
	}
	if repo.setCalls[0].OwnerEmail != "user@example.com" {
		t.Fatalf("ownerEmail not stamped: %q", repo.setCalls[0].OwnerEmail)
	}
}

func TestPrefSetRejectsInvalidKey(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{
			"bad key with space": json.RawMessage(`"x"`),
		},
	})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected invalid key error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalid args, got %v", err)
	}
	if len(repo.setCalls) != 0 {
		t.Fatalf("invalid key must not reach repo, got %d set calls", len(repo.setCalls))
	}
}

func TestPrefSetRejectsReservedKey(t *testing.T) {
	// search.saved_searches is the saved-search store; only the
	// dedicated SavedSearch/{get,set} RPC may write it. Pref/set
	// must reject the call before any DB round-trip so a hostile
	// SPA cannot bypass saved-search validation by writing the raw
	// blob through this RPC.
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{
			pref.ReservedKeySavedSearches: json.RawMessage(`[]`),
		},
	})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected reserved-key rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
		t.Fatalf("expected 400 invalid args, got %v", err)
	}
	if got, want := p.Detail, pref.ReservedKeySavedSearches; got != want {
		t.Fatalf("expected detail %q, got %q", want, got)
	}
	if len(repo.setCalls) != 0 {
		t.Fatalf("reserved key must not reach repo, got %d set calls", len(repo.setCalls))
	}
}

func TestPrefSetRejectsReservedLikeInvalidKeyBeforeReservedGate(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"trailing space", pref.ReservedKeySavedSearches + " "},
		{"zero width suffix", pref.ReservedKeySavedSearches + "\u200b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakePrefRepo{}
			h := PrefSet(repo)
			raw, _ := json.Marshal(map[string]any{
				"values": map[string]any{
					tc.key: json.RawMessage(`[]`),
				},
			})
			_, err := h(emailSessionContext(t), raw)
			if err == nil {
				t.Fatal("expected invalid-key rejection")
			}
			var p *wmhttp.Problem
			if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
				t.Fatalf("expected 400 invalid args, got %v", err)
			}
			if got, want := p.Title, "Pref/set rejected an invalid key"; got != want {
				t.Fatalf("expected title %q, got %q", want, got)
			}
			if got, want := p.Detail, tc.key; got != want {
				t.Fatalf("expected detail %q, got %q", want, got)
			}
			if len(repo.setCalls) != 0 {
				t.Fatalf("invalid key must not reach repo, got %d set calls", len(repo.setCalls))
			}
		})
	}
}

func TestPrefSetRejectsEmptyKey(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{
			"": json.RawMessage(`"x"`),
		},
	})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected invalid empty key")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestPrefSetRejectsInvalidValue(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	// Raw JSON with an embedded malformed value cannot survive
	// json.Marshal cleanly, so we build the wire bytes by hand.
	raw := json.RawMessage(`{"values":{"a":}}`)
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
	if len(repo.setCalls) != 0 {
		t.Fatalf("bad value must not reach repo, got %d set calls", len(repo.setCalls))
	}
}

func TestPrefSetMissingSession(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	_, err := h(context.Background(), json.RawMessage(`{"values":{}}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

func TestPrefSetRejectsNilAccount(t *testing.T) {
	repo := &fakePrefRepo{}
	h := PrefSet(repo)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{"values":{}}`))
	if err == nil {
		t.Fatal("expected uuid.Nil rejection")
	}
	if len(repo.setCalls) != 0 {
		t.Fatalf("nil account must not reach repo: %d set calls", len(repo.setCalls))
	}
}

func TestPrefSetSurfacesRepoInvalidAccountAsInternal(t *testing.T) {
	repo := &fakePrefRepo{setErr: pref.ErrInvalidAccountID}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{"display.density": "compact"},
	})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestPrefSetPanicSurfacesAsInternal(t *testing.T) {
	repo := &fakePrefRepo{panicOnSet: true}
	h := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{"display.density": "compact"},
	})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected error from panic recovery")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestPrefIsAccountScoped(t *testing.T) {
	repo := &fakePrefRepo{
		getOut: map[string]json.RawMessage{"display.density": json.RawMessage(`"compact"`)},
	}
	get := PrefGet(repo)
	accountA := uuid.New()
	accountB := uuid.New()
	if _, err := get(emailSessionContextForAccount(t, accountA), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("A: %v", err)
	}
	if _, err := get(emailSessionContextForAccount(t, accountB), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("B: %v", err)
	}
	if len(repo.getCalls) != 2 {
		t.Fatalf("expected 2 get calls, got %d", len(repo.getCalls))
	}
	if repo.getCalls[0].Account != accountA || repo.getCalls[1].Account != accountB {
		t.Fatalf("account ids did not propagate: %+v", repo.getCalls)
	}

	set := PrefSet(repo)
	raw, _ := json.Marshal(map[string]any{
		"values": map[string]any{"display.density": "compact"},
	})
	if _, err := set(emailSessionContextForAccount(t, accountA), raw); err != nil {
		t.Fatalf("set A: %v", err)
	}
	if _, err := set(emailSessionContextForAccount(t, accountB), raw); err != nil {
		t.Fatalf("set B: %v", err)
	}
	if len(repo.setCalls) != 2 {
		t.Fatalf("expected 2 set calls, got %d", len(repo.setCalls))
	}
	if repo.setCalls[0].Account != accountA || repo.setCalls[1].Account != accountB {
		t.Fatalf("set accountIDs did not propagate: %+v", repo.setCalls)
	}
}
