package models

import (
	"time"

	"github.com/google/uuid"
)

// OperationalReport is a retained daily summary over fleet events. Raw
// node_events stay available for drill-down; this row preserves the daily
// operator snapshot even after event volumes grow large.
type OperationalReport struct {
	ID                   uuid.UUID        `json:"id"`
	ReportDate           time.Time        `json:"report_date"`
	PeriodStart          time.Time        `json:"period_start"`
	PeriodEnd            time.Time        `json:"period_end"`
	NodeCount            int              `json:"node_count"`
	EventCount           int              `json:"event_count"`
	ErrorEventCount      int              `json:"error_event_count"`
	WarningEventCount    int              `json:"warning_event_count"`
	UnresolvedEventCount int              `json:"unresolved_event_count"`
	ServiceDownCount     int              `json:"service_down_count"`
	BackupFailureCount   int              `json:"backup_failure_count"`
	EventTypeCounts      map[string]int64 `json:"event_type_counts"`
	SeverityCounts       map[string]int64 `json:"severity_counts"`
	GeneratedAt          time.Time        `json:"generated_at"`
}
