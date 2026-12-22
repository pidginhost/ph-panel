package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AlertRepo is the storage interface the alert evaluator and notifier
// share. The (rule, scope_key) pair is unique at the DB level; UpsertFiring
// is the diff primitive — it inserts a fresh row or promotes a previously
// resolved one back to firing in a single round trip.
type AlertRepo struct {
	db *sql.DB
}

func NewAlertRepo(db *sql.DB) *AlertRepo {
	return &AlertRepo{db: db}
}

const alertColumns = `id, rule, scope_key, node_id, severity, message, metadata,
    first_fired_at, last_fired_at, resolved_at, silenced_reason,
    last_notified_at, notify_count`

func scanAlert(row interface {
	Scan(...interface{}) error
}) (*models.Alert, error) {
	var (
		a        models.Alert
		metadata []byte
	)
	if err := row.Scan(&a.ID, &a.Rule, &a.ScopeKey, &a.NodeID, &a.Severity,
		&a.Message, &metadata, &a.FirstFiredAt, &a.LastFiredAt,
		&a.ResolvedAt, &a.SilencedReason, &a.LastNotifiedAt, &a.NotifyCount); err != nil {
		return nil, err
	}
	a.Metadata = metadata
	return &a, nil
}

// UpsertFiring inserts a fresh `firing` row or promotes an existing one
// (clears resolved_at, refreshes severity / message / metadata, bumps
// last_fired_at). A silenced row stays silenced: the operator muted the
// condition, and the evaluator reporting it again is that same condition.
// MarkResolved ends the silence once the condition goes away. Returns the
// row's id and whether the row was newly inserted (vs. updated).
// A recurrence clears last_notified_at so it does not inherit the previous
// condition's notification delay.
//
// `now` is supplied by the caller so tests can pin time. In production
// callers pass time.Now().UTC().
func (r *AlertRepo) UpsertFiring(ctx context.Context, a *models.Alert, now time.Time) (uuid.UUID, bool, error) {
	if a == nil {
		return uuid.Nil, false, errors.New("repo: nil Alert")
	}
	if a.Rule == "" || a.ScopeKey == "" {
		return uuid.Nil, false, errors.New("repo: Alert.Rule and ScopeKey are required")
	}
	if a.Severity != models.AlertSeverityWarn && a.Severity != models.AlertSeverityError {
		return uuid.Nil, false, fmt.Errorf("repo: invalid severity %q", a.Severity)
	}
	metadata := a.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}

	// xmax = 0 in the row's hidden system columns iff the row was just
	// inserted; non-zero means we hit ON CONFLICT and updated. lib/pq
	// exposes it via SELECT, so we round-trip the id and the freshness
	// flag in one query.
	const q = `
		INSERT INTO alerts (rule, scope_key, node_id, severity, message, metadata,
		                    first_fired_at, last_fired_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
		ON CONFLICT (rule, scope_key) DO UPDATE SET
			node_id        = EXCLUDED.node_id,
			severity       = EXCLUDED.severity,
			message        = EXCLUDED.message,
			metadata       = EXCLUDED.metadata,
			last_fired_at  = EXCLUDED.last_fired_at,
			last_notified_at = CASE
				WHEN alerts.resolved_at IS NOT NULL AND alerts.silenced_reason IS NULL THEN NULL
				WHEN alerts.rule = 'static_storage_capacity' AND alerts.silenced_reason IS NULL
				     AND (EXCLUDED.metadata->'threshold' > alerts.metadata->'threshold'
				          OR (EXCLUDED.metadata ? 'unavailable' AND NOT (alerts.metadata ? 'unavailable')))
				THEN NULL
				ELSE alerts.last_notified_at
			END,
			resolved_at    = CASE WHEN alerts.silenced_reason IS NULL THEN NULL ELSE alerts.resolved_at END
		RETURNING id, (xmax = 0) AS inserted`
	var (
		id       uuid.UUID
		inserted bool
	)
	if err := r.db.QueryRowContext(ctx, q,
		a.Rule, a.ScopeKey, a.NodeID, a.Severity, a.Message,
		[]byte(metadata), now,
	).Scan(&id, &inserted); err != nil {
		return uuid.Nil, false, fmt.Errorf("upsert alert: %w", err)
	}
	return id, inserted, nil
}

