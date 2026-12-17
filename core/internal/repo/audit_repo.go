package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type AuditLogRepo struct {
	db *sql.DB
}

func NewAuditLogRepo(db *sql.DB) *AuditLogRepo {
	return &AuditLogRepo{db: db}
}

func (r *AuditLogRepo) Create(ctx context.Context, a *models.AuditLog) error {
	return InsertAuditLog(ctx, r.db, a)
}

// InsertAuditLog writes a in q, so an audit entry can commit with the
// change it records.
func InsertAuditLog(ctx context.Context, q DBTX, a *models.AuditLog) error {
	var details []byte
	if a.Details != nil {
		details = []byte(a.Details)
	}
	return q.QueryRowContext(ctx,
		`INSERT INTO audit_logs (user_id, role, action, resource_type, resource_id, ip_address, details,actor_type,actor_credential_id,on_behalf_of)
 VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE(NULLIF($8,''),'system'),$9,$10)
		 RETURNING id, created_at`,
		a.UserID, a.Role, a.Action, a.ResourceType, a.ResourceID, a.IPAddress, details, a.ActorType, a.ActorCredentialID, a.OnBehalfOf,
	).Scan(&a.ID, &a.CreatedAt)
}

type AuditFilter struct {
	UserID       *uuid.UUID
	UserIDs      []uuid.UUID // filter by multiple user IDs (OR)
	ParentOrSelf *uuid.UUID  // filter by this user ID + all users whose parent_id matches
	Action       string
	ResourceType string
	Since        *time.Time
	Until        *time.Time
}

func (r *AuditLogRepo) List(ctx context.Context, f AuditFilter, limit, offset int) ([]models.AuditLog, int, error) {
	where, args := buildAuditWhere(f)

	// Count
	var total int
	countQuery := "SELECT COUNT(*) FROM audit_logs" + where
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Fetch. The WHERE clause and the LIMIT/OFFSET placeholders are
	// built from integer positions, never from caller-supplied data;
	// the actual values ride through on the `args` slice and are
	// parameterised by the driver. G201 is satisfied because no
	// caller-controlled string ever enters the query text.
	query := fmt.Sprintf( // #nosec G201 -- positional placeholders, no user data in query text
		`SELECT id, user_id, role, action, resource_type, resource_id, ip_address, details, created_at, actor_type, actor_credential_id, on_behalf_of,
			COALESCE((SELECT username FROM users WHERE users.id = audit_logs.user_id), ''),
			COALESCE((SELECT email FROM users WHERE users.id = audit_logs.user_id), '')
		 FROM audit_logs%s ORDER BY created_at DESC LIMIT $%d OFFSET $%d`,
		where, len(args)+1, len(args)+2,
	)
	args = append(args, limit, offset)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var logs []models.AuditLog
	for rows.Next() {
		var a models.AuditLog
		var details []byte
		if err := rows.Scan(&a.ID, &a.UserID, &a.Role, &a.Action,
			&a.ResourceType, &a.ResourceID, &a.IPAddress, &details, &a.CreatedAt, &a.ActorType, &a.ActorCredentialID, &a.OnBehalfOf,
			&a.Username, &a.UserEmail); err != nil {
			return nil, 0, err
		}
		if details != nil {
			a.Details = json.RawMessage(details)
		}
		logs = append(logs, a)
	}
	return logs, total, rows.Err()
}

func buildAuditWhere(f AuditFilter) (string, []any) {
	var conds []string
	var args []any
	n := 0

	if f.UserID != nil {
		n++
		conds = append(conds, fmt.Sprintf("user_id = $%d", n))
		args = append(args, *f.UserID)
	}
	if len(f.UserIDs) > 0 {
		placeholders := make([]string, len(f.UserIDs))
		for i, uid := range f.UserIDs {
			n++
			placeholders[i] = fmt.Sprintf("$%d", n)
			args = append(args, uid)
		}
		conds = append(conds, "user_id IN ("+strings.Join(placeholders, ", ")+")")
	}
	if f.ParentOrSelf != nil {
		n++
		conds = append(conds, fmt.Sprintf("(user_id = $%d OR user_id IN (SELECT id FROM users WHERE parent_id = $%d))", n, n))
		args = append(args, *f.ParentOrSelf)
	}
	if f.Action != "" {
		n++
		conds = append(conds, fmt.Sprintf("action = $%d", n))
		args = append(args, f.Action)
	}
	if f.ResourceType != "" {
		n++
		conds = append(conds, fmt.Sprintf("resource_type = $%d", n))
		args = append(args, f.ResourceType)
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

	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}
