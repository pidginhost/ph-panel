package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AlertWriter is the narrow interface the Evaluator uses to drive the
// alerts table. The repo.AlertRepo satisfies it directly; tests pass a
// stub implementation.
type AlertWriter interface {
	UpsertFiring(ctx context.Context, a *models.Alert, now time.Time) (uuid.UUID, bool, error)
	MarkResolved(ctx context.Context, rule string, keepScopes []string, now time.Time) (int64, error)
}

// EvaluatorDeps bundles the evaluator's injection points. Mirrors the
// orphans.ScannerDeps style: required pointers + an optional clock for
// tests.
type EvaluatorDeps struct {
	Rules    []Rule
	Alerts   AlertWriter
	Notifier *Notifier // optional — when nil, evaluator only updates state
	Interval time.Duration
	Logger   *slog.Logger
	NowFn    func() time.Time // optional; defaults to time.Now
}

// Evaluator runs each Rule on a fixed cadence and reconciles the
// produced fact set with the alerts table. After the reconcile pass it
// drains the Notifier so a freshly-fired alert reaches its channels in
// the same tick (no extra interval of latency).
type Evaluator struct {
	deps EvaluatorDeps
}

func NewEvaluator(deps EvaluatorDeps) (*Evaluator, error) {
	if len(deps.Rules) == 0 {
		return nil, errors.New("alerts: at least one rule required")
	}
	if deps.Alerts == nil {
		return nil, errors.New("alerts: AlertWriter required")
	}
	if deps.Interval <= 0 {
		return nil, fmt.Errorf("alerts: Interval must be positive, got %s", deps.Interval)
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.NowFn == nil {
		deps.NowFn = time.Now
	}
	return &Evaluator{deps: deps}, nil
}

// Run blocks until ctx is cancelled, ticking once per Interval. Mirrors
// orphans.Scanner.Run — does NOT run a tick on entry so a panel that
// just started up gives agents time to deliver fresh state before any
// alerts fire.
func (e *Evaluator) Run(ctx context.Context) {
	ticker := time.NewTicker(e.deps.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := e.Tick(ctx); err != nil {
				e.deps.Logger.Error("alert evaluation tick failed", "error", err)
			}
		}
	}
}

// Tick runs one full evaluation pass. Exposed (not just driven from
// Run) so operators can trigger an out-of-cadence evaluation via an
// admin endpoint without reaching into the loop.
//
// Each rule is evaluated independently; one failing rule does not
// block the others. Failures log + continue and the failing rule's
// alerts retain their state — that is, a transient query error does
// not silently resolve an alert, which would be the worse outcome.
func (e *Evaluator) Tick(ctx context.Context) error {
	now := e.deps.NowFn()
	for _, rule := range e.deps.Rules {
		if err := e.runRule(ctx, rule, now); err != nil {
			e.deps.Logger.Error("rule evaluation failed",
				"rule", rule.Name(), "error", err)
			// continue with other rules
		}
	}
	if e.deps.Notifier != nil {
		if err := e.deps.Notifier.Drain(ctx, now); err != nil {
			e.deps.Logger.Error("notifier drain failed", "error", err)
		}
	}
	return nil
}

func (e *Evaluator) runRule(ctx context.Context, rule Rule, now time.Time) error {
	facts, err := rule.Evaluate(ctx, now)
	if err != nil {
		return fmt.Errorf("evaluate %s: %w", rule.Name(), err)
	}

	scopes := make([]string, 0, len(facts))
	for _, f := range facts {
		// A failed refresh does not mean the condition cleared. Retain its
		// scope so reconciliation cannot resolve it or end its silence.
		scopes = append(scopes, f.ScopeKey)
		if err := e.upsert(ctx, rule.Name(), f, now); err != nil {
			// One bad fact does not block its neighbours.
			e.deps.Logger.Error("upsert alert failed",
				"rule", rule.Name(), "scope", f.ScopeKey, "error", err)
		}
	}

	resolved, err := e.deps.Alerts.MarkResolved(ctx, rule.Name(), scopes, now)
	if err != nil {
		return fmt.Errorf("mark resolved %s: %w", rule.Name(), err)
	}
	if resolved > 0 {
		e.deps.Logger.Info("alerts resolved",
			"rule", rule.Name(), "count", resolved)
	}
	return nil
}

func (e *Evaluator) upsert(ctx context.Context, ruleName string, f Fact, now time.Time) error {
	if f.ScopeKey == "" {
		return errors.New("fact has empty scope_key")
	}
	if f.Severity != models.AlertSeverityWarn && f.Severity != models.AlertSeverityError {
		return fmt.Errorf("invalid severity %q", f.Severity)
	}
	meta, err := json.Marshal(f.Metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	a := &models.Alert{
		Rule:     ruleName,
		ScopeKey: f.ScopeKey,
		NodeID:   f.NodeID,
		Severity: f.Severity,
		Message:  f.Message,
		Metadata: meta,
	}
	_, _, err = e.deps.Alerts.UpsertFiring(ctx, a, now)
	return err
}
