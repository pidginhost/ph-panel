package models

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// NodeIPAddress is a dedicated address in a node's pool. AccountID is the
// account holding it; Hostname is its reverse DNS name, which mail sent
// from it announces.
type NodeIPAddress struct {
	ID        uuid.UUID  `json:"id"`
	NodeID    uuid.UUID  `json:"node_id"`
	Address   string     `json:"address"`
	Hostname  string     `json:"hostname"`
	AccountID *uuid.UUID `json:"account_id,omitempty"`
	// AccountDomain is the holder's main domain, filled by pool listings.
	AccountDomain string     `json:"account_domain,omitempty"`
	ReleasedAt    *time.Time `json:"released_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// IsIPv6 reports whether the address is an IPv6 address.
func (a *NodeIPAddress) IsIPv6() bool { return strings.Contains(a.Address, ":") }
