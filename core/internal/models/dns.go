package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	DnsZoneStatusActive   = "active"
	DnsZoneStatusInactive = "inactive"
)

type DnsZone struct {
	ID          uuid.UUID      `json:"id"`
	DomainID    uuid.UUID      `json:"domain_id"`
	Status      string         `json:"status"`
	Nameservers pq.StringArray `json:"nameservers"`
	AdminEmail  string         `json:"admin_email"`
	Serial      int64          `json:"serial"`
	Refresh     int            `json:"refresh"`
	Retry       int            `json:"retry"`
	Expire      int            `json:"expire"`
	MinimumTTL  int            `json:"minimum_ttl"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

type DnsRecord struct {
	ID       uuid.UUID `json:"id"`
	ZoneID   uuid.UUID `json:"zone_id"`
	Type     string    `json:"type"`
	Name     string    `json:"name"`
	Content  string    `json:"content"`
	TTL      int       `json:"ttl"`
	Priority int       `json:"priority"`
	Comment  string    `json:"comment"`
	// Managed marks a row the mail DNS automation created and still owns.
	// The automation only updates or removes managed rows; any edit made
	// through the DNS API clears the flag and hands the row to the tenant.
	Managed   bool      `json:"managed"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const (
	NSApplyPhaseApply    = "apply"
	NSApplyPhaseVerify   = "verify"
	NSApplyPhaseDone     = "done"
	NSApplyPhaseCanceled = "canceled"
)

// NSApplyJob rewrites every zone's apex NS to one fleet nameserver
// revision, then checks each zone's node serves it. Pending counts zones
// not yet seen served correctly. NotServed counts zones left out of the
// check because their account is on a node without DNS, or on none.
type NSApplyJob struct {
	ID               uuid.UUID      `json:"id"`
	SettingsRevision int64          `json:"settings_revision"`
	Nameservers      pq.StringArray `json:"nameservers"`
	Phase            string         `json:"phase"`
	Cursor           *uuid.UUID     `json:"-"`
	Changed          int            `json:"changed"`
	Unchanged        int            `json:"unchanged"`
	Failed           int            `json:"failed"`
	Verified         int            `json:"verified"`
	Pending          int            `json:"pending"`
	NotServed        int            `json:"not_served"`
	LastError        string         `json:"last_error"`
	ClaimedBy        string         `json:"-"`
	ClaimedAt        *time.Time     `json:"-"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// NSApplyPendingZone is a zone whose node did not serve the job's
// nameservers at the last check, and what it served instead.
type NSApplyPendingZone struct {
	Domain string `json:"domain"`
	Served string `json:"served"`
}

// Fleet nameserver stage phases. Staging and canceling are unfinished.
const (
	NSStagePhaseStaging   = "staging"
	NSStagePhaseCanceling = "canceling"
	NSStagePhaseActivated = "activated"
	NSStagePhaseCanceled  = "canceled"
)

// NSStageEntry is one proposed fleet nameserver, stored like the setting.
type NSStageEntry struct {
	Name   string    `json:"name"`
	NodeID uuid.UUID `json:"node_id"`
}

// NSStageJob is a fleet nameserver edit that adds publishers. The
// candidates copy every zone first; the setting is written only once
// they hold all of it.
type NSStageJob struct {
	ID           uuid.UUID      `json:"id"`
	BaseRevision int64          `json:"base_revision"`
	Entries      []NSStageEntry `json:"entries"`
	Candidates   []uuid.UUID    `json:"candidates"`
	Phase        string         `json:"phase"`
	// BlockedReason says what the latest check is waiting for.
	BlockedReason string `json:"blocked_reason"`
	ZonesTotal    int    `json:"zones_total"`
	ZonesReady    int    `json:"zones_ready"`
	// Fingerprint and TargetGenerations describe the verification pass.
	Fingerprint       []byte              `json:"-"`
	TargetGenerations map[uuid.UUID]int64 `json:"-"`
	ActivatedRevision *int64              `json:"activated_revision"`
	ConvergedAt       *time.Time          `json:"converged_at"`
	CreatedBy         *uuid.UUID          `json:"created_by"`
	CanceledBy        *uuid.UUID          `json:"canceled_by"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
	CheckedAt         *time.Time          `json:"checked_at"`
	ActivatedAt       *time.Time          `json:"activated_at"`
	CancelRequestedAt *time.Time          `json:"cancel_requested_at"`
	CanceledAt        *time.Time          `json:"canceled_at"`
}

// Unfinished reports whether the stage still blocks other fleet edits.
func (j *NSStageJob) Unfinished() bool {
	return j.Phase == NSStagePhaseStaging || j.Phase == NSStagePhaseCanceling
}
