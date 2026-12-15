package models

import (
	"time"

	"github.com/google/uuid"
)

// Database is the panel's first-class record of a database provisioned
// on a hosting account. One row per (account_id, name). Mirrors the
// identifying fields the agent's ChangeRequest.Database carries so
// orphan reconciliation can diff the two views directly. Passwords
// are intentionally not stored here: the panel hands a credential to
// the agent on CREATE and discards it; only the agent persists the
// long-term secret.
type Database struct {
	ID        uuid.UUID `json:"id"`
	AccountID uuid.UUID `json:"account_id"`
	// DomainID links the DB to the domain it was provisioned for.
	// Set by the WordPress installer (#46 migration); manually-
	// created databases leave it null and are not auto-cascaded
	// when a domain is deleted.
	DomainID *uuid.UUID `json:"domain_id,omitempty"`
	// InstallPath is the sub-path under the domain's docroot the
	// install lives at. Empty string means "the domain root".
	// Combined with DomainID, uniquely identifies a (domain, path)
	// pair so multiple WordPress installs can coexist on one domain.
	// Migration #47.
	InstallPath string `json:"install_path,omitempty"`
	// DocumentRoot is the folder a WordPress install was sent to, exactly
	// as the node received it. nil means the panel does not know it, or the
	// database is not one of a WordPress install.
	DocumentRoot *string `json:"-"`
	// FilesState is what became of the files of a WordPress install. nil
	// means that the node's answer to the install is not known.
	FilesState *string   `json:"-"`
	Name       string    `json:"name"`
	Engine     string    `json:"engine"`
	Username   string    `json:"username,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Values of Database.FilesState.
const (
	DatabaseFilesWritten = "written" // the node finished the install
	DatabaseFilesFailed  = "failed"  // it did not finish, perhaps halfway
	DatabaseFilesNone    = "none"    // it wrote nothing: a WordPress was already there
	// An uninstall sent the node the removal. It gave no final answer, or
	// stopped after it had removed wp-config.php.
	DatabaseFilesRemoving = "removing"
	DatabaseFilesRefused  = "refused" // the node did not finish the removal; the install is still there
	DatabaseFilesRemoved  = "removed" // an uninstall removed them
)

type DatabaseUser struct {
	ID        uuid.UUID       `json:"id"`
	AccountID uuid.UUID       `json:"account_id"`
	Engine    string          `json:"engine"`
	Username  string          `json:"username"`
	Grants    []DatabaseGrant `json:"grants,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type DatabaseGrant struct {
	DatabaseID   uuid.UUID `json:"database_id"`
	DatabaseName string    `json:"database_name"`
	Privileges   []string  `json:"privileges"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}
