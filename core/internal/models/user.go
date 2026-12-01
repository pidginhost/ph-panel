package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	RoleOwner    = "owner"
	RoleReseller = "reseller"
	RoleAccount  = "account"

	StatusActive    = "active"
	StatusSuspended = "suspended"
	StatusDeleted   = "deleted"
)

type User struct {
	SessionVersion int64          `json:"-"`
	ID             uuid.UUID      `json:"id"`
	Email          string         `json:"email"`
	Username       string         `json:"username"`
	PasswordHash   string         `json:"-"`
	Role           string         `json:"role"`
	ParentID       *uuid.UUID     `json:"parent_id,omitempty"`
	PlanID         *uuid.UUID     `json:"plan_id,omitempty"`
	DisplayName    string         `json:"display_name"`
	Status         string         `json:"status"`
	LastLoginAt    *time.Time     `json:"last_login_at,omitempty"`
	TOTPEnabled    bool           `json:"totp_enabled"`
	BackupCodes    pq.StringArray `json:"-"`
	AllowedNodeIDs pq.StringArray `json:"allowed_node_ids,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

// NodeAllocation parses the nodes this user may place accounts on.
//
// The second result is false when an allocation is configured but nothing in
// it parses to a usable node id. That case has to stay distinct from an empty
// allocation: an empty set is read as "no restriction" by every placer, so
// collapsing the two would turn a misconfigured allocation into a grant of the
// whole fleet. Callers fail closed on false rather than placing anywhere.
func (u *User) NodeAllocation() ([]uuid.UUID, bool) {
	if u == nil || len(u.AllowedNodeIDs) == 0 {
		return nil, true
	}
	ids := make([]uuid.UUID, 0, len(u.AllowedNodeIDs))
	for _, raw := range u.AllowedNodeIDs {
		if id, err := uuid.Parse(raw); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, false
	}
	return ids, true
}

// AllowsNode reports whether nodeID is inside this user's allocation. An
// unrestricted user allows every node; a user whose allocation parses to
// nothing allows none.
func (u *User) AllowsNode(nodeID uuid.UUID) bool {
	allowed, ok := u.NodeAllocation()
	if !ok {
		return false
	}
	if len(allowed) == 0 {
		return true
	}
	for _, id := range allowed {
		if id == nodeID {
			return true
		}
	}
	return false
}
