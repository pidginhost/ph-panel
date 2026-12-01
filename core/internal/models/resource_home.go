package models

import "github.com/google/uuid"

// ResourceHome places a resource an agent reported on (an account, a
// domain, a mailbox) relative to the node that reported it. An agent's
// mTLS leaf proves which node it is, not which tenants it hosts, so the
// panel applies a reported figure only when the resource is homed on
// the reporting node.
type ResourceHome int

const (
	// ResourceUnknown means no live row matches the reported identifier.
	ResourceUnknown ResourceHome = iota
	// ResourceOnNode means the resource's account is homed on the
	// reporting node.
	ResourceOnNode
	// ResourceOnOtherNode means the resource exists but its account is
	// homed on a different node, or on none.
	ResourceOnOtherNode
)

// String names the placement for logs.
func (h ResourceHome) String() string {
	switch h {
	case ResourceOnNode:
		return "on_node"
	case ResourceOnOtherNode:
		return "other_node"
	default:
		return "unknown"
	}
}

// HomeFor classifies a resource whose account is placed on owner
// (Valid=false for an unplaced account) against the reporting node.
func HomeFor(reporter uuid.UUID, owner uuid.NullUUID) ResourceHome {
	if owner.Valid && owner.UUID == reporter {
		return ResourceOnNode
	}
	return ResourceOnOtherNode
}
