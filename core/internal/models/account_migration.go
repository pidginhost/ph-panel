package models

import (
	"time"

	"github.com/google/uuid"
)

// AccountMigration tracks an orchestrated tenant move between nodes.
// It is deliberately separate from node_events: this is the durable
// operator-facing status row for a long-running workflow whose side
// effects span backup, restore, account placement, and agent pushes.
type AccountMigration struct {
	ID           uuid.UUID  `json:"id"`
	AccountID    uuid.UUID  `json:"account_id"`
	SourceNodeID uuid.UUID  `json:"source_node_id"`
	DestNodeID   uuid.UUID  `json:"dest_node_id"`
	BackupID     *uuid.UUID `json:"backup_id,omitempty"`
	Status       string     `json:"status"`
	Phase        string     `json:"phase"`
	Error        string     `json:"error,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

const (
	AccountMigrationStatusRunning = "running"
	AccountMigrationStatusSuccess = "success"
	AccountMigrationStatusFailed  = "failed"

	AccountMigrationPhaseValidating              = "validating"
	AccountMigrationPhaseSuspending              = "suspending"
	AccountMigrationPhaseBackingUp               = "backing_up"
	AccountMigrationPhaseMovingPanelPointer      = "moving_panel_pointer"
	AccountMigrationPhaseProvisioningDestination = "provisioning_destination"
	AccountMigrationPhaseRestoringDestination    = "restoring_destination"
	AccountMigrationPhaseActivatingDestination   = "activating_destination"
	AccountMigrationPhaseDeprovisioningSource    = "deprovisioning_source"
	AccountMigrationPhaseCompleted               = "completed"
)
