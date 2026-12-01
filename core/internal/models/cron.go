package models

import (
	"time"

	"github.com/google/uuid"
)

// CronJob is one tenant-scheduled task. Agent renders enabled rows
// into /etc/cron.d/phpanel-<username>.
type CronJob struct {
	ID        uuid.UUID `json:"id"`
	AccountID uuid.UUID `json:"account_id"`
	// 5-field expression or @-shortcut.
	Schedule string `json:"schedule"`
	// Shell command, verbatim — escaping is the caller's job.
	Command        string     `json:"command"`
	Comment        string     `json:"comment"`
	Enabled        bool       `json:"enabled"`
	InstalledAppID *uuid.UUID `json:"installed_app_id,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}
