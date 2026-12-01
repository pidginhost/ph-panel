package models

import (
	"time"

	"github.com/google/uuid"
)

// BackupRestore is one full restore of a tenant from a catalog snapshot. The
// restore runs as a background job, so this row is what the tenant and the
// operator see once the request that started it has returned.
type BackupRestore struct {
	ID       uuid.UUID  `json:"id"`
	TenantID uuid.UUID  `json:"tenant_id"`
	BackupID *uuid.UUID `json:"backup_id,omitempty"`
	// SnapshotID survives the catalog row being forgotten later.
	SnapshotID string `json:"snapshot_id"`
	Status     string `json:"status"`
	Phase      string `json:"phase"`
	Error      string `json:"error,omitempty"`
	// LeftSuspended reports that the job ended with the account suspended:
	// the operator asked not to resume it, or the restore stopped after it
	// may have changed live data, which must not go back online unchecked.
	LeftSuspended bool       `json:"left_suspended"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

const (
	BackupRestoreStatusRunning = "running"
	BackupRestoreStatusSuccess = "success"
	BackupRestoreStatusFailed  = "failed"

	BackupRestorePhaseQueued     = "queued"
	BackupRestorePhaseSuspending = "suspending"
	BackupRestorePhaseRestoring  = "restoring"
	BackupRestorePhaseResuming   = "resuming"
	BackupRestorePhaseCompleted  = "completed"
)
