package models

import (
	"time"

	"github.com/google/uuid"
)

// InstallStartTimeout is how long an install row without a job id counts as
// an install that may still run. The row is stored before the node is
// asked; it has no job id when the panel stopped, could not store the
// answer, or got no clear answer. The node gives an install job at most 15
// minutes, so after 16 the install is no longer writing files and the row
// can end as unconfirmed and be uninstalled.
const InstallStartTimeout = 16 * time.Minute

// InstalledApp records the panel's knowledge of an app installed on a
// domain or subdomain. One row per (domain_id, install_path) pair for
// domain installs, or per (subdomain_id, install_path) pair for subdomain
// installs — partial UNIQUE indexes enforce this at the DB layer. app_slug
// identifies which app (e.g. "wordpress"); app_version tracks what was
// deployed. database_id is optional: only apps that provision their own
// database populate it. database_owned records whether THIS install created
// the database (create-new branch) — controls rollback on failure.
// DocumentRoot is the folder the install was sent to, exactly as the node
// received it; nil when the panel does not know it. It stays inside the
// panel: uninstall and the install's cron commands use it, and no API
// answer shows it.
// WroteNothing is true when the node found an earlier install of the app in
// the folder and wrote nothing: the files there are not this install's, and
// its uninstall removes only the record.
// Status is installing, then ready, failed (the node said so), or unconfirmed
// when nobody can tell how the install ended: the site may work.
type InstalledApp struct {
	ID            uuid.UUID  `json:"id"`
	AccountID     uuid.UUID  `json:"account_id"`
	DomainID      uuid.UUID  `json:"domain_id"`
	SubdomainID   *uuid.UUID `json:"subdomain_id,omitempty"`
	AppSlug       string     `json:"app_slug"`
	AppVersion    string     `json:"app_version"`
	InstallPath   string     `json:"install_path,omitempty"`
	DocumentRoot  *string    `json:"-"`
	WroteNothing  bool       `json:"wrote_nothing,omitempty"`
	DatabaseID    *uuid.UUID `json:"database_id,omitempty"`
	DatabaseOwned bool       `json:"database_owned"`
	Status        string     `json:"status"`
	URL           string     `json:"url,omitempty"`
	AgentJobID    string     `json:"agent_job_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}