// MarkResolved stamps resolved_at on every unresolved alert for `rule`
// whose scope_key is NOT in `keepScopes`. Returns the number of rows
// resolved. Used by the evaluator after each rule pass to retire alerts
// whose underlying fact has gone away.
//
// keepScopes is allowed to be empty — that resolves every open alert
// for the rule, which is the correct outcome when a rule produces zero
// facts on a tick.
//
// A silenced alert whose scope is gone ends its silence here, so the next
// time the condition appears it fires as a fresh alert. Its resolved_at and
// last_notified_at stay as the silence set them, which keeps the end of the
// silence from sending a resolution notification, and it is not counted.
func (r *AlertRepo) MarkResolved(ctx context.Context, rule string, keepScopes []string, now time.Time) (int64, error) {
	if rule == "" {
		return 0, errors.New("repo: rule required")
	}

	notKept, scopeArgs := notInScopes(keepScopes, 2)
	// Lock before reading the prior state so a concurrent Silence is not
	// counted as a normal resolution. Both transitions must commit together.
	// #nosec G202 -- notKept contains only positional placeholders.
	q := `WITH candidates AS (
		SELECT id, resolved_at FROM alerts
		WHERE rule = $1 AND (resolved_at IS NULL OR silenced_reason IS NOT NULL)` + notKept + `
		ORDER BY id FOR UPDATE
	), updated AS (
		UPDATE alerts AS a
		SET resolved_at = COALESCE(c.resolved_at, $2), silenced_reason = NULL
		FROM candidates AS c
		WHERE a.id = c.id
		RETURNING c.resolved_at IS NULL AS was_firing
	)
	SELECT COUNT(*) FROM updated WHERE was_firing`
	args := append([]interface{}{rule, now}, scopeArgs...)
	var n int64
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("mark resolved: %w", err)
	}
	return n, nil
}

// notInScopes returns a "scope_key NOT IN" filter for keepScopes whose
// placeholders follow the query's first `after` arguments, and their values.
// Only `$N` counters enter the query text, never caller data.
func notInScopes(keepScopes []string, after int) (string, []interface{}) {
	if len(keepScopes) == 0 {
		return "", nil
	}
	placeholders := make([]string, len(keepScopes))
	args := make([]interface{}, len(keepScopes))
	for i, scope := range keepScopes {
		placeholders[i] = fmt.Sprintf("$%d", after+i+1)
		args[i] = scope
	}
	return " AND scope_key NOT IN (" + strings.Join(placeholders, ",") + ")", args
}

