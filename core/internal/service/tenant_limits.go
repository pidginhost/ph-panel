package service

import (
	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

// cpuPeriodMicros is the cgroup v2 CPU period the agent uses. A plan's
// CPULimit (percentage) is translated into cpu_quota = CPULimit/100 *
// period. 100000 micros == 100 ms, which is the Linux default and
// matches what the agent's system provisioner configures.
const cpuPeriodMicros = 100_000

// BuildResourceLimits derives the agent-facing ResourceLimits proto
// from the panel-side Plan, overlaid with any per-account overrides.
// Plan fields use mixed units (MB for memory/disk, percent for CPU,
// MBps for IO); this helper is the single place those conversions
// happen so the hook and any future callers speak the same language.
//
// Returns nil when plan is nil — the caller should decide whether
// that's a push-worthy event or a skip.
func BuildResourceLimits(plan *models.Plan, account *models.Account) *agentv1.ResourceLimits {
	if plan == nil {
		return nil
	}

	// Effective disk quota: override wins if set, else plan default.
	diskMB := plan.DiskSpaceMB
	if account != nil && account.OverrideDiskSpaceMB != nil {
		diskMB = *account.OverrideDiskSpaceMB
	}

	redisMB := plan.RedisMaxMemoryMB
	if account != nil && account.OverrideRedisMaxMemoryMB != nil {
		redisMB = *account.OverrideRedisMaxMemoryMB
	}

	// VmemMB is the virtual-memory cap the plan advertises; this is
	// the number the agent enforces via memory.max on the tenant's
	// cgroup. Falls back to MemoryMB (which historically meant
	// physical memory) when VmemMB is unset so older plans still
	// produce a usable limit.
	memMB := plan.EnforcedMemoryMB()

	// CPULimit is a percentage — 100 == one full core, 50 == half a
	// core. Convert to cgroup v2 cpu.max shape: (quota, period).
	// When CPULimit is zero we emit zero quota / period which the
	// agent reads as "unlimited" — matching the no-limit default.
	var cpuQuota, cpuPeriod uint64
	if plan.CPULimit > 0 {
		cpuQuota = uint64(plan.CPULimit) * cpuPeriodMicros / 100
		cpuPeriod = cpuPeriodMicros
	}

	// IOLimit is an MB/s cap. Apply symmetrically to read and write
	// since the plan model carries a single number; a split-limit
	// plan model would need two fields here.
	var ioBPS uint64
	if plan.IOLimit > 0 {
		ioBPS = uint64(plan.IOLimit) * 1024 * 1024
	}

	// IOPSLimit is an operations/sec cap. Like IOLimit it is a single
	// plan number applied symmetrically to read and write (riops/wiops
	// on the agent's io.max). Zero leaves IOPS unlimited — the agent
	// omits the key rather than writing 0 (which cgroup v2 reads as
	// "block all IO").
	var ioIOPS uint64
	if plan.IOPSLimit > 0 {
		ioIOPS = uint64(plan.IOPSLimit) // #nosec G115 -- positive admin-curated int
	}

	// Inode caps: soft/hard counts fed to setquota's inode columns on
	// the agent. Zero on either stays unlimited.
	var inodesSoft, inodesHard uint64
	if plan.InodesSoft > 0 {
		inodesSoft = uint64(plan.InodesSoft) // #nosec G115 -- positive admin-curated int
	}
	if plan.InodesHard > 0 {
		inodesHard = uint64(plan.InodesHard) // #nosec G115 -- positive admin-curated int
	}

	// MaxEntryProcs caps php-fpm pm.max_children on the agent. Zero
	// keeps the agent's built-in default (10).
	var maxEntryProcs uint32
	if plan.MaxEntryProcs > 0 {
		maxEntryProcs = uint32(plan.MaxEntryProcs) // #nosec G115 -- positive admin-curated int
	}

	// Nproc is the PID cap. Zero means unlimited. Plan limits are
	// admin-curated non-negative ints; no attacker-controlled path
	// reaches these conversions.
	var pidsMax uint32
	if plan.Nproc > 0 {
		pidsMax = uint32(plan.Nproc) // #nosec G115 -- plan.Nproc is admin-curated and always >= 0 here
	}

	var outboundMailPerHour uint32
	if plan.OutboundMailPerHour > 0 {
		outboundMailPerHour = uint32(plan.OutboundMailPerHour) // #nosec G115 -- positive admin-curated int
	}

	// BandwidthKBps is OFF by default. plan.BandwidthMB describes a
	// MONTHLY quota (e.g. "10GB/month"), not a per-connection rate
	// cap — the previous translation produced ~4 KB/s for a 10GB
	// plan and made every WP page take 15+ seconds to load. Quota
	// enforcement belongs in a counter that suspends the tenant
	// when usage crosses the threshold (tracked under #18 in the
	// fleet roadmap). Per-connection rate caps need their own
	// `plan.bandwidth_kbps_per_connection` field; until then,
	// nginx's limit_rate stays unset.
	var bandwidthKBps uint32 = 0
	_ = plan.BandwidthMB

	return &agentv1.ResourceLimits{
		CpuQuotaUs:          cpuQuota,
		CpuPeriodUs:         cpuPeriod,
		MemoryMaxBytes:      uint64(memMB) * 1024 * 1024, // #nosec G115 -- memMB is plan-level int, non-negative
		IoReadBps:           ioBPS,
		IoWriteBps:          ioBPS,
		PidsMax:             pidsMax,
		DiskQuotaBytes:      uint64(diskMB) * 1024 * 1024, // #nosec G115 -- diskMB is plan/override int64, non-negative
		BandwidthKbps:       bandwidthKBps,
		OutboundMailPerHour: outboundMailPerHour,
		RedisMaxMemoryBytes: uint64(redisMB) * 1024 * 1024, // #nosec G115 -- plan/override int, non-negative
		InodesSoft:          inodesSoft,
		InodesHard:          inodesHard,
		IoReadIops:          ioIOPS,
		IoWriteIops:         ioIOPS,
		MaxEntryProcs:       maxEntryProcs,
	}
}
