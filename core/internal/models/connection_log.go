package models

import (
	"time"

	"github.com/google/uuid"
)

const (
	ConnLogSuccess = "success"
	ConnLogWarning = "warning"
	ConnLogError   = "error"
)

type ConnectionLog struct {
	ID         uuid.UUID  `json:"id"`
	Level      string     `json:"level"`
	NodeID     *uuid.UUID `json:"node_id,omitempty"`
	NodeName   string     `json:"node_name"`
	Target     string     `json:"target"`
	Method     string     `json:"method"`
	Path       string     `json:"path"`
	Status     int        `json:"status"`
	DurationMs int        `json:"duration_ms"`
	Message    string     `json:"message"`
	Error      string     `json:"error,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}
