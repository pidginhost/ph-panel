package repo_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestOperationalReportRepoGenerateForDay(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	ensureOperationalReportsTable(t, db)

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	day := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	_, _ = db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, start)
	defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, start) //nolint:errcheck
	events := repo.NewNodeEventRepo(db)
	seedReportEvent(t, db, events, nodeID, "evt-service", "service_down", models.EventSeverityError, start.Add(2*time.Hour))
	seedReportEvent(t, db, events, nodeID, "evt-backup", "backup_failed", models.EventSeverityError, start.Add(3*time.Hour))
	// The backup service records a failed forget as backup_forget_failed.
	seedReportEvent(t, db, events, nodeID, "evt-forget", "backup_forget_failed", models.EventSeverityError, start.Add(3*time.Hour+time.Minute))
	seedReportEvent(t, db, events, nodeID, "evt-warn", "runtime_progress", models.EventSeverityWarn, start.Add(4*time.Hour))
	seedReportEvent(t, db, events, nodeID, "evt-old", "service_down", models.EventSeverityError, start.Add(-time.Hour))

	r := repo.NewOperationalReportRepo(db)
	report, err := r.GenerateForDay(t.Context(), day)
	if err != nil {
		t.Fatalf("generate report: %v", err)
	}
	if report.EventCount != 4 {
		t.Fatalf("event count = %d, want 4", report.EventCount)
	}
	if report.ErrorEventCount != 3 {
		t.Fatalf("error count = %d, want 3", report.ErrorEventCount)
	}
	if report.WarningEventCount != 1 {
		t.Fatalf("warning count = %d, want 1", report.WarningEventCount)
	}
	if report.ServiceDownCount != 1 {
		t.Fatalf("service down count = %d, want 1", report.ServiceDownCount)
	}
	if report.BackupFailureCount != 2 {
		t.Fatalf("backup failure count = %d, want 2", report.BackupFailureCount)
	}
	if report.EventTypeCounts["service_down"] != 1 || report.EventTypeCounts["backup_failed"] != 1 {
		t.Fatalf("unexpected event type counts: %#v", report.EventTypeCounts)
	}
	if report.SeverityCounts[models.EventSeverityError] != 3 || report.SeverityCounts[models.EventSeverityWarn] != 1 {
		t.Fatalf("unexpected severity counts: %#v", report.SeverityCounts)
	}

	got, err := r.ListRecent(t.Context(), 1, day)
	if err != nil {
		t.Fatalf("list reports: %v", err)
	}
	if len(got) == 0 || got[0].ID != report.ID {
		t.Fatalf("expected generated report in list, got %#v", got)
	}
}

func ensureOperationalReportsTable(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `
		CREATE TABLE IF NOT EXISTS operational_reports (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			report_date date NOT NULL UNIQUE,
			period_start timestamptz NOT NULL,
			period_end timestamptz NOT NULL,
			node_count integer NOT NULL DEFAULT 0,
			event_count integer NOT NULL DEFAULT 0,
			error_event_count integer NOT NULL DEFAULT 0,
			warning_event_count integer NOT NULL DEFAULT 0,
			unresolved_event_count integer NOT NULL DEFAULT 0,
			service_down_count integer NOT NULL DEFAULT 0,
			backup_failure_count integer NOT NULL DEFAULT 0,
			event_type_counts jsonb NOT NULL DEFAULT '{}',
			severity_counts jsonb NOT NULL DEFAULT '{}',
			generated_at timestamptz NOT NULL DEFAULT now()
		)`)
	if err != nil {
		t.Fatalf("ensure operational_reports table: %v", err)
	}
}

