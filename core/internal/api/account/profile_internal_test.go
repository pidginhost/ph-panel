package account

import (
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestQuotaWarnings(t *testing.T) {
	plan := &models.Plan{DiskSpaceMB: 1000, BandwidthMB: 2000}
	account := &models.Account{DiskUsedMB: 800, BandwidthUsedMB: 1900}

	got := quotaWarnings(account, plan)
	if len(got) != 2 {
		t.Fatalf("expected 2 warnings, got %#v", got)
	}
	if got[0].Resource != "disk" || got[0].Level != "warning" || got[0].Percent != 80 {
		t.Fatalf("unexpected disk warning: %#v", got[0])
	}
	if got[1].Resource != "bandwidth" || got[1].Level != "critical" || got[1].Percent != 95 {
		t.Fatalf("unexpected bandwidth warning: %#v", got[1])
	}
}

func TestQuotaWarningsUsesAccountOverrides(t *testing.T) {
	diskLimit := int64(500)
	bandwidthLimit := int64(0)
	account := &models.Account{
		DiskUsedMB:          450,
		BandwidthUsedMB:     9999,
		OverrideDiskSpaceMB: &diskLimit,
		OverrideBandwidthMB: &bandwidthLimit,
	}
	plan := &models.Plan{DiskSpaceMB: 1000, BandwidthMB: 1000}

	got := quotaWarnings(account, plan)
	if len(got) != 1 {
		t.Fatalf("expected only disk warning, got %#v", got)
	}
	if got[0].Resource != "disk" || got[0].LimitMB != 500 || got[0].Percent != 90 {
		t.Fatalf("unexpected override warning: %#v", got[0])
	}
}

func TestBuildQuotaSummaryUsesEffectiveLimits(t *testing.T) {
	diskLimit := int64(500)
	domainLimit := 4
	databaseLimit := 0
	redisLimit := 256
	account := &models.Account{
		DiskUsedMB:               250,
		BandwidthUsedMB:          1500,
		RedisUsedMB:              64,
		OverrideDiskSpaceMB:      &diskLimit,
		OverrideMaxDomains:       &domainLimit,
		OverrideMaxDatabases:     &databaseLimit,
		OverrideRedisMaxMemoryMB: &redisLimit,
	}
	plan := &models.Plan{
		DiskSpaceMB:        1000,
		BandwidthMB:        3000,
		MaxDomains:         10,
		MaxSubdomains:      20,
		MaxEmailAccounts:   15,
		MaxEmailForwarders: 25,
		MaxDatabases:       8,
		MaxDatabaseUsers:   6,
		MaxParkedDomains:   3,
		RedisMaxMemoryMB:   1024,
	}

	got := buildQuotaSummary(account, plan, resourceCounts{
		Domains:         2,
		Subdomains:      5,
		EmailAccounts:   3,
		EmailForwarders: 4,
		Databases:       9,
		DatabaseUsers:   2,
		ParkedDomains:   1,
	})

	if got.Disk.Limit != 500 || got.Disk.Percent != 50 {
		t.Fatalf("disk quota = %#v, want 250/500 at 50%%", got.Disk)
	}
	if got.Bandwidth.Limit != 3000 || got.Bandwidth.Percent != 50 {
		t.Fatalf("bandwidth quota = %#v, want 1500/3000 at 50%%", got.Bandwidth)
	}
	if got.Domains.Limit != 4 || got.Domains.Percent != 50 {
		t.Fatalf("domain quota = %#v, want 2/4 at 50%%", got.Domains)
	}
	if !got.Databases.Unlimited || got.Databases.Limit != 0 || got.Databases.Percent != 0 {
		t.Fatalf("database quota = %#v, want unlimited override", got.Databases)
	}
	if got.EmailForwarders.Limit != 25 || got.DatabaseUsers.Limit != 6 {
		t.Fatalf("plan-only quotas = forwarders %#v db users %#v", got.EmailForwarders, got.DatabaseUsers)
	}
	if got.ParkedDomains.Limit != 3 || got.ParkedDomains.Used != 1 || got.ParkedDomains.Unlimited || got.ParkedDomains.Percent != roundPercent(100.0/3) {
		t.Fatalf("parked domain quota = %#v, want 1/3", got.ParkedDomains)
	}
	if got.Redis.Limit != 256 || got.Redis.Used != 64 || got.Redis.Unlimited || got.Redis.Percent != 25 {
		t.Fatalf("redis quota = %#v, want 64/256 at 25%% (override)", got.Redis)
	}
}
