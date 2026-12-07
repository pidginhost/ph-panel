package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type OperationalReportRepo struct {
	db *sql.DB
}

func NewOperationalReportRepo(db *sql.DB) *OperationalReportRepo {
	return &OperationalReportRepo{db: db}
}

// GenerateRecent fills in the reports for the last N days.
//
// A day whose stored report generation started after the day ended is left
// alone. The generator reads node_events, and retention prunes those rows
// long before a 90-day window ends, so recomputing such a day would
// overwrite a correct report with whatever survived the prune. A report
// started while its day was still running is regenerated, and so is
// the current day on every call.
func (r *OperationalReportRepo) GenerateRecent(ctx context.Context, days int, now time.Time) error {
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		days = 90
	}
	today := dayStart(now)
	from := today.AddDate(0, 0, -(days - 1))
	if err := r.deleteEmptyReports(ctx, from, today); err != nil {
		return err
	}
	complete, err := r.completeReportDates(ctx, from, today)
	if err != nil {
		return err
	}
	sources, err := r.sourceEventDates(ctx, from, today)
	if err != nil {
		return err
	}
	for i := days - 1; i >= 0; i-- {
		day := today.AddDate(0, 0, -i)
		if i > 0 && complete[day] {
			continue
		}
		if !sources[day] {
			continue
		}
		if _, err := r.GenerateForDay(ctx, day); err != nil {
			return err
		}
	}
	return nil
}

