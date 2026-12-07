package service

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ConnectionLogger persists external connection logs to the database.
type ConnectionLogger struct {
	repo *repo.ConnectionLogRepo
}

func NewConnectionLogger(db *sql.DB) *ConnectionLogger {
	return &ConnectionLogger{repo: repo.NewConnectionLogRepo(db)}
}

func (l *ConnectionLogger) LogSuccess(ctx context.Context, nodeID *uuid.UUID, nodeName, target, method, path string, status int, duration time.Duration, message string) {
	l.log(ctx, models.ConnLogSuccess, nodeID, nodeName, target, method, path, status, duration, message, "")
}

func (l *ConnectionLogger) LogWarning(ctx context.Context, nodeID *uuid.UUID, nodeName, target, method, path string, status int, duration time.Duration, message string) {
	l.log(ctx, models.ConnLogWarning, nodeID, nodeName, target, method, path, status, duration, message, "")
}

func (l *ConnectionLogger) LogError(ctx context.Context, nodeID *uuid.UUID, nodeName, target, method, path string, status int, duration time.Duration, message, errMsg string) {
	l.log(ctx, models.ConnLogError, nodeID, nodeName, target, method, path, status, duration, message, errMsg)
}

func (l *ConnectionLogger) log(ctx context.Context, level string, nodeID *uuid.UUID, nodeName, target, method, path string, status int, duration time.Duration, message, errMsg string) {
	entry := &models.ConnectionLog{
		Level:      level,
		NodeID:     nodeID,
		NodeName:   nodeName,
		Target:     target,
		Method:     method,
		Path:       path,
		Status:     status,
		DurationMs: int(duration.Milliseconds()),
		Message:    message,
		Error:      errMsg,
	}
	l.repo.Create(ctx, entry) //nolint:errcheck
}

func (l *ConnectionLogger) Repo() *repo.ConnectionLogRepo {
	return l.repo
}
