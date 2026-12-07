package service

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestBuildResourceLimitsCarriesOutboundMailCap(t *testing.T) {
	limits := BuildResourceLimits(&models.Plan{OutboundMailPerHour: 75}, nil)

	assert.NotNil(t, limits)
	assert.Equal(t, uint32(75), limits.GetOutboundMailPerHour())
}

func TestBuildResourceLimitsCarriesRedisQuota(t *testing.T) {
	// Plan-only: 128 MB → 128*1024*1024 bytes.
	limits := BuildResourceLimits(&models.Plan{RedisMaxMemoryMB: 128}, nil)
	assert.NotNil(t, limits)
	assert.Equal(t, uint64(128*1024*1024), limits.GetRedisMaxMemoryBytes())

	// Account override wins: 64 MB → 64*1024*1024 bytes.
	overrideMB := 64
	limits2 := BuildResourceLimits(
		&models.Plan{RedisMaxMemoryMB: 128},
		&models.Account{OverrideRedisMaxMemoryMB: &overrideMB},
	)
	assert.NotNil(t, limits2)
	assert.Equal(t, uint64(64*1024*1024), limits2.GetRedisMaxMemoryBytes())
}

func TestBuildResourceLimitsCarriesInodeQuota(t *testing.T) {
	limits := BuildResourceLimits(&models.Plan{InodesSoft: 50000, InodesHard: 100000}, nil)
	assert.NotNil(t, limits)
	assert.Equal(t, uint64(50000), limits.GetInodesSoft())
	assert.Equal(t, uint64(100000), limits.GetInodesHard())
}

func TestBuildResourceLimitsCarriesIOPS(t *testing.T) {
	// A single plan iops_limit maps symmetrically to read + write.
	limits := BuildResourceLimits(&models.Plan{IOPSLimit: 3000}, nil)
	assert.NotNil(t, limits)
	assert.Equal(t, uint64(3000), limits.GetIoReadIops())
	assert.Equal(t, uint64(3000), limits.GetIoWriteIops())

	// Unset iops_limit leaves both at zero (unlimited).
	zero := BuildResourceLimits(&models.Plan{}, nil)
	assert.Equal(t, uint64(0), zero.GetIoReadIops())
	assert.Equal(t, uint64(0), zero.GetIoWriteIops())
}

func TestBuildResourceLimitsCarriesMaxEntryProcs(t *testing.T) {
	limits := BuildResourceLimits(&models.Plan{MaxEntryProcs: 25}, nil)
	assert.NotNil(t, limits)
	assert.Equal(t, uint32(25), limits.GetMaxEntryProcs())

	// Unset stays zero → agent keeps its built-in default.
	zero := BuildResourceLimits(&models.Plan{}, nil)
	assert.Equal(t, uint32(0), zero.GetMaxEntryProcs())
}
