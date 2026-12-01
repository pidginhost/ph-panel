package indexsync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestSyncLag_PerfBudget drives the full F3 spec scenario through
// the harness and asserts the panel-side budget:
//
//	P50 <= 500 ms
//	P99 <= 5 s
//
// The default scenario compresses the spec's 5-minute wall time
// down to 5 seconds so `go test -race` stays fast in CI; operators
// running on the test VMs override WEBMAIL_PERF_DURATION=5m for
// the real-time run. Either way the budget assertion fires.
//
// On failure the error message records P50 + P99 with milli-grain
// precision so the operator can diff against the dump file in
// evidence/.
func TestSyncLag_PerfBudget(t *testing.T) {
	scenario, err := ScenarioFromEnv(os.LookupEnv)
	require.NoError(t, err)
	t.Logf("scenario: mailboxes=%d writes_per_min=%d logical=%s wall=%s seed=%d total_events=%d interval=%s",
		scenario.Mailboxes, scenario.WritesPerMinute, scenario.LogicalDuration,
		scenario.WallDuration, scenario.Seed, scenario.TotalEvents(), scenario.EventInterval())

	mailboxes := BuildMailboxes(scenario)
	resolver := NewMailboxResolver(mailboxes)
	store := NewMemStore()
	consumer := newQuietConsumer(store, resolver)
	hist := NewHistogram(defaultBuckets)

	agent := NewFakeAgent(scenario)
	defer agent.Close()
	tailer := NewTailer(agent.URL(), consumer, hist)
	tailer.client = agent.Client()

	runCtx, cancelRun := context.WithTimeout(t.Context(), scenario.WallDuration*4+10*time.Second)
	defer cancelRun()

	var (
		applied int
		tailErr error
		wg      sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		applied, tailErr = tailer.Run(runCtx)
	}()

	gen := RecipientEventGen(scenario, mailboxes)
	require.NoError(t, agent.EmitAll(runCtx, gen))

	wg.Wait()
	require.NoError(t, tailErr)
	require.Equal(t, scenario.TotalEvents(), applied,
		"tailer must apply every emitted event before computing the budget")

	p50 := hist.Percentile(0.50)
	p99 := hist.Percentile(0.99)
	t.Logf("observed lag: P50=%s P99=%s max=%s n=%d",
		roundSeconds(p50), roundSeconds(p99), roundSeconds(hist.Snapshot().MaxObservation), hist.Snapshot().TotalCount)

	dumpPath := writeEvidence(t, hist, scenario)
	t.Logf("evidence dump: %s", dumpPath)

	// Hard assertions with the budget the spec pins. Use require
	// so a single budget miss fails the run loudly with both
	// percentiles in the message.
	require.LessOrEqualf(t, p50, 500*time.Millisecond,
		"P50 budget breached: got %s, budget 500ms (P99=%s, n=%d, evidence=%s)",
		roundSeconds(p50), roundSeconds(p99), hist.Snapshot().TotalCount, dumpPath)
	require.LessOrEqualf(t, p99, 5*time.Second,
		"P99 budget breached: got %s, budget 5s (P50=%s, n=%d, evidence=%s)",
		roundSeconds(p99), roundSeconds(p50), hist.Snapshot().TotalCount, dumpPath)
}

// writeEvidence dumps the histogram in Prometheus exposition
// format under evidence/sync-lag-<timestamp>.txt next to the
// harness sources. The directory ships with the repo; the
// timestamp-named file is operator-side artefact so it stays
// untracked (.gitignore is in evidence/).
func writeEvidence(t *testing.T, h *Histogram, s Scenario) string {
	t.Helper()
	dir := evidenceDir(t)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	name := fmt.Sprintf("sync-lag-%s.txt", time.Now().UTC().Format("20060102T150405Z"))
	path := filepath.Join(dir, name)
	// #nosec G304 -- path is composed from the package's own source
	// directory plus a self-generated UTC timestamp; no user input
	// crosses the file boundary.
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	labels := map[string]string{
		"scenario":          "sync-lag",
		"mailboxes":         strconv.Itoa(s.Mailboxes),
		"writes_per_minute": strconv.Itoa(s.WritesPerMinute),
		"logical_duration":  s.LogicalDuration.String(),
		"wall_duration":     s.WallDuration.String(),
		"seed":              strconv.FormatUint(s.Seed, 10),
	}
	require.NoError(t, h.Dump(f, "webmail_index_sync_lag_seconds",
		"end-to-end webmail index sync lag (F3 perf budget run)",
		labels))
	return path
}

// evidenceDir resolves the harness's evidence/ directory next to
// the test source, regardless of the test runner's cwd. The
// runtime.Caller path gives us the source file's directory at
// compile time; the relative `evidence/` sibling is the
// convention the F3 plan documented.
func evidenceDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller must report the test source path")
	return filepath.Join(filepath.Dir(file), "evidence")
}
