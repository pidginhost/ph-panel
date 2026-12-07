package middleware_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

type stubHealth struct {
	fresh bool
	err   error
}

func (s *stubHealth) IsFresh(_ context.Context, _ uuid.UUID, _ time.Duration) (bool, error) {
	return s.fresh, s.err
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// buildHandler wires NodeGate around a trivial next handler that
// reports it was reached. Exposes the "reached" flag so tests can
// assert on pass-through vs. reject.
func buildHandler(t *testing.T, cfg mw.NodeGateConfig) (http.Handler, *bool) {
	t.Helper()
	if cfg.Logger == nil {
		cfg.Logger = quietLogger()
	}
	if cfg.Window == 0 {
		cfg.Window = 30 * time.Second
	}
	gate, err := mw.NodeGate(cfg)
	if err != nil {
		t.Fatalf("NodeGate: %v", err)
	}
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	return gate(next), &reached
}

func TestNodeGate_OversizedBodyIsRefused(t *testing.T) {
	h, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: mw.NodeIDFromBody("node_id"),
		Health:   &stubHealth{fresh: true},
	})
	body := strings.NewReader(`{"name":"` + strings.Repeat("a", 2<<20) + `"}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", body))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if *reached {
		t.Fatal("an oversized body must not reach the handler")
	}
}

func TestNodeGate_BuildRejectsMissingResolver(t *testing.T) {
	_, err := mw.NodeGate(mw.NodeGateConfig{
		Health: &stubHealth{}, Window: time.Second,
	})
	if err == nil {
		t.Fatal("missing resolver must be rejected")
	}
}

func TestNodeGate_BuildRejectsMissingHealth(t *testing.T) {
	_, err := mw.NodeGate(mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) { return uuid.Nil, nil },
		Window:   time.Second,
	})
	if err == nil {
		t.Fatal("missing health reader must be rejected")
	}
}

func TestNodeGate_BuildRejectsNonPositiveWindow(t *testing.T) {
	for _, w := range []time.Duration{0, -time.Second} {
		_, err := mw.NodeGate(mw.NodeGateConfig{
			Resolver: func(*http.Request) (uuid.UUID, error) { return uuid.Nil, nil },
			Health:   &stubHealth{},
			Window:   w,
		})
		if err == nil {
			t.Errorf("window %s must be rejected", w)
		}
	}
}

func TestNodeGate_ReadMethodsBypassGate(t *testing.T) {
	// GET / HEAD / OPTIONS read the panel's own DB; they do not need
	// the agent. Gating them would break read-only UIs during a node
	// outage. The resolver + health reader MUST NOT be consulted —
	// install panic-on-call stubs to catch a regression that wires
	// them through anyway.
	trip := func(_ *http.Request) (uuid.UUID, error) {
		t.Fatal("resolver must not run for read methods")
		return uuid.Nil, nil
	}
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: trip,
		Health:   &stubHealth{fresh: false},
	})

	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		*reached = false
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(m, "/x", nil))
		if !*reached {
			t.Errorf("%s must bypass the gate", m)
		}
	}
}

func TestNodeGate_FreshNodePassesThrough(t *testing.T) {
	node := uuid.New()
	h := &stubHealth{fresh: true}

	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) { return node, nil },
		Health:   h,
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if !*reached {
		t.Error("fresh node must let the next handler run")
	}
	if rec.Code != http.StatusNoContent {
		t.Errorf("status: want 204, got %d", rec.Code)
	}
}

func TestNodeGate_StaleNodeReturns503WithRetryAfter(t *testing.T) {
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) { return uuid.New(), nil },
		Health:   &stubHealth{fresh: false},
		Window:   45 * time.Second,
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if *reached {
		t.Error("stale node must NOT reach the next handler")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status: want 503, got %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "45" {
		t.Errorf("Retry-After: want 45, got %q", got)
	}
}

func TestNodeGate_ZeroUUIDFromResolverPassesThrough(t *testing.T) {
	// The resolver returning (uuid.Nil, nil) signals "no node to
	// check" — fleet-wide or stateless operations.
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) { return uuid.Nil, nil },
		// Health must not be consulted; set fresh=false to catch a
		// buggy implementation that calls IsFresh anyway.
		Health: &stubHealth{fresh: false},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if !*reached {
		t.Error("zero uuid must pass through without a health check")
	}
}

func TestNodeGate_SkipSentinelBypassesCheck(t *testing.T) {
	// Even a stale node is ignored when the resolver explicitly
	// skips the gate (e.g., handler is about to gate per-node itself).
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) {
			return uuid.Nil, mw.ErrNodeGateSkip
		},
		Health: &stubHealth{fresh: false},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if !*reached {
		t.Error("ErrNodeGateSkip must let the handler run")
	}
}

func TestNodeGate_ResolverErrorReturns400(t *testing.T) {
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) {
			return uuid.Nil, errors.New("account not found")
		},
		Health: &stubHealth{fresh: true},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if *reached {
		t.Error("resolver error must NOT reach the next handler")
	}
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status: want 400, got %d", rec.Code)
	}
}

func TestNodeGate_HealthErrorReturns500(t *testing.T) {
	handler, reached := buildHandler(t, mw.NodeGateConfig{
		Resolver: func(*http.Request) (uuid.UUID, error) { return uuid.New(), nil },
		Health:   &stubHealth{err: errors.New("db down")},
	})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	if *reached {
		t.Error("db error must NOT reach the next handler")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status: want 500, got %d", rec.Code)
	}
}
