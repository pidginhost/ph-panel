// Package audit writes webmail events into the panel's existing audit_logs
// table. It is a local repo because apps/webmail cannot import
// core/internal/service. The set of columns matches the schema observed in
// phpanel/core/migrations/000016_create_audit_logs.up.sql:
//
//	user_id, role, action, resource_type, resource_id, ip_address, details
//
// The table owns id and created_at defaults.
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Event is the webmail-side shape that maps onto a single audit_logs row.
// The event names from the spec map to Action; per-event details go into
// Details (which is JSON-marshalled into the JSONB details column).
type Event struct {
	UserID       *uuid.UUID
	Role         string
	Action       string
	ResourceType string
	ResourceID   string
	IPAddress    string
	Details      map[string]any
}

// Repo writes audit events to the panel audit_logs table over a pgx pool.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo returns a Repo bound to the given pool. The pool must already be
// connected to the panel database that owns the audit_logs table.
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

// Record inserts a single audit row. Action is required; Role and
// ResourceType default to "webmail" when callers leave them empty.
func (r *Repo) Record(ctx context.Context, e Event) error {
	e, data, err := prepareEvent(e)
	if err != nil {
		return err
	}
	if r == nil || r.pool == nil {
		return fmt.Errorf("audit: nil pool")
	}
	_, err = r.pool.Exec(ctx, `
		INSERT INTO audit_logs (user_id, role, action, resource_type, resource_id, ip_address, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		e.UserID, e.Role, e.Action, e.ResourceType, e.ResourceID, e.IPAddress, data)
	if err != nil {
		return fmt.Errorf("audit: insert row: %w", err)
	}
	return nil
}

func prepareEvent(e Event) (Event, []byte, error) {
	e.Action = strings.TrimSpace(e.Action)
	if e.Action == "" {
		return Event{}, nil, fmt.Errorf("audit: empty action")
	}
	e.Role = strings.TrimSpace(e.Role)
	if e.Role == "" {
		e.Role = "webmail"
	}
	e.ResourceType = strings.TrimSpace(e.ResourceType)
	if e.ResourceType == "" {
		e.ResourceType = "webmail"
	}
	data, err := marshalDetails(e.Details)
	if err != nil {
		return Event{}, nil, err
	}
	return e, data, nil
}

func marshalDetails(details map[string]any) ([]byte, error) {
	if details == nil {
		return nil, nil
	}
	data, err := json.Marshal(details)
	if err != nil {
		return nil, fmt.Errorf("audit: marshal details: %w", err)
	}
	hasSensitive, err := hasSensitiveDetailKey(data)
	if err != nil {
		return nil, fmt.Errorf("audit: scan details: %w", err)
	}
	if hasSensitive {
		return nil, fmt.Errorf("audit: sensitive detail key")
	}
	return data, nil
}

func hasSensitiveDetailKey(raw json.RawMessage) (bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false, nil
	}
	switch raw[0] {
	case '{':
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return false, err
		}
		for key, value := range fields {
			if isSensitiveDetailKey(key) {
				return true, nil
			}
			hasSensitive, err := hasSensitiveDetailKey(value)
			if err != nil {
				return false, err
			}
			if hasSensitive {
				return true, nil
			}
		}
	case '[':
		items := []json.RawMessage{}
		if err := json.Unmarshal(raw, &items); err != nil {
			return false, err
		}
		for _, item := range items {
			hasSensitive, err := hasSensitiveDetailKey(item)
			if err != nil {
				return false, err
			}
			if hasSensitive {
				return true, nil
			}
		}
	}
	return false, nil
}

func isSensitiveDetailKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	return strings.Contains(key, "password")
}
