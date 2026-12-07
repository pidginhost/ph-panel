package middleware_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func TestNodeIDFromBody_MissingFieldSkipsGate(t *testing.T) {
	res := mw.NodeIDFromBody("node_id")
	r := httptest.NewRequest(http.MethodPost, "/x",
		strings.NewReader(`{"username":"alice"}`))
	r.Header.Set("Content-Type", "application/json")

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("missing field must skip, got %v", err)
	}

	// Body was consumed for inspection; ensure it was restored so the
	// downstream handler can still read it.
	got, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read restored body: %v", err)
	}
	if string(got) != `{"username":"alice"}` {
		t.Errorf("body not restored: got %q", got)
	}
}

func TestNodeIDFromBody_ValidFieldReturnsNodeID(t *testing.T) {
	id := uuid.New()
	res := mw.NodeIDFromBody("node_id")
	body := `{"node_id":"` + id.String() + `","username":"alice"}`
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))

	got, err := res(r)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != id {
		t.Errorf("node_id: want %s, got %s", id, got)
	}

	// Body restored identically.
	restored, _ := io.ReadAll(r.Body)
	if string(restored) != body {
		t.Errorf("body mutated: want %q, got %q", body, restored)
	}
}

// TestNodeIDFromBody_RefusesAnOversizedBody: the resolver reads the body
// before any handler bounds it, so an unbounded read lets one authenticated
// request hold as much panel memory as it cares to send.
func TestNodeIDFromBody_RefusesAnOversizedBody(t *testing.T) {
	res := mw.NodeIDFromBody("node_id")
	body := `{"node_id":"` + uuid.NewString() + `"` + strings.Repeat(" ", 1<<20) + `}`
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateBodyTooLarge) {
		t.Fatalf("oversized body must be refused, got %v", err)
	}
}

func TestNodeIDFromBody_MalformedJSONSkipsGate(t *testing.T) {
	res := mw.NodeIDFromBody("node_id")
	r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{{not json`))

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("malformed JSON must skip (handler does its own validation), got %v", err)
	}
}

func TestNodeIDFromBody_InvalidUUIDErrorsExplicit(t *testing.T) {
	res := mw.NodeIDFromBody("node_id")
	r := httptest.NewRequest(http.MethodPost, "/x",
		strings.NewReader(`{"node_id":"not-a-uuid"}`))

	_, err := res(r)
	if err == nil || errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("explicit bad UUID must error (not skip), got %v", err)
	}
}

func TestNodeIDFromBody_EmptyBodySkipsGate(t *testing.T) {
	res := mw.NodeIDFromBody("node_id")
	r := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(nil))

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("empty body must skip, got %v", err)
	}
}

// NodeIDFromAccountURL's success path requires a real *sql.DB because
// AccountLookup.QueryRowContext returns an *sql.Row whose scannable
// payload cannot be faked without unexported bits. The front-door
// validation (empty param, malformed UUID) IS testable here because
// the resolver rejects those before any query runs. Happy-path
// coverage lands with the orphan-reconciliation integration tests
// in Phase 7.5 where the resolver is exercised end-to-end against a
// live DB.

func TestNodeIDFromAccountURL_MissingParamErrors(t *testing.T) {
	// We can exercise the resolver's front-door validation without a
	// real DB: an empty URL param is rejected before any query runs.
	res := mw.NodeIDFromAccountURL(nil, "id")
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	// No chi route context → chi.URLParam returns "".
	_, err := res(r)
	if err == nil || errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("missing url param must error, got %v", err)
	}
}

func TestNodeIDFromAccountURL_InvalidUUIDErrors(t *testing.T) {
	res := mw.NodeIDFromAccountURL(nil, "id")
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	// Inject a malformed param into the chi context.
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "not-a-uuid")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	_, err := res(r)
	if err == nil || errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("malformed uuid must error, got %v", err)
	}
}

func TestNodeIDFromAccountURLOrSkip_MissingParamSkips(t *testing.T) {
	res := mw.NodeIDFromAccountURLOrSkip(nil, "id")
	r := httptest.NewRequest(http.MethodPost, "/x", nil)

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("soft resolver must skip on missing param, got %v", err)
	}
}

func TestNodeIDFromAccountURLOrSkip_MalformedUUIDSkips(t *testing.T) {
	// Non-account endpoints under the same subrouter (plans, nodes) get
	// matched against the {id} param even though their ids aren't UUIDs
	// in practice — treat the malformed case as a skip so those routes
	// pass through instead of 400ing.
	res := mw.NodeIDFromAccountURLOrSkip(nil, "id")
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "not-a-uuid")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("soft resolver must skip on malformed uuid, got %v", err)
	}
}

func TestNodeIDFromAccountCtx_NoContextSkips(t *testing.T) {
	// A request with no AccountID in context (owner/reseller touching
	// /api/account, or an unauth path) must skip rather than error.
	res := mw.NodeIDFromAccountCtx(nil)
	r := httptest.NewRequest(http.MethodPost, "/x", nil)

	_, err := res(r)
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("no account in ctx must skip, got %v", err)
	}
}

func TestResolverChain_FirstSkipFallsThrough(t *testing.T) {
	called := []string{}
	first := func(_ *http.Request) (uuid.UUID, error) {
		called = append(called, "first")
		return uuid.Nil, mw.ErrNodeGateSkip
	}
	expected := uuid.New()
	second := func(_ *http.Request) (uuid.UUID, error) {
		called = append(called, "second")
		return expected, nil
	}
	third := func(_ *http.Request) (uuid.UUID, error) {
		called = append(called, "third")
		t.Fatal("third resolver must not be called — second already produced an id")
		return uuid.Nil, nil
	}

	chain := mw.ResolverChain(first, second, third)
	r := httptest.NewRequest(http.MethodPost, "/x", nil)

	got, err := chain(r)
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	if got != expected {
		t.Errorf("got %s, want %s", got, expected)
	}
	if len(called) != 2 || called[0] != "first" || called[1] != "second" {
		t.Errorf("expected first→second only, got %v", called)
	}
}

func TestResolverChain_AllSkipReturnsSkip(t *testing.T) {
	chain := mw.ResolverChain(
		func(_ *http.Request) (uuid.UUID, error) { return uuid.Nil, mw.ErrNodeGateSkip },
		func(_ *http.Request) (uuid.UUID, error) { return uuid.Nil, mw.ErrNodeGateSkip },
	)
	_, err := chain(httptest.NewRequest(http.MethodPost, "/x", nil))
	if !errors.Is(err, mw.ErrNodeGateSkip) {
		t.Fatalf("all-skip chain must itself skip, got %v", err)
	}
}

func TestResolverChain_HardErrorShortCircuits(t *testing.T) {
	hard := errors.New("hard failure")
	chain := mw.ResolverChain(
		func(_ *http.Request) (uuid.UUID, error) { return uuid.Nil, hard },
		func(_ *http.Request) (uuid.UUID, error) {
			t.Fatal("second resolver must not run after a hard error")
			return uuid.Nil, nil
		},
	)
	_, err := chain(httptest.NewRequest(http.MethodPost, "/x", nil))
	if !errors.Is(err, hard) {
		t.Fatalf("hard error must propagate, got %v", err)
	}
}
