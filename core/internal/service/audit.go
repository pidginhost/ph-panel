package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/google/uuid"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// auditStore is the persistence seam for audit entries. Production
// uses repo.AuditLogRepo; tests inject a controllable store.
type auditStore interface {
	Create(ctx context.Context, entry *models.AuditLog) error
}

type AuditLogger struct {
	store   auditStore
	pending sync.WaitGroup
}

func NewAuditLogger(db *sql.DB) *AuditLogger {
	return newAuditLoggerWithStore(repo.NewAuditLogRepo(db))
}

func newAuditLoggerWithStore(store auditStore) *AuditLogger {
	return &AuditLogger{store: store}
}

// Flush blocks until every audit write issued before the call has
// completed. Wired into the panel's shutdown hooks so process exit
// cannot drop in-flight audit entries; tests use it to observe writes
// deterministically.
func (a *AuditLogger) Flush() {
	a.pending.Wait()
}

// Log records an audit event, extracting user info from the request context.
// It runs asynchronously so it never blocks the HTTP response.
func (a *AuditLogger) Log(r *http.Request, action, resourceType, resourceID string, details any) {
	userID := mw.UserIDFromCtx(r.Context())
	role := mw.RoleFromCtx(r.Context())
	a.record(r, &userID, role, action, resourceType, resourceID, details)
}

// LogAs records an audit event with an explicit user identity.
// Use this for endpoints where the user is not yet in the context (e.g. login).
func (a *AuditLogger) LogAs(r *http.Request, userID uuid.UUID, role, action, resourceType, resourceID string, details any) {
	a.record(r, &userID, role, action, resourceType, resourceID, details)
}

func (a *AuditLogger) record(r *http.Request, userID *uuid.UUID, role, action, resourceType, resourceID string, details any) {
	var detailsJSON json.RawMessage
	if details != nil {
		detailsJSON, _ = json.Marshal(details)
	}

	entry := &models.AuditLog{
		UserID:       userID,
		Role:         role,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		IPAddress:    auditAddress(r.RemoteAddr),
		Details:      detailsJSON,
	}

	entry.ActorType = "system"
	if c, id, ok := mw.ServiceClientFromCtx(r.Context()); ok {
		provider := c.ProviderID()
		entry.UserID = &provider
		entry.ActorType = "service"
		entry.Role = "service"
		entry.ActorCredentialID = &id
		entry.OnBehalfOf = mw.ServiceOnBehalfOf(r.Context())
	} else if id := mw.APITokenIDFromCtx(r.Context()); id != nil {
		entry.ActorType = "api_token"
		entry.ActorCredentialID = id
	} else if userID != nil && *userID != uuid.Nil {
		entry.ActorType = "session"
	}
	// Async so audit persistence never blocks the HTTP response; tracked
	// so Flush (shutdown) can wait for it, and failures are logged — an
	// audit trail that drops entries silently is not an audit trail.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	a.pending.Add(1)
	go func() {
		defer a.pending.Done()
		defer cancel()
		if err := a.store.Create(ctx, entry); err != nil {
			slog.Error("audit write failed",
				"action", entry.Action,
				"resource_type", entry.ResourceType,
				"resource_id", entry.ResourceID,
				"error", err)
		}
	}()
}

// auditAddress is the client's address in remoteAddr without the port and
// the IPv6 zone, or "" when there is none. With them an IPv6 address may
// not fit audit_logs.ip_address, and the whole entry would be refused.
func auditAddress(remoteAddr string) string {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	return addr.Unmap().WithZone("").String()
}