// deleteEmptyReports removes placeholders produced by older generator
// code. No-event days are represented by no row; otherwise an empty
// completed report can prevent a later source row from being counted.
func (r *OperationalReportRepo) deleteEmptyReports(ctx context.Context, from, to time.Time) error {
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM operational_reports
		WHERE report_date >= $1 AND report_date <= $2 AND event_count = 0`,
		dateKey(from), dateKey(to)); err != nil {
		return fmt.Errorf("delete empty operational reports: %w", err)
	}
	return nil
}

// sourceEventDates returns only days that still have source rows. This
// avoids both storing empty reports and running the report aggregates
// once per empty day on every retention tick.
func (r *OperationalReportRepo) sourceEventDates(ctx context.Context, from, to time.Time) (map[time.Time]bool, error) {
	rows, err := r.db.QueryContext(ctx, `
		WITH bounds AS (
			SELECT ($1::timestamptz AT TIME ZONE 'UTC')::date AS first_day,
			       ($2::timestamptz AT TIME ZONE 'UTC')::date AS last_day
		)
		SELECT bounds.first_day + offsets.n
		FROM bounds
		CROSS JOIN LATERAL generate_series(0, bounds.last_day - bounds.first_day) AS offsets(n)
		WHERE EXISTS (
			SELECT 1 FROM node_events
			WHERE received_at >= (bounds.first_day + offsets.n)::timestamp AT TIME ZONE 'UTC'
			  AND received_at < (bounds.first_day + offsets.n + 1)::timestamp AT TIME ZONE 'UTC'
		)`, from, to)
	if err != nil {
		return nil, fmt.Errorf("list operational report source dates: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	out := make(map[time.Time]bool)
	for rows.Next() {
		var day time.Time
		if err := rows.Scan(&day); err != nil {
			return nil, fmt.Errorf("scan operational report source date: %w", err)
		}
		out[dayStart(day)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list operational report source dates: %w", err)
	}
	return out, nil
}

// completeReportDates returns which days in [from, to] have a report
// started after the day ended, so a complete day is not recomputed.
func (r *OperationalReportRepo) completeReportDates(ctx context.Context, from, to time.Time) (map[time.Time]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT report_date FROM operational_reports
		 WHERE report_date >= $1 AND report_date <= $2 AND generated_at >= period_end`,
		dateKey(from), dateKey(to))
	if err != nil {
		return nil, fmt.Errorf("list stored report dates: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	out := make(map[time.Time]bool)
	for rows.Next() {
		var day time.Time
		if err := rows.Scan(&day); err != nil {
			return nil, fmt.Errorf("scan report date: %w", err)
		}
		out[dayStart(day.UTC())] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stored report dates: %w", err)
	}
	return out, nil
}

func (r *OperationalReportRepo) GenerateForDay(ctx context.Context, day time.Time) (*models.OperationalReport, error) {
	start := dayStart(day)
	end := start.AddDate(0, 0, 1)

	report := &models.OperationalReport{
		ReportDate:      start,
		PeriodStart:     start,
		PeriodEnd:       end,
		EventTypeCounts: make(map[string]int64),
		SeverityCounts:  make(map[string]int64),
	}
	// A read started before midnight is incomplete even if persistence
	// happens after midnight. Use the database clock, as received_at does.
	if err := r.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&report.GeneratedAt); err != nil {
		return nil, fmt.Errorf("operational report generation time: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&report.NodeCount); err != nil {
		return nil, fmt.Errorf("operational report node count: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE severity = 'error'),
			COUNT(*) FILTER (WHERE severity = 'warn'),
			COUNT(*) FILTER (WHERE severity IN ('error', 'warn') AND resolved_at IS NULL),
			COUNT(*) FILTER (WHERE event_type = 'service_down'),
			COUNT(*) FILTER (WHERE event_type IN ('backup_failed', 'restore_failed', 'backup_forget_failed'))
		FROM node_events
		WHERE received_at >= $1 AND received_at < $2`,
		start, end,
	).Scan(
		&report.EventCount,
		&report.ErrorEventCount,
		&report.WarningEventCount,
		&report.UnresolvedEventCount,
		&report.ServiceDownCount,
		&report.BackupFailureCount,
	); err != nil {
		return nil, fmt.Errorf("operational report event counts: %w", err)
	}
	if report.EventCount == 0 {
		return report, nil
	}
	var err error
	report.EventTypeCounts, err = r.countsBy(ctx, "event_type", start, end)
	if err != nil {
		return nil, err
	}
	report.SeverityCounts, err = r.countsBy(ctx, "severity", start, end)
	if err != nil {
		return nil, err
	}
	return r.upsert(ctx, report)
}

func (r *OperationalReportRepo) ListRecent(ctx context.Context, days int, now time.Time) ([]models.OperationalReport, error) {
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		days = 90
	}
	today := dayStart(now)
	from := today.AddDate(0, 0, -(days - 1))
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, report_date, period_start, period_end, node_count, event_count,
		       error_event_count, warning_event_count, unresolved_event_count,
		       service_down_count, backup_failure_count, event_type_counts,
		       severity_counts, generated_at
		FROM operational_reports
		WHERE report_date >= $1 AND report_date <= $2
		ORDER BY report_date DESC
		LIMIT $3`, dateKey(from), dateKey(today), days)
	if err != nil {
		return nil, fmt.Errorf("list operational reports: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.OperationalReport
	for rows.Next() {
		report, err := scanOperationalReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, report)
	}
	return out, rows.Err()
}

func (r *OperationalReportRepo) countsBy(ctx context.Context, column string, start, end time.Time) (map[string]int64, error) {
	query := fmt.Sprintf(`
		SELECT %s, COUNT(*)
		FROM node_events
		WHERE received_at >= $1 AND received_at < $2
		GROUP BY %s`, column, column) // #nosec G201 -- column is a caller-controlled constant.
	rows, err := r.db.QueryContext(ctx, query, start, end)
	if err != nil {
		return nil, fmt.Errorf("operational report counts by %s: %w", column, err)
	}
	defer rows.Close() //nolint:errcheck

	out := make(map[string]int64)
	for rows.Next() {
		var key string
		var count int64
		if err := rows.Scan(&key, &count); err != nil {
			return nil, fmt.Errorf("scan operational report counts by %s: %w", column, err)
		}
		out[key] = count
	}
	return out, rows.Err()
}

func (r *OperationalReportRepo) upsert(ctx context.Context, report *models.OperationalReport) (*models.OperationalReport, error) {
	eventTypes, err := json.Marshal(report.EventTypeCounts)
	if err != nil {
		return nil, fmt.Errorf("marshal event type counts: %w", err)
	}
	severities, err := json.Marshal(report.SeverityCounts)
	if err != nil {
		return nil, fmt.Errorf("marshal severity counts: %w", err)
	}
	// Report generation and retention can overlap across the admin
	// handler and background pruner. Once a fuller snapshot exists, a
	// concurrent generator that observed already-pruned source rows must
	// not replace it. Equal counts still update so resolution totals and
	// today's category counts can converge.
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO operational_reports (
			report_date, period_start, period_end, node_count, event_count,
			error_event_count, warning_event_count, unresolved_event_count,
			service_down_count, backup_failure_count, event_type_counts,
			severity_counts, generated_at
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (report_date) DO UPDATE SET
			period_start = EXCLUDED.period_start,
			period_end = EXCLUDED.period_end,
			node_count = EXCLUDED.node_count,
			event_count = EXCLUDED.event_count,
			error_event_count = EXCLUDED.error_event_count,
			warning_event_count = EXCLUDED.warning_event_count,
			unresolved_event_count = EXCLUDED.unresolved_event_count,
			service_down_count = EXCLUDED.service_down_count,
			backup_failure_count = EXCLUDED.backup_failure_count,
			event_type_counts = EXCLUDED.event_type_counts,
			severity_counts = EXCLUDED.severity_counts,
			generated_at = EXCLUDED.generated_at
		WHERE EXCLUDED.event_count >= operational_reports.event_count
		RETURNING id, report_date, period_start, period_end, node_count, event_count,
		          error_event_count, warning_event_count, unresolved_event_count,
		          service_down_count, backup_failure_count, event_type_counts,
		          severity_counts, generated_at`,
		report.ReportDate,
		report.PeriodStart,
		report.PeriodEnd,
		report.NodeCount,
		report.EventCount,
		report.ErrorEventCount,
		report.WarningEventCount,
		report.UnresolvedEventCount,
		report.ServiceDownCount,
		report.BackupFailureCount,
		eventTypes,
		severities,
		report.GeneratedAt,
	)
	got, err := scanOperationalReport(row)
	if errors.Is(err, sql.ErrNoRows) {
		return r.getByDate(ctx, report.ReportDate)
	}
	if err != nil {
		return nil, fmt.Errorf("upsert operational report: %w", err)
	}
	return &got, nil
}

func (r *OperationalReportRepo) getByDate(ctx context.Context, day time.Time) (*models.OperationalReport, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, report_date, period_start, period_end, node_count, event_count,
		       error_event_count, warning_event_count, unresolved_event_count,
		       service_down_count, backup_failure_count, event_type_counts,
		       severity_counts, generated_at
		FROM operational_reports
		WHERE report_date = $1`, dateKey(day))
	report, err := scanOperationalReport(row)
	if err != nil {
		return nil, fmt.Errorf("read operational report after retained upsert: %w", err)
	}
	return &report, nil
}

type operationalReportScanner interface {
	Scan(dest ...any) error
}

func scanOperationalReport(row operationalReportScanner) (models.OperationalReport, error) {
	var report models.OperationalReport
	var eventTypes []byte
	var severities []byte
	if err := row.Scan(
		&report.ID,
		&report.ReportDate,
		&report.PeriodStart,
		&report.PeriodEnd,
		&report.NodeCount,
		&report.EventCount,
		&report.ErrorEventCount,
		&report.WarningEventCount,
		&report.UnresolvedEventCount,
		&report.ServiceDownCount,
		&report.BackupFailureCount,
		&eventTypes,
		&severities,
		&report.GeneratedAt,
	); err != nil {
		return models.OperationalReport{}, err
	}
	if err := json.Unmarshal(eventTypes, &report.EventTypeCounts); err != nil {
		return models.OperationalReport{}, fmt.Errorf("unmarshal event type counts: %w", err)
	}
	if err := json.Unmarshal(severities, &report.SeverityCounts); err != nil {
		return models.OperationalReport{}, fmt.Errorf("unmarshal severity counts: %w", err)
	}
	return report, nil
}

func dayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func dateKey(t time.Time) string {
	return dayStart(t).Format(time.DateOnly)
}
