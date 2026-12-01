package models

import (
	"time"

	"github.com/google/uuid"
)

// DbClusterMigration tracks an operator-initiated, resumable move of an
// account's PostgreSQL databases from node-local placement onto a Patroni
// cluster, followed by the flip of accounts.db_cluster_id. It is the
// account->cluster analogue of AccountMigration (which is node->node).
type DbClusterMigration struct {
	ID                uuid.UUID  `json:"id"`
	RunID             uuid.UUID  `json:"-"`
	AccountID         uuid.UUID  `json:"account_id"`
	TargetClusterID   uuid.UUID  `json:"target_cluster_id"`
	SourceNodeID      *uuid.UUID `json:"source_node_id,omitempty"`
	Status            string     `json:"status"`
	Phase             string     `json:"phase"`
	ReactivateAccount bool       `json:"reactivate_account"`
	Error             string     `json:"error,omitempty"`
	StartedAt         time.Time  `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	// Databases is the per-database progress, populated on detail reads.
	Databases []DbClusterMigrationDatabase `json:"databases,omitempty"`
}

// DbClusterMigrationDatabase is one PostgreSQL database's progress within a
// DbClusterMigration. A retry refreshes it until the account pointer moves.
type DbClusterMigrationDatabase struct {
	MigrationID uuid.UUID `json:"migration_id"`
	DatabaseID  uuid.UUID `json:"database_id"`
	Phase       string    `json:"phase"`
	Bytes       int64     `json:"bytes"`
	Error       string    `json:"error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

const (
	DbClusterMigrationStatusRunning = "running"
	DbClusterMigrationStatusSuccess = "success"
	DbClusterMigrationStatusFailed  = "failed"

	DbClusterMigrationPhaseValidating         = "validating"
	DbClusterMigrationPhaseSuspending         = "suspending"
	DbClusterMigrationPhaseExporting          = "exporting"
	DbClusterMigrationPhaseCreatingOnCluster  = "creating_on_cluster"
	DbClusterMigrationPhaseImporting          = "importing"
	DbClusterMigrationPhaseVerifying          = "verifying"
	DbClusterMigrationPhaseMovingPanelPointer = "moving_panel_pointer"
	DbClusterMigrationPhaseResuming           = "resuming"
	DbClusterMigrationPhaseCompleted          = "completed"

	// Per-database progress phases (db_cluster_migration_databases.phase).
	DbClusterMigrationDBPhasePending   = "pending"
	DbClusterMigrationDBPhaseExporting = "exporting"
	DbClusterMigrationDBPhaseCreating  = "creating"
	DbClusterMigrationDBPhaseImporting = "importing"
	DbClusterMigrationDBPhaseVerifying = "verifying"
	DbClusterMigrationDBPhaseCompleted = "completed"
	DbClusterMigrationDBPhaseFailed    = "failed"
)
