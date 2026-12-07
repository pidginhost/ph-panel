package retention_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/retention"
)

type fakeStore struct {
	generatedDays  int
	generateErr    error
	eventRetention repo.EventRetention
	eventsPruned   int64
	metricCutoff   time.Time
	metricsPruned  int64
	credCutoff     time.Time
	credsPruned    int64
	csmCutoff      time.Time
	order          []string
}

func (f *fakeStore) GenerateRecent(_ context.Context, days int, _ time.Time) error {
	f.order = append(f.order, "generate")
	f.generatedDays = days
	return f.generateErr
}

func (f *fakeStore) PruneByRetention(_ context.Context, _ time.Time, r repo.EventRetention) (int64, error) {
	f.order = append(f.order, "prune-events")
	f.eventRetention = r
	return f.eventsPruned, nil
}

func (f *fakeStore) PruneOlderThan(_ context.Context, cutoff time.Time) (int64, error) {
	f.order = append(f.order, "prune-metrics")
	f.metricCutoff = cutoff
	return f.metricsPruned, nil
}

func (f *fakeStore) PruneUnrevealedCredentials(_ context.Context, cutoff time.Time) (int64, error) {
	f.order = append(f.order, "prune-credentials")
	f.credCutoff = cutoff
	return f.credsPruned, nil
}

func (f *fakeStore) PruneBefore(_ context.Context, cutoff time.Time) (int64, int64, error) {
	f.order = append(f.order, "prune-csm")
	f.csmCutoff = cutoff
	return 0, 0, nil
}

func newPruner(t *testing.T, store *fakeStore, policy retention.Policy) *retention.Pruner {
	t.Helper()
	p, err := retention.NewPruner(retention.Deps{
		Reports:     store,
		Events:      store,
		Metrics:     store,
		Credentials: store,
		Policy:      policy,
		Interval:    time.Hour,
	})
	require.NoError(t, err)
	return p
}

func defaultPolicy() retention.Policy {
	return retention.Policy{
		Info:                 14 * 24 * time.Hour,
		Warn:                 90 * 24 * time.Hour,
		Error:                180 * 24 * time.Hour,
		Metrics:              7 * 24 * time.Hour,
		MigrationCredentials: 7 * 24 * time.Hour,
	}
}

// The operational reports are generated from node_events, so they have
// to be written before the rows they summarise are deleted. Getting this
// order wrong loses a day of history the first time the prune outruns a
// visit to the reports page.
func TestPruneGeneratesReportsBeforeDeleting(t *testing.T) {
	store := &fakeStore{}
	p := newPruner(t, store, defaultPolicy())

	require.NoError(t, p.PruneOnce(context.Background()))

	assert.Equal(t, []string{"generate", "prune-events", "prune-metrics", "prune-credentials"}, store.order)
	assert.Equal(t, 90, store.generatedDays,
		"the report window is 90 days, so every day that is about to be pruned already has a report")
}

func TestPrunePassesTheConfiguredWindows(t *testing.T) {
	store := &fakeStore{}
	policy := defaultPolicy()
	p := newPruner(t, store, policy)
	now := time.Now()

	require.NoError(t, p.PruneOnce(context.Background()))

	assert.Equal(t, repo.EventRetention{Info: policy.Info, Warn: policy.Warn, Error: policy.Error},
		store.eventRetention)
	assert.WithinDuration(t, now.Add(-policy.Metrics), store.metricCutoff, time.Minute)
	assert.WithinDuration(t, now.Add(-policy.MigrationCredentials), store.credCutoff, time.Minute,
		"an unrevealed credential blob is cleared once its window closes")
}

// A panel with no cPanel import history has nothing to sweep, so the pass is
// skipped rather than failing the prune.
func TestPruneSkipsCredentialsWhenNoStoreIsWired(t *testing.T) {
	store := &fakeStore{}
	p, err := retention.NewPruner(retention.Deps{
		Reports:  store,
		Events:   store,
		Metrics:  store,
		Policy:   defaultPolicy(),
		Interval: time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, p.PruneOnce(context.Background()))
	assert.Equal(t, []string{"generate", "prune-events", "prune-metrics"}, store.order)
}

// A failed report generation must not be followed by a delete: the
// summaries would be missing for exactly the rows that go away.
func TestPruneStopsWhenReportGenerationFails(t *testing.T) {
	store := &fakeStore{generateErr: errors.New("boom")}
	p := newPruner(t, store, defaultPolicy())

	err := p.PruneOnce(context.Background())
	require.Error(t, err)
	assert.Equal(t, []string{"generate"}, store.order)
}

// CSM findings and verdicts age out on their own window, after the fleet
// tables, in the same pass.
func TestPruneDeletesCSMRowsPastTheirWindow(t *testing.T) {
	store := &fakeStore{}
	policy := defaultPolicy()
	policy.CSM = 30 * 24 * time.Hour
	p, err := retention.NewPruner(retention.Deps{
		Reports: store, Events: store, Metrics: store, Credentials: store, CSM: store,
		Policy: policy, Interval: time.Hour,
	})
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, p.PruneOnce(context.Background()))
	assert.Equal(t, []string{"generate", "prune-events", "prune-metrics", "prune-credentials", "prune-csm"}, store.order)
	assert.WithinDuration(t, now.Add(-policy.CSM), store.csmCutoff, time.Minute)
}

// A zero CSM window keeps every finding and verdict.
func TestPruneKeepsCSMRowsWhenTheWindowIsZero(t *testing.T) {
	store := &fakeStore{}
	p, err := retention.NewPruner(retention.Deps{
		Reports: store, Events: store, Metrics: store, CSM: store,
		Policy: defaultPolicy(), Interval: time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, p.PruneOnce(context.Background()))
	assert.NotContains(t, store.order, "prune-csm")
}

// A policy that prunes only CSM rows is still a policy.
func TestNewPrunerAcceptsACSMOnlyPolicy(t *testing.T) {
	store := &fakeStore{}
	_, err := retention.NewPruner(retention.Deps{
		Reports: store, Events: store, Metrics: store, CSM: store,
		Policy: retention.Policy{CSM: time.Hour}, Interval: time.Hour,
	})
	require.NoError(t, err)
}

func TestNewPrunerRejectsAnEmptyPolicy(t *testing.T) {
	store := &fakeStore{}
	_, err := retention.NewPruner(retention.Deps{
		Reports:  store,
		Events:   store,
		Metrics:  store,
		Interval: time.Hour,
	})
	require.Error(t, err)
}