func seedReportEvent(t *testing.T, db *sql.DB, events *repo.NodeEventRepo, nodeID uuid.UUID, eventID, eventType, severity string, receivedAt time.Time) string {
	t.Helper()
	fullEventID := eventID + "-" + uuid.NewString()
	_, err := events.Insert(t.Context(), &models.NodeEvent{
		NodeID:     nodeID,
		EventID:    fullEventID,
		EventType:  eventType,
		Severity:   severity,
		Message:    eventType,
		Metadata:   json.RawMessage(`{}`),
		OccurredAt: receivedAt,
	})
	if err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE node_events SET received_at = $1 WHERE node_id = $2 AND event_id = $3`, receivedAt, nodeID, fullEventID); err != nil {
		t.Fatalf("set received_at: %v", err)
	}
	return fullEventID
}

// The admin page regenerates the whole window on every load, and the
// generator reads node_events. Once retention prunes those rows a
// regeneration would overwrite a correct historical report with zeroes,
// so a day that already has a stored report is left alone. Only the
// current day is still accumulating and gets rewritten.
func TestOperationalReportRepoGenerateRecentKeepsStoredHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	ensureOperationalReportsTable(t, db)

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	now := time.Date(2026, 6, 20, 15, 0, 0, 0, time.UTC)
	yesterday := time.Date(2026, 6, 19, 0, 0, 0, 0, time.UTC)
	today := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	for _, day := range []time.Time{yesterday, today} {
		_, _ = db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day)
		defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day) //nolint:errcheck
	}

	events := repo.NewNodeEventRepo(db)
	firstEventID := seedReportEvent(t, db, events, nodeID, "keep-1", "service_down", models.EventSeverityError, yesterday.Add(2*time.Hour))
	seedReportEvent(t, db, events, nodeID, "keep-2", "service_down", models.EventSeverityError, yesterday.Add(3*time.Hour))

	r := repo.NewOperationalReportRepo(db)
	if err := r.GenerateRecent(t.Context(), 2, now); err != nil {
		t.Fatalf("generate recent: %v", err)
	}

	if got := storedReportEventCount(t, db, yesterday); got != 2 {
		t.Fatalf("event count after first generate = %d, want 2", got)
	}

	// A concurrent prune can run after GenerateRecent has observed that
	// the day needs a report but before its aggregates execute. A partial
	// regeneration must not replace the fuller report another caller
	// completed first.
	_, err := db.ExecContext(t.Context(),
		`DELETE FROM node_events WHERE node_id = $1 AND event_id = $2`, nodeID, firstEventID)
	require.NoError(t, err)
	regenerated, err := r.GenerateForDay(t.Context(), yesterday)
	require.NoError(t, err)
	assert.Equal(t, 2, regenerated.EventCount)

	// Retention removes the source rows a couple of weeks later.
	if _, err := db.ExecContext(t.Context(),
		`DELETE FROM node_events WHERE node_id = $1`, nodeID); err != nil {
		t.Fatalf("prune events: %v", err)
	}
	if err := r.GenerateRecent(t.Context(), 2, now); err != nil {
		t.Fatalf("regenerate recent: %v", err)
	}

	if got := storedReportEventCount(t, db, yesterday); got != 2 {
		t.Fatalf("event count = %d, want 2; a completed day must not be recomputed from pruned events", got)
	}
}

// A report written while its day was still running counts only the events
// received by then. Once the day has ended it must be generated again, or
// the summary stays frozen at that partial snapshot.
func TestOperationalReportRepoGenerateRecentRegeneratesDayStoredBeforeItEnded(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	ensureOperationalReportsTable(t, db)

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	now := time.Date(2026, 8, 21, 9, 0, 0, 0, time.UTC)
	yesterday := time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC)
	today := time.Date(2026, 8, 21, 0, 0, 0, 0, time.UTC)
	for _, day := range []time.Time{yesterday, today} {
		_, _ = db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day)
		defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day) //nolint:errcheck
	}

	events := repo.NewNodeEventRepo(db)
	seedReportEvent(t, db, events, nodeID, "morning", "service_down", models.EventSeverityError, yesterday.Add(2*time.Hour))
	// Someone opened the reports page at noon, when one event had arrived.
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO operational_reports (report_date, period_start, period_end, event_count, generated_at)
		VALUES ($1, $2, $3, 1, $4)`, yesterday, yesterday, yesterday.AddDate(0, 0, 1), yesterday.Add(12*time.Hour))
	require.NoError(t, err)
	evening := seedReportEvent(t, db, events, nodeID, "evening", "service_down", models.EventSeverityError, yesterday.Add(20*time.Hour))

	r := repo.NewOperationalReportRepo(db)
	require.NoError(t, r.GenerateRecent(t.Context(), 2, now))
	assert.Equal(t, 2, storedReportEventCount(t, db, yesterday))

	// The regenerated report covers the whole day, so it is final: a later
	// prune of its source rows leaves it alone.
	_, err = db.ExecContext(t.Context(),
		`DELETE FROM node_events WHERE node_id = $1 AND event_id = $2`, nodeID, evening)
	require.NoError(t, err)
	require.NoError(t, r.GenerateRecent(t.Context(), 2, now))
	assert.Equal(t, 2, storedReportEventCount(t, db, yesterday))
}

