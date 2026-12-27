package models

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// StaticSitesCapability is the node capability for static site deploys.
const StaticSitesCapability = "static_sites_v1"

// StaticRevisionsCapability is the node capability for keeping earlier
// versions of static sites in the account's home.
const StaticRevisionsCapability = "static_revisions_v1"

// StaticRevisionsKeep is how many earlier versions of each static site are
// kept when the account keeps them. Otherwise none is.
const StaticRevisionsKeep = 5

// Client-side routing of a static site: "auto" follows the site's settings
// file, "on" and "off" override it.
const (
	StaticSPAModeAuto = "auto"
	StaticSPAModeOn   = "on"
	StaticSPAModeOff  = "off"
)

// Deploy states. A deploy is pending until its first slice, uploading until
// finish, applying until the node answers, then active, failed or expired;
// an earlier active deploy becomes kept, then removed.
const (
	StaticDeployPending   = "pending"
	StaticDeployUploading = "uploading"
	StaticDeployApplying  = "applying"
	StaticDeployActive    = "active"
	StaticDeployFailed    = "failed"
	StaticDeployExpired   = "expired"
	StaticDeployKept      = "kept"
	StaticDeployRemoved   = "removed"
)

// Who opened a deploy.
const (
	StaticDeploySourceSession  = "session"
	StaticDeploySourceService  = "service"
	StaticDeploySourceAPIToken = "api_token"
)

// StaticSite is a domain with static hosting turned on.
type StaticSite struct {
	DomainID uuid.UUID `json:"domain_id"`
	SPAMode  string    `json:"spa_mode"`
	// PreviousDocumentRoot is the domain's root before the first deploy
	// switched it, byte for byte. Nil while the root is not switched. Set on
	// a site that is not Confirmed, it marks a switch, or the undoing of
	// one, that is not finished: an undoing is once the node follows it.
	PreviousDocumentRoot *string `json:"previous_document_root,omitempty"`
	// ActiveRelease is the live version as last read from the node.
	ActiveRelease *uuid.UUID `json:"active_release,omitempty"`
	// Confirmed is set once the node confirmed the static vhost after the
	// switch.
	Confirmed bool      `json:"confirmed"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// StaticRevisions is an account's choice to keep earlier versions of its
// static sites.
type StaticRevisions struct {
	AccountID uuid.UUID
	Enabled   bool
	// Version grows with each change and each time the node has to confirm
	// again. ConfirmedVersion is the last one the node confirmed.
	Version          int64
	ConfirmedVersion int64
	// Attempts counts the attempts since then that the node did not confirm.
	Attempts      int
	NextAttemptAt time.Time
	// ChangedAt is when the choice was made.
	ChangedAt time.Time
}

// Keep is the number of earlier versions per site the node is told to keep.
func (r *StaticRevisions) Keep() uint32 {
	if r.Enabled {
		return StaticRevisionsKeep
	}
	return 0
}

// Pending reports whether the node still has to confirm the choice.
func (r *StaticRevisions) Pending() bool { return r.ConfirmedVersion < r.Version }

// StaticActivation is a version that a customer asked to make live: still
// running, or failed with an error.
type StaticActivation struct {
	DomainID uuid.UUID
	Release  uuid.UUID
	// Holder names the attempt; only the one that holds it writes for it.
	Holder  uuid.UUID
	Running bool
	// Removing is set when the version is being removed, not made live.
	Removing     bool
	ErrorCode    string
	ErrorMessage string
	ErrorLine    int
}

// TicketHash is the SHA-256 of a deploy ticket. Printing, logging or
// encoding it shows nothing of it, so a deploy row can be logged whole.
type TicketHash []byte

const redactedTicketHash = "[redacted]"

func (TicketHash) String() string { return redactedTicketHash }

// Format applies to every fmt verb, including %#v, %x and %q.
func (TicketHash) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redactedTicketHash) }

func (TicketHash) LogValue() slog.Value { return slog.StringValue(redactedTicketHash) }

func (TicketHash) MarshalJSON() ([]byte, error) { return json.Marshal(redactedTicketHash) }

// StaticDeploy is one upload of a version of a static site. Its ID is also
// the release ID on the node.
type StaticDeploy struct {
	ID                  uuid.UUID  `json:"id"`
	DomainID            uuid.UUID  `json:"domain_id"`
	AccountID           uuid.UUID  `json:"account_id"`
	State               string     `json:"state"`
	TicketHash          TicketHash `json:"-"`
	TicketExpiresAt     time.Time  `json:"-"`
	StatusExpiresAt     time.Time  `json:"-"`
	StagingID           string     `json:"-"`
	ArchiveSHA256       []byte     `json:"archive_sha256,omitempty"`
	TotalBytes          int64      `json:"total_bytes"`
	ReceivedBytes       int64      `json:"received_bytes"`
	Files               int        `json:"files"`
	Bytes               int64      `json:"bytes"`
	Skipped             int        `json:"skipped"`
	Notices             []string   `json:"notices"`
	Note                string     `json:"note"`
	Source              string     `json:"source"`
	CreatedBy           *uuid.UUID `json:"created_by,omitempty"`
	APITokenID          *uuid.UUID `json:"api_token_id,omitempty"`
	ServiceCredentialID *uuid.UUID `json:"-"`
	ErrorCode           string     `json:"error_code,omitempty"`
	ErrorMessage        string     `json:"error_message,omitempty"`
	ErrorLine           int        `json:"error_line,omitempty"`
	// FinishSeq and FinishedAt are set when finish is accepted. Deploys of
	// a domain apply in FinishSeq order.
	FinishSeq  *int64     `json:"finish_seq,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// Attempts counts the attempts to apply the deploy that the node did
	// not answer; NextAttemptAt is when the next one is due. LastError is
	// why the last one failed, for the operator only.
	Attempts      int        `json:"-"`
	NextAttemptAt *time.Time `json:"-"`
	LastError     string     `json:"-"`
	ClaimedBy     string     `json:"-"`
	ClaimedAt     *time.Time `json:"-"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// StaticDocumentRoot is the document root of a static site's domain once a
// version is live: the link to that version, relative to the home. A parked
// domain that shows the site has the same root.
func StaticDocumentRoot(site string) string { return "sites/" + site + "/current" }

// LiveStaticSite is a domain whose static site has a live version, with
// what a push needs to name it to the node.
type LiveStaticSite struct {
	AccountKind   AccountKind
	Aliases       []string
	CanonicalName string
	Placeholder   bool
	Name          string
	Type          string
	DocumentRoot  string
	HomeDir       string
	SPAMode       string
	ActiveRelease uuid.UUID
}
