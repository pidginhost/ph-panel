package models

import (
	"database/sql"
	"slices"
	"time"

	"github.com/google/uuid"
)

// NodeHealth is the panel's view of a single agent's liveness. One row
// per node, overwritten on every Heartbeat. ReceivedAt is the field
// the write-gate middleware consults — it is the panel's own clock at
// the time the heartbeat arrived, not the agent's self-report.
//
// The Load* fields are nullable: agents that cannot gather accurate
// host readings (for example, dev builds on an unsupported OS) leave
// the sub-message unset on the wire, and the panel stores NULL rather
// than a misleading zero. A fleet dashboard treats NULL as "unknown"
// and a live zero as a genuinely idle host.
type NodeHealth struct {
	Storage           []StorageVolume `json:"-"`
	StorageObservedAt *time.Time      `json:"-"`
	NodeID            uuid.UUID       `json:"node_id"`
	ReceivedAt        time.Time       `json:"received_at"`
	AgentSentAt       sql.NullTime    `json:"agent_sent_at"`
	AgentVersion      string          `json:"agent_version"`
	BuildHash         string          `json:"build_hash"`
	UptimeSeconds     int64           `json:"uptime_seconds"`
	TenantCount       int32           `json:"tenant_count"`
	CPUPct            sql.NullFloat64 `json:"cpu_pct"`
	MemPct            sql.NullFloat64 `json:"mem_pct"`
	DiskPct           sql.NullFloat64 `json:"disk_pct"`
	CPUCount          sql.NullInt32   `json:"cpu_count"`
	MemTotalBytes     sql.NullInt64   `json:"mem_total_bytes"`
	DiskTotalBytes    sql.NullInt64   `json:"disk_total_bytes"`

	// Capabilities are the optional host features the agent reported it
	// can currently serve, as stable lowercase tokens ("waf"). They are
	// host state, refreshed on every heartbeat, so a node that gains or
	// loses a capability converges without a restart. Empty means none.
	Capabilities []string `json:"capabilities"`

	UpdatedAt time.Time `json:"updated_at"`
}

// HasCapability reports whether the agent said this node can serve the
// named optional feature.
//
// Anything other than an exact match on a reported token is false, nil
// receiver included: the panel gates tenant-facing controls on this, so
// "not reported" must mean "not available" rather than "unknown, assume
// yes". An agent too old to send the field reports nothing at all, and an
// empty token is never a capability.
func (h *NodeHealth) HasCapability(token string) bool {
	if h == nil || token == "" {
		return false
	}
	return slices.Contains(h.Capabilities, token)
}

// IsStale returns true when the last heartbeat is older than window.
// Callers pass the configured staleness window (default 30s). A never-
// seen node (zero ReceivedAt) is stale by construction.
func (h *NodeHealth) IsStale(now time.Time, window time.Duration) bool {
	if h == nil || h.ReceivedAt.IsZero() {
		return true
	}
	return now.Sub(h.ReceivedAt) > window
}

const StaticProfileCapability = "node_profile_static_v1"

// StorageVolume is one filesystem shared by one or more static node roles.
type StorageVolume struct {
	Roles          []string `json:"roles"`
	UsedBytes      uint64   `json:"used_bytes"`
	AvailableBytes uint64   `json:"available_bytes"`
	UsedInodes     uint64   `json:"used_inodes"`
	FreeInodes     uint64   `json:"free_inodes"`
	Unavailable    bool     `json:"unavailable"`
}
