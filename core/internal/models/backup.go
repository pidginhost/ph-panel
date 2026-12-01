package models

import (
	"time"

	"github.com/google/uuid"
)

// BackupConfig is the panel's per-node backup configuration. Pushed
// to the agent via SetBackupConfig; the agent persists it locally
// (encrypted in bbolt) and uses it for every BackupTenant /
// RestoreTenant / ForgetBackup call.
//
// Credential and passphrase fields are plaintext on the model and
// encrypted at rest by BackupConfigRepo. Empty plaintext means
// "unchanged" on update calls (the repo preserves the existing
// ciphertext); explicit clears are routed through a separate
// disable path so a forgotten field can't silently wipe credentials.
type BackupConfig struct {
	NodeID         uuid.UUID `json:"node_id"`
	Enabled        bool      `json:"enabled"`
	S3Endpoint     string    `json:"s3_endpoint"`
	S3Bucket       string    `json:"s3_bucket"`
	S3Region       string    `json:"s3_region"`
	RepoURL        string    `json:"repo_url"`
	S3AccessKey    string    `json:"s3_access_key,omitempty"`
	S3SecretKey    string    `json:"s3_secret_key,omitempty"`
	RepoPassphrase string    `json:"repo_passphrase,omitempty"`
	// Retention windows are per-node because storage cost and tenant
	// density differ by node. Zero values mean repo/API defaults.
	RetentionDailyDays   int       `json:"retention_daily_days"`
	RetentionWeeklyDays  int       `json:"retention_weekly_days"`
	RetentionMonthlyDays int       `json:"retention_monthly_days"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// Backup is the catalog row for a single restic snapshot. Each
// nightly run that completes for a tenant produces one row; failed
// runs leave the row with status="failed" and the error string for
// admin SPA visibility.
type Backup struct {
	ID               uuid.UUID  `json:"id"`
	TenantID         uuid.UUID  `json:"tenant_id"`
	NodeID           uuid.UUID  `json:"node_id"`
	ResticSnapshotID string     `json:"restic_snapshot_id"`
	Bytes            int64      `json:"bytes"`
	SHA256           string     `json:"sha256"`
	RetentionClass   string     `json:"retention_class"`
	Status           string     `json:"status"`
	Error            string     `json:"error,omitempty"`
	TakenAt          time.Time  `json:"taken_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

const (
	BackupStatusPending = "pending"
	BackupStatusRunning = "running"
	BackupStatusSuccess = "success"
	BackupStatusFailed  = "failed"

	BackupRetentionDaily   = "daily"
	BackupRetentionWeekly  = "weekly"
	BackupRetentionMonthly = "monthly"
)

// PendingBackupForget is a snapshot still in a restic repository after its
// catalog row went away, which deleting an account does. The retention
// sweep forgets it through the agent of NodeID.
type PendingBackupForget struct {
	ID         uuid.UUID
	NodeID     uuid.UUID
	SnapshotID string
	// TenantID names the account the snapshot belonged to; the account
	// itself is usually gone.
	TenantID  uuid.UUID
	Attempts  int
	LastError string
	CreatedAt time.Time
}
