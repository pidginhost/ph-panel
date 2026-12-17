package models

import (
	"time"

	"github.com/google/uuid"
)

const (
	SpamFilterModeStandard = "standard"
	SpamFilterModeStrict   = "strict"
	SpamFilterModeRelaxed  = "relaxed"

	DefaultSpamSubjectPrefix = "[SPAM]"

	// SuspensionReasonBandwidth is Account.SuspensionReason for a
	// suspension the bandwidth cap enforcer set; it lifts only those. The
	// reason is empty for an active account and an owner or system
	// suspension.
	SuspensionReasonBandwidth = "bandwidth"
	// SuspensionReasonReseller marks a suspension the account's reseller
	// set, the only kind a reseller may lift. Empty means the owner or the
	// system set it.
	SuspensionReasonReseller = "reseller"
)

type Account struct {
	ID         uuid.UUID   `json:"id"`
	Kind       AccountKind `json:"kind,omitzero"`
	UserID     uuid.UUID   `json:"user_id"`
	ResellerID uuid.UUID   `json:"reseller_id"`
	PlanID     *uuid.UUID  `json:"plan_id,omitempty"`
	NodeID     *uuid.UUID  `json:"node_id,omitempty"`
	// DbClusterID points the account's databases at a Patroni HA cluster
	// (per-account, v1). NULL = legacy node-local placement: databases
	// live on NodeID. Engine-gated at the push boundary, so an account
	// with a PostgreSQL cluster pointer still routes its MariaDB
	// databases to NodeID.
	DbClusterID              *uuid.UUID `json:"db_cluster_id,omitempty"`
	MainDomain               string     `json:"main_domain"`
	HomeDir                  string     `json:"home_dir"`
	Status                   string     `json:"status"`
	BillingHold              bool       `json:"billing_hold,omitempty"`
	SuspensionReason         string     `json:"suspension_reason,omitempty"`
	DiskUsedMB               int64      `json:"disk_used_mb"`
	BandwidthUsedMB          int64      `json:"bandwidth_used_mb"`
	CPUPct5Min               float64    `json:"cpu_pct_5min"`
	ConcurrentProcs          int        `json:"concurrent_procs"`
	ErrorCount5Min           int        `json:"error_count_5min"`
	MemoryUsedMB             int64      `json:"memory_used_mb"`
	MemoryLimitMB            int64      `json:"memory_limit_mb"`
	OverrideDiskSpaceMB      *int64     `json:"override_disk_space_mb,omitempty"`
	OverrideBandwidthMB      *int64     `json:"override_bandwidth_mb,omitempty"`
	OverrideMaxDomains       *int       `json:"override_max_domains,omitempty"`
	OverrideMaxSubdomains    *int       `json:"override_max_subdomains,omitempty"`
	OverrideMaxEmailAccounts *int       `json:"override_max_email_accounts,omitempty"`
	OverrideMaxDatabases     *int       `json:"override_max_databases,omitempty"`
	OverrideRedisMaxMemoryMB *int       `json:"override_redis_max_memory_mb,omitempty"`
	// RedisUsedMB is a best-effort snapshot of the tenant's Redis
	// memory usage, updated by tenant_usage events from the agent.
	RedisUsedMB int64 `json:"redis_used_mb"`
	// RuntimeName / RuntimeVersion select the stack the agent spawns
	// for this account's domains. Maps to RuntimeConfig in the agent
	// proto. Hosting defaults to php / 8.5. Static has no version.
	RuntimeName    string `json:"runtime_name"`
	RuntimeVersion string `json:"runtime_version"`
	// PHPIniOverrides rides via RuntimeConfig.settings to the agent (GL #40).
	PHPIniOverrides    map[string]string `json:"php_ini_overrides,omitempty"`
	SpamFilterMode     string            `json:"spam_filter_mode"`
	SpamSubjectPrefix  string            `json:"spam_subject_prefix"`
	SpamAllowlist      []string          `json:"spam_allowlist"`
	SpamBlocklist      []string          `json:"spam_blocklist"`
	SpamScoreThreshold float64           `json:"spam_score_threshold"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// EffectiveStatus keeps a billing hold independent of an operator or traffic suspension.
func (a Account) EffectiveStatus() string {
	if a.BillingHold && a.Status == StatusActive {
		return StatusSuspended
	}
	return a.Status
}
