package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// AccountKind omits the original hosting kind from existing JSON payloads.
type AccountKind string

func (k AccountKind) IsZero() bool { return k == "" || k == KindHosting }

const (
	KindHosting = "hosting"
	KindStatic  = "static"
)

type Plan struct {
	ID                  uuid.UUID      `json:"id"`
	Kind                AccountKind    `json:"kind,omitzero"`
	Name                string         `json:"name"`
	Description         string         `json:"description"`
	DiskSpaceMB         int64          `json:"disk_space_mb"`
	BandwidthMB         int64          `json:"bandwidth_mb"`
	MemoryMB            int            `json:"memory_mb"`
	CPUCores            int            `json:"cpu_cores"`
	MaxDomains          int            `json:"max_domains"`
	MaxSubdomains       int            `json:"max_subdomains"`
	MaxParkedDomains    int            `json:"max_parked_domains"`
	MaxEmailAccounts    int            `json:"max_email_accounts"`
	MaxEmailForwarders  int            `json:"max_email_forwarders"`
	MaxEmailLists       int            `json:"max_email_lists"`
	EmailQuotaMB        int            `json:"email_quota_mb"`
	OutboundMailPerHour int            `json:"outbound_mail_per_hour"`
	RedisMaxMemoryMB    int            `json:"redis_max_memory_mb"`
	MaxDatabases        int            `json:"max_databases"`
	MaxDatabaseUsers    int            `json:"max_database_users"`
	AppsEnabled         pq.StringArray `json:"apps_enabled"`
	IsDefault           bool           `json:"is_default"`
	CPULimit            int            `json:"cpu_limit"`
	PmemMB              int            `json:"pmem_mb"`
	VmemMB              int            `json:"vmem_mb"`
	MaxEntryProcs       int            `json:"max_entry_procs"`
	Nproc               int            `json:"nproc"`
	IOLimit             int            `json:"io_limit"`
	IOPSLimit           int            `json:"iops_limit"`
	InodesSoft          int            `json:"inodes_soft"`
	InodesHard          int            `json:"inodes_hard"`
	MysqlCPULimit       int            `json:"mysql_cpu_limit"`
	MysqlIOLimit        int            `json:"mysql_io_limit"`
	DedicatedIP         bool           `json:"dedicated_ip"`
	CreatedBy           *uuid.UUID     `json:"created_by,omitempty"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
}

// EnforcedMemoryMB is the memory cap the agent applies: VmemMB, or MemoryMB
// when VmemMB is unset. 0 means unlimited.
func (p *Plan) EnforcedMemoryMB() int {
	if p.VmemMB == 0 {
		return p.MemoryMB
	}
	return p.VmemMB
}

const PlanFeatureBackupSelfRestore = "feature:backup-self-restore"
const PlanFeatureWhitelabel = "feature:whitelabel"

func PlanHasFeature(plan *Plan, feature string) bool {
	if plan == nil {
		return false
	}
	for _, enabled := range plan.AppsEnabled {
		if enabled == feature {
			return true
		}
	}
	return false
}
