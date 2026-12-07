package alerts_test

import (
	"context"
	"errors"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// fakeRule is a programmable rule that returns a pre-configured fact
// set. Used to drive Evaluator tests without standing up a real query
// layer.
type fakeRule struct {
	name  string
	facts []alerts.Fact
	err   error
}

func (r *fakeRule) Name() string { return r.name }
func (r *fakeRule) Evaluate(_ context.Context, _ time.Time) ([]alerts.Fact, error) {
	return r.facts, r.err
}

// fakeAlertWriter records every UpsertFiring + MarkResolved call so
// tests can assert the diff cycle.
type fakeAlertWriter struct {
	upserts    []alerts.Fact
	resolves   []resolveCall
	upsertErr  error
	resolveErr error
}

type resolveCall struct {
	rule    string
	keep    []string
	now     time.Time
	resolve int64
}

func (w *fakeAlertWriter) UpsertFiring(_ context.Context, a *models.Alert, _ time.Time) (uuid.UUID, bool, error) {
	if w.upsertErr != nil {
		return uuid.Nil, false, w.upsertErr
	}
	w.upserts = append(w.upserts, alerts.Fact{
		NodeID:   a.NodeID,
		ScopeKey: a.ScopeKey,
		Severity: a.Severity,
		Message:  a.Message,
	})
	return uuid.New(), true, nil
}
func (w *fakeAlertWriter) MarkResolved(_ context.Context, rule string, keep []string, now time.Time) (int64, error) {
	if w.resolveErr != nil {
		return 0, w.resolveErr
	}
	cp := append([]string(nil), keep...)
	sort.Strings(cp)
	w.resolves = append(w.resolves, resolveCall{rule: rule, keep: cp, now: now, resolve: int64(len(keep))})
	return int64(len(keep)), nil
}

func TestEvaluator_TickUpsertsAndResolves(t *testing.T) {
	nodeA := uuid.New()
	rule := &fakeRule{
		name: "demo",
		facts: []alerts.Fact{
			{NodeID: &nodeA, ScopeKey: "scope-a", Severity: "warn", Message: "a"},
			{NodeID: &nodeA, ScopeKey: "scope-b", Severity: "error", Message: "b"},
		},
	}
	writer := &fakeAlertWriter{}
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules: []alerts.Rule{rule}, Alerts: writer,
		Interval: time.Minute,
		NowFn:    func() time.Time { return time.Date(2026, 4, 28, 0, 0, 0, 0, time.UTC) },
	})
	require.NoError(t, err)

	require.NoError(t, ev.Tick(context.Background()))
	require.Len(t, writer.upserts, 2)

	require.Len(t, writer.resolves, 1)
	got := writer.resolves[0]
	want := []string{"scope-a", "scope-b"}
	sort.Strings(want)
	assert.True(t, slices.Equal(got.keep, want),
		"keep slice should contain every emitted scope_key, got %v want %v", got.keep, want)
}

func TestEvaluator_OneFailingRuleDoesNotBlockOthers(t *testing.T) {
	nodeA := uuid.New()
	bad := &fakeRule{name: "bad", err: errors.New("evaluate failed")}
	good := &fakeRule{
		name: "good",
		facts: []alerts.Fact{{
			NodeID: &nodeA, ScopeKey: "k", Severity: "warn", Message: "ok",
		}},
	}
	writer := &fakeAlertWriter{}
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules: []alerts.Rule{bad, good}, Alerts: writer,
		Interval: time.Minute,
	})
	require.NoError(t, err)

	require.NoError(t, ev.Tick(context.Background()))
	// Bad rule did not produce any upserts, but good rule did.
	require.Len(t, writer.upserts, 1)
	assert.Equal(t, "k", writer.upserts[0].ScopeKey)

	// Bad rule's MarkResolved must NOT have been called — that would
	// silently resolve every alert for that rule on a transient error,
	// which is the wrong behaviour.
	for _, r := range writer.resolves {
		assert.NotEqual(t, "bad", r.rule, "bad rule must not trigger MarkResolved on evaluate failure")
	}
}

func TestEvaluator_EmptyFactSetResolvesEverythingForRule(t *testing.T) {
	rule := &fakeRule{name: "demo", facts: nil}
	writer := &fakeAlertWriter{}
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules: []alerts.Rule{rule}, Alerts: writer, Interval: time.Minute,
	})
	require.NoError(t, err)
	require.NoError(t, ev.Tick(context.Background()))
	require.Len(t, writer.resolves, 1)
	assert.Empty(t, writer.resolves[0].keep)
}

func TestEvaluator_FailedRefreshKeepsReportedScope(t *testing.T) {
	for _, tc := range []struct {
		name     string
		severity string
		metadata map[string]any
		writeErr error
	}{
		{name: "write failure", severity: models.AlertSeverityWarn, writeErr: errors.New("write failed")},
		{name: "invalid severity", severity: "invalid"},
		{name: "invalid metadata", severity: models.AlertSeverityWarn, metadata: map[string]any{"bad": make(chan int)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := &fakeRule{name: "demo", facts: []alerts.Fact{
				{ScopeKey: "still-present", Severity: tc.severity, Metadata: tc.metadata},
				{ScopeKey: "also-present", Severity: models.AlertSeverityWarn},
			}}
			writer := &fakeAlertWriter{upsertErr: tc.writeErr}
			ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
				Rules: []alerts.Rule{rule}, Alerts: writer, Interval: time.Minute,
			})
			require.NoError(t, err)
			require.NoError(t, ev.Tick(t.Context()))
			require.Len(t, writer.resolves, 1)
			assert.ElementsMatch(t, []string{"still-present", "also-present"}, writer.resolves[0].keep,
				"a failed refresh must not resolve or end the silence of a reported scope")
			if tc.writeErr == nil {
				require.Len(t, writer.upserts, 1)
				assert.Equal(t, "also-present", writer.upserts[0].ScopeKey)
			} else {
				assert.Empty(t, writer.upserts)
			}
		})
	}
}

func TestEvaluator_RejectsBadConstruction(t *testing.T) {
	_, err := alerts.NewEvaluator(alerts.EvaluatorDeps{Interval: time.Minute})
	assert.Error(t, err, "no rules should be rejected")

	_, err = alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules:    []alerts.Rule{&fakeRule{}},
		Interval: 0,
		Alerts:   &fakeAlertWriter{},
	})
	assert.Error(t, err, "zero interval should be rejected")
}
