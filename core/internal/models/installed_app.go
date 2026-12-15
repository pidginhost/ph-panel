package models

import (
	"time"

	"github.com/google/uuid"
)

// InstallStartTimeout is how long an install row may wait for the job id
// of its node install. The row is stored before the node is asked, and the
// call is capped at 30 seconds; a row older than this without a job id was
// left by a panel that stopped, or that could not store the answer.
const InstallStartTimeout = 5 * time.Minute

// InstalledApp records the panel's knowledge of an app installed on a
// domain or subdomain. One row per (domain_id, install_path) pair for
// domain installs, or per (subdomain_id, install_path) pair for subdomain
// installs — partial UNIQUE indexes enforce this at the DB layer. app_slug
// identifies which app (e.g. "wordpress"); app_version tracks what was
// deployed. database_id is optional: only apps that provision their own
// database populate it. database_owned records whether THIS install created
// the database (create-new branch) — controls rollback on failure.
type InstalledApp struct {
	ID            uuid.UUID  `json:"id"`
	AccountID     uuid.UUID  `json:"account_id"`
	DomainID      uuid.UUID  `json:"domain_id"`
	SubdomainID   *uuid.UUID `json:"subdomain_id,omitempty"`
	AppSlug       string     `json:"app_slug"`
	AppVersion    string     `json:"app_version"`
	InstallPath   string     `json:"install_path,omitempty"`
	DatabaseID    *uuid.UUID `json:"database_id,omitempty"`
	DatabaseOwned bool       `json:"database_owned"`
	Status        string     `json:"status"`
	URL           string     `json:"url,omitempty"`
	AgentJobID    string     `json:"agent_job_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}
