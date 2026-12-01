package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// CpanelMigration is one durable cPanel account import job. Unlike
// AccountMigration, which moves an account this panel already owns between
// nodes, this row drives a long-running import from a foreign cPanel host: it
// survives a panel restart, is claimed under a lease so multiple replicas are
// safe, and carries the operator's review of the parsed plan.
//
// The bulk archive never reaches the panel. What lives here is the job's
// control state plus the metadata-derived plan.
type CpanelMigration struct {
	ID         uuid.UUID `json:"id"`
	CreatedBy  uuid.UUID `json:"created_by"`
	ResellerID uuid.UUID `json:"reseller_id"`

	SourceKind     string `json:"source_kind"`
	SourceHost     string `json:"source_host,omitempty"`
	SourcePort     int    `json:"source_port,omitempty"`
	SourceUsername string `json:"source_username,omitempty"`
	// SourceTokenEnc is the cPanel API token, sealed with the panel keyring.
	// It never leaves the panel: only the panel makes UAPI calls, and it is
	// nulled when the job reaches a terminal state.
	SourceTokenEnc []byte `json:"-"`
	// InsecureSkipTLS is a per-job opt-out for a source whose certificate does
	// not validate. Surfaced in the UI as an explicit choice, never a default.
	InsecureSkipTLS bool `json:"insecure_skip_tls"`

	AccountID *uuid.UUID `json:"account_id,omitempty"`
	NodeID    *uuid.UUID `json:"node_id,omitempty"`
	PlanID    *uuid.UUID `json:"plan_id,omitempty"`

	// AutoApply skips the awaiting_review phase.
	AutoApply bool `json:"auto_apply"`
	// SourceState is what this attempt has already done on the source. Every
	// phase is re-entrant, so a job reclaimed after a panel restart reads it
	// back rather than minting a second FTP credential and triggering a
	// second backup against a live account.
	SourceState  CpanelSourceState `json:"source_state"`
	StagingID    string            `json:"staging_id,omitempty"`
	ArchiveBytes int64             `json:"archive_bytes,omitempty"`

	PlanJSON   json.RawMessage `json:"plan_json,omitempty"`
	ResultJSON json.RawMessage `json:"result_json,omitempty"`

	// CredentialsEnc holds the passwords generated for the imported account,
	// sealed with the panel keyring and revealed exactly once.
	CredentialsEnc        []byte     `json:"-"`
	CredentialsRevealedAt *time.Time `json:"credentials_revealed_at,omitempty"`

	Status string `json:"status"`
	Phase  string `json:"phase"`
	Error  string `json:"error,omitempty"`

	ClaimedBy string     `json:"claimed_by,omitempty"`
	ClaimedAt *time.Time `json:"claimed_at,omitempty"`

	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// CpanelSourceState is the source-side work one attempt has completed.
type CpanelSourceState struct {
	// FTPUser is the short-lived credential minted with Ftp::add_ftp. It is
	// cleared when the job finishes, because by then it has been revoked and
	// the name may belong to someone else.
	FTPUser string `json:"ftp_user,omitempty"`
	// BackupPID is what Backup::fullbackup_to_homedir reported. cPanel exposes
	// no job-status function, so it is a record rather than a handle.
	BackupPID string `json:"backup_pid,omitempty"`
	// BackupBaseline names the archives already in the account home when this
	// attempt started. Polling excludes them, so a source that has been
	// migrated before cannot hand back an earlier archive as this attempt's.
	BackupBaseline []string `json:"backup_baseline,omitempty"`
	// ArchiveName is the exact filename cPanel wrote, read from its own
	// listing rather than guessed: the timestamp in it is the source host's.
	ArchiveName string `json:"archive_name,omitempty"`
}

const (
	CpanelMigrationSourceRemote = "remote"
	CpanelMigrationSourceUpload = "upload"

	CpanelMigrationStatusPending  = "pending"
	CpanelMigrationStatusRunning  = "running"
	CpanelMigrationStatusSuccess  = "success"
	CpanelMigrationStatusFailed   = "failed"
	CpanelMigrationStatusCanceled = "canceled"

	CpanelMigrationPhaseValidating      = "validating"
	CpanelMigrationPhasePreparingSource = "preparing_source"
	CpanelMigrationPhaseStaging         = "staging"
	CpanelMigrationPhaseParsing         = "parsing"
	CpanelMigrationPhaseAwaitingReview  = "awaiting_review"
	CpanelMigrationPhaseApplying        = "applying"
	CpanelMigrationPhaseTransferring    = "transferring"
	CpanelMigrationPhaseCompleted       = "completed"
)

// IsTerminal reports whether the job has stopped for good. A terminal job
// holds no lease, keeps no source token, and is never claimed again.
func (m *CpanelMigration) IsTerminal() bool {
	switch m.Status {
	case CpanelMigrationStatusSuccess, CpanelMigrationStatusFailed, CpanelMigrationStatusCanceled:
		return true
	default:
		return false
	}
}