// A generation that starts before midnight and finishes after midnight is
// still partial. Its completion marker must date the reads, not the write.
func TestOperationalReportRepoDatesGenerationBeforeReadingEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	ensureOperationalReportsTable(t, db)
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	day := time.Date(2026, 8, 22, 0, 0, 0, 0, time.UTC)
	_, err := db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day)
	require.NoError(t, err)
	defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day) //nolint:errcheck
	seedReportEvent(t, db, repo.NewNodeEventRepo(db), nodeID, "snapshot", "service_down", models.EventSeverityError, day.Add(time.Hour))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	blocker, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer blocker.Rollback() //nolint:errcheck
	_, err = blocker.ExecContext(ctx, `LOCK TABLE node_events IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	var beforeGeneration time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&beforeGeneration))

	type result struct {
		report *models.OperationalReport
		err    error
	}
	done := make(chan result, 1)
	go func() {
		report, err := repo.NewOperationalReportRepo(db).GenerateForDay(ctx, day)
		done <- result{report, err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_locks WHERE relation = 'node_events'::regclass AND NOT granted
		)`).Scan(&waiting)
		require.NoError(t, err)
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("generator did not reach the blocked event read")
		case <-ticker.C:
		}
	}
	var beforeRead time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&beforeRead))
	require.NoError(t, blocker.Commit())

	got := <-done
	require.NoError(t, got.err)
	require.NotNil(t, got.report)
	assert.Equal(t, 1, got.report.EventCount)
	assert.False(t, got.report.GeneratedAt.Before(beforeGeneration), "generation time must be fresh")
	assert.True(t, got.report.GeneratedAt.Before(beforeRead),
		"generated_at %s must precede the event reads at %s", got.report.GeneratedAt, beforeRead)
}

func TestOperationalReportRepoGenerateRecentDoesNotFreezeEmptyDays(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	ensureOperationalReportsTable(t, db)

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	now := time.Date(2026, 7, 20, 15, 0, 0, 0, time.UTC)
	yesterday := dayOnly(now.AddDate(0, 0, -1))
	today := dayOnly(now)
	for _, day := range []time.Time{yesterday, today} {
		_, _ = db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day)
		defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, day) //nolint:errcheck
	}

	r := repo.NewOperationalReportRepo(db)
	require.NoError(t, r.GenerateRecent(t.Context(), 2, now))
	assert.False(t, operationalReportExists(t, db, yesterday))
	assert.False(t, operationalReportExists(t, db, today))

	// Simulate an empty placeholder left by the old generator. It must
	// not make the completed day look final when a source row arrives.
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO operational_reports (report_date, period_start, period_end)
		VALUES ($1, $2, $3)`, yesterday, yesterday, yesterday.AddDate(0, 0, 1))
	require.NoError(t, err)
	events := repo.NewNodeEventRepo(db)
	seedReportEvent(t, db, events, nodeID, "late", "service_down", models.EventSeverityError, yesterday.Add(time.Hour))
	require.NoError(t, r.GenerateRecent(t.Context(), 2, now))
	assert.Equal(t, 1, storedReportEventCount(t, db, yesterday))

	outsideWindow := dayOnly(now.AddDate(0, 0, -30))
	_, _ = db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, outsideWindow)
	defer db.ExecContext(t.Context(), `DELETE FROM operational_reports WHERE report_date = $1`, outsideWindow) //nolint:errcheck
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO operational_reports (report_date, period_start, period_end, event_count)
		VALUES ($1, $2, $3, 1)`, outsideWindow, outsideWindow, outsideWindow.AddDate(0, 0, 1))
	require.NoError(t, err)

	reports, err := r.ListRecent(t.Context(), 2, now)
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.Equal(t, yesterday, dayOnly(reports[0].ReportDate))
}

func operationalReportExists(t *testing.T, db *sql.DB, day time.Time) bool {
	t.Helper()
	var exists bool
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT EXISTS (SELECT 1 FROM operational_reports WHERE report_date = $1)`, day).Scan(&exists))
	return exists
}

func dayOnly(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func storedReportEventCount(t *testing.T, db *sql.DB, day time.Time) int {
	t.Helper()
	var count int
	err := db.QueryRowContext(t.Context(),
		`SELECT event_count FROM operational_reports WHERE report_date = $1`, day).Scan(&count)
	if err != nil {
		t.Fatalf("read stored report for %s: %v", day, err)
	}
	return count
}
