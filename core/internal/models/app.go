package models

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

type AppConnection struct {
	ID             uuid.UUID       `json:"id"`
	AccountID      uuid.UUID       `json:"account_id"`
	App            string          `json:"app"`
	Protocol       string          `json:"protocol"`
	Host           string          `json:"host"`
	Port           int             `json:"port"`
	Username       string          `json:"username"`
	CredentialsEnc []byte          `json:"-"`
	RootPath       string          `json:"root_path"`
	ExtraConfig    json.RawMessage `json:"extra_config"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// appConnectionProtocols lists, per app, the protocols a stored connection
// may carry. A stored connection becomes the credentials of every launch
// token for that app, so only protocols the app's web server can serve from
// stored fields are listed. file-manager: "ftp" is the only stored backend of
// its web adapter factory; "agent" is minted by core at launch when no
// connection exists, and "local" would serve the panel VM filesystem.
// db-manager: the documented driver names. webmail: the IMAP mailbox it signs
// in to. dns-manager has no entry because its launches always use the panel
// provider and never read a stored connection.
var appConnectionProtocols = map[string][]string{
	"file-manager": {"ftp"},
	"db-manager":   {"mysql", "postgresql"},
	"webmail":      {"imap"},
}

// ValidAppConnectionProtocol reports whether a connection for app may be
// stored with protocol. Matching is exact: the apps switch on the raw value.
func ValidAppConnectionProtocol(app, protocol string) bool {
	return slices.Contains(appConnectionProtocols[app], protocol)
}

type AppRegistry struct {
	AccountID uuid.UUID `json:"account_id"`
	App       string    `json:"app"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
