package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// CSMAgentSecrets are the panel-side copy of the HMAC secrets rendered into
// an agent-managed CSM drop-in. Repo methods decrypt these fields before
// returning the struct; callers never persist plaintext directly.
type CSMAgentSecrets struct {
	NodeID      uuid.UUID `json:"node_id"`
	WebhookHMAC string    `json:"-"`
	VerdictHMAC string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CSMFinding is one signed finding delivered by the CSM daemon.
type CSMFinding struct {
	ID              uuid.UUID `json:"id"`
	NodeID          uuid.UUID `json:"node_id"`
	RemoteFindingID string    `json:"remote_finding_id"`
	Hostname        string    `json:"hostname"`
	Check           string    `json:"check"`
	Severity        int       `json:"severity"`
	Message         string    `json:"message"`
	Details         string    `json:"details,omitempty"`
	SourceIP        string    `json:"source_ip,omitempty"`
	// Attacker is the fleet correlation key: SourceIP, or the subnet of a
	// mail or SMTP spray. Empty when the finding has no remote source.
	Attacker string `json:"attacker,omitempty"`
	// TenantID is the tenant text CSM sent; AccountID is the panel account
	// it resolved to on the reporting node, nil when none matched.
	TenantID    string          `json:"tenant_id,omitempty"`
	AccountID   *uuid.UUID      `json:"account_id,omitempty"`
	Domain      string          `json:"domain,omitempty"`
	Mailbox     string          `json:"mailbox,omitempty"`
	Payload     json.RawMessage `json:"payload"`
	OccurredAt  time.Time       `json:"occurred_at"`
	FirstSeenAt time.Time       `json:"first_seen_at"`
	LastSeenAt  time.Time       `json:"last_seen_at"`
	Occurrences int             `json:"occurrences"`
}

// CSMVerdict records one advisory verdict callback from CSM before it blocks
// an IP, and the panel's answer. The panel answers "allow" for the address
// of an enrolled fleet node and "block" for anything else.
type CSMVerdict struct {
	ID        uuid.UUID       `json:"id"`
	NodeID    uuid.UUID       `json:"node_id"`
	IP        string          `json:"ip"`
	Reason    string          `json:"reason"`
	Severity  string          `json:"severity,omitempty"`
	Source    string          `json:"source,omitempty"`
	Verdict   string          `json:"verdict"`
	TenantID  string          `json:"tenant_id,omitempty"`
	Note      string          `json:"note,omitempty"`
	Nonce     string          `json:"nonce,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// CSMVerdictView is a stored verdict callback with the node's hostname.
type CSMVerdictView struct {
	CSMVerdict
	NodeHostname string `json:"node_hostname"`
}

// CSMAttacker is one attacker of the fleet view: every finding that names
// it inside a window, across nodes.
type CSMAttacker struct {
	Attacker    string    `json:"attacker"`
	NodeCount   int       `json:"node_count"`
	Findings    int       `json:"findings"`
	Occurrences int       `json:"occurrences"`
	MaxSeverity int       `json:"max_severity"`
	FirstSeen   time.Time `json:"first_seen"`
	LastSeen    time.Time `json:"last_seen"`
	Checks      []string  `json:"checks"`
}

// CSMFindingView is a stored finding with the names an operator reads it
// by: the node's hostname in the panel and the resolved account's username.
type CSMFindingView struct {
	CSMFinding
	NodeHostname    string `json:"node_hostname"`
	AccountUsername string `json:"account_username,omitempty"`
}
