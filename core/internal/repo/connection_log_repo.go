package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type ConnectionLogRepo struct {
	db *sql.DB
}

func NewConnectionLogRepo(db *sql.DB) *ConnectionLogRepo {
	return &ConnectionLogRepo{db: db}
}

func (r *ConnectionLogRepo) Create(ctx context.Context, l *models.ConnectionLog) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO connection_logs (level, node_id, node_name, target, method, path, status, duration_ms, message, error)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 RETURNING id, created_at`,
		l.Level, l.NodeID, l.NodeName, l.Target, l.Method, l.Path, l.Status, l.DurationMs, l.Message, l.Error,
	).Scan(&l.ID, &l.CreatedAt)
}

type ConnectionLogFilter struct {
	Level  string
	NodeID *uuid.UUID
	Since  *time.Time
	Until  *time.Time
}

func (r *ConnectionLogRepo) List(ctx context.Context, f ConnectionLogFilter, limit, offset int) ([]models.ConnectionLog, int, error) {
	var conds []string
	var args []any
	n := 0

	if f.Level != "" {
		n++
		conds = append(conds, fmt.Sprintf("level = $%d", n))
		args = append(args, f.Level)
	}
	if f.NodeID != nil {
		n++
		conds = append(conds, fmt.Sprintf("node_id = $%d", n))
		args = append(args, *f.NodeID)
	}
	if f.Since != nil {
		n++
		conds = append(conds, fmt.Sprintf("created_at >= $%d", n))
		args = append(args, *f.Since)
	}
	if f.Until != nil {
		n++
		conds = append(conds, fmt.Sprintf("created_at <= $%d", n))
		args = append(args, *f.Until)
	}

	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM connection_logs"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := fmt.Sprintf(
		`SELECT id, level, node_id, node_name, target, method, path, status, duration_ms, message, error, created_at
		 FROM connection_logs%s ORDER BY created_at DESC LIMIT $%d OFFSET $%d`,
		where, n+1, n+2,
	)
	args = append(args, limit, offset)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var logs []models.ConnectionLog
	for rows.Next() {
		var l models.ConnectionLog
		if err := rows.Scan(&l.ID, &l.Level, &l.NodeID, &l.NodeName, &l.Target, &l.Method, &l.Path, &l.Status, &l.DurationMs, &l.Message, &l.Error, &l.CreatedAt); err != nil {
			return nil, 0, err
		}
		logs = append(logs, l)
	}
	return logs, total, rows.Err()
}

func (r *ConnectionLogRepo) Stats(ctx context.Context) (total, success, warning, errors int, err error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT level, COUNT(*) FROM connection_logs GROUP BY level`)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	defer rows.Close() //nolint:errcheck

	for rows.Next() {
		var lvl string
		var c int
		if err := rows.Scan(&lvl, &c); err != nil {
			return 0, 0, 0, 0, err
		}
		total += c
		switch lvl {
		case models.ConnLogSuccess:
			success = c
		case models.ConnLogWarning:
			warning = c
		case models.ConnLogError:
			errors = c
		}
	}
	return total, success, warning, errors, rows.Err()
}