// Silence is the manual "operator clicked silence" path. Sets
// resolved_at + silenced_reason + last_notified_at = now so the next
// notifier pass does not deliver a "resolved" notification for what was
// effectively an admin override.
func (r *AlertRepo) Silence(ctx context.Context, id uuid.UUID, reason string, now time.Time) error {
	if id == uuid.Nil {
		return errors.New("repo: id required")
	}
	if reason == "" {
		return errors.New("repo: silence reason required")
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE alerts
		 SET resolved_at = $2, silenced_reason = $3, last_notified_at = $2
		 WHERE id = $1 AND resolved_at IS NULL`,
		id, now, reason)
	if err != nil {
		return fmt.Errorf("silence alert: %w", err)
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrAlertNotOpen
	}
	return nil
}

// MarkNotified bumps last_notified_at and notify_count for the row.
// Called by the notifier after a successful deliver-to-all-channels
// pass. Failed deliveries do NOT call this so the next tick retries.
func (r *AlertRepo) MarkNotified(ctx context.Context, id uuid.UUID, now time.Time) error {
	if id == uuid.Nil {
		return errors.New("repo: id required")
	}
	// A delivery uses its tick's start time and may finish after Silence.
	// Moving the timestamp backwards would notify when that silence ends.
	_, err := r.db.ExecContext(ctx,
		`UPDATE alerts SET last_notified_at = GREATEST(last_notified_at, $2), notify_count = notify_count + 1
		 WHERE id = $1`, id, now)
	if err != nil {
		return fmt.Errorf("mark notified: %w", err)
	}
	return nil
}

// FindByID returns one alert by primary key, or nil/nil when absent.
func (r *AlertRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Alert, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT "+alertColumns+" FROM alerts WHERE id = $1", id)
	a, err := scanAlert(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find alert: %w", err)
	}
	return a, nil
}

// AlertFilter narrows the admin /fleet/alerts list. Zero values mean
// "do not filter on this dimension".
type AlertFilter struct {
	Rule     string
	Severity string
	NodeID   uuid.UUID
	State    string // "firing", "resolved", or "" for both
	Since    time.Time
	Until    time.Time
	Limit    int
	Offset   int
}

// List returns alerts matching the filter, newest first by last_fired_at.
// Firing Static storage alerts put the most urgent volume first so the
// Owner dashboard can show the top alert without fetching the entire fleet.
// Returns the slice and the total matching count (unbounded by limit).
func (r *AlertRepo) List(ctx context.Context, f AlertFilter) ([]models.Alert, int, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	var where []string
	var args []interface{}
	if f.Rule != "" {
		args = append(args, f.Rule)
		where = append(where, fmt.Sprintf("rule = $%d", len(args)))
	}
	if f.Severity != "" {
		args = append(args, f.Severity)
		where = append(where, fmt.Sprintf("severity = $%d", len(args)))
	}
	if f.NodeID != uuid.Nil {
		args = append(args, f.NodeID)
		where = append(where, fmt.Sprintf("node_id = $%d", len(args)))
	}
	switch f.State {
	case models.AlertStateFiring:
		where = append(where, "resolved_at IS NULL")
	case models.AlertStateResolved:
		where = append(where, "resolved_at IS NOT NULL")
	case "":
	default:
		return nil, 0, fmt.Errorf("repo: invalid state %q", f.State)
	}
	if !f.Since.IsZero() {
		args = append(args, f.Since)
		where = append(where, fmt.Sprintf("last_fired_at >= $%d", len(args)))
	}
	if !f.Until.IsZero() {
		args = append(args, f.Until)
		where = append(where, fmt.Sprintf("last_fired_at < $%d", len(args)))
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM alerts"+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count alerts: %w", err)
	}

	args = append(args, limit, f.Offset)
	ordering := " ORDER BY last_fired_at DESC, id"
	if f.Rule == "static_storage_capacity" && f.State == models.AlertStateFiring {
		ordering = ` ORDER BY CASE WHEN metadata ? 'unavailable' THEN '94'::jsonb
                          ELSE metadata->'threshold' END DESC NULLS LAST, last_fired_at DESC, id`
	}
	q := "SELECT " + alertColumns + " FROM alerts" + clause + ordering + // #nosec G202 -- positional placeholders
		fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list alerts: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan alert: %w", err)
		}
		out = append(out, *a)
	}
	return out, total, rows.Err()
}

// ListPendingNotify returns rows the notifier should attempt to deliver
// on this tick: either firing alerts that have never been notified or
// whose last_notified_at is older than reNotifyAfter, plus resolved
// rows whose resolved_at postdates last_notified_at (so the resolution
// has not been delivered yet).
//
// Silence sets last_notified_at to resolved_at, and late deliveries cannot
// move it backwards. Ending a silence therefore cannot notify a resolution.
func (r *AlertRepo) ListPendingNotify(ctx context.Context, reNotifyAfter time.Duration, now time.Time) ([]models.Alert, error) {
	cutoff := now.Add(-reNotifyAfter)
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+alertColumns+`
		 FROM alerts
		 WHERE
		     -- firing AND (never notified OR overdue for re-notify)
		     (resolved_at IS NULL AND (last_notified_at IS NULL OR last_notified_at < $1))
		  OR
		     -- resolution arrived after the last notify
		     (resolved_at IS NOT NULL
		       AND silenced_reason IS NULL
		       AND (last_notified_at IS NULL OR last_notified_at < resolved_at))
		 ORDER BY last_fired_at DESC`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("list pending notify: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("scan alert: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// ErrAlertNotOpen is returned by Silence when the target row is already
// resolved (or absent). The handler maps it to 404.
var ErrAlertNotOpen = errors.New("alert is not open")
