package serviceaccess

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestStorageAdmission(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		disk   int64
		allow  bool
		change func([]models.StorageVolume)
	}{
		{"Launch", 512, true, nil},
		{"Plus", 2048, true, nil},
		{"Pro", 5120, false, nil},
		{"Pro Max", 25600, false, nil},
		{"15 GiB on 40 GiB ext4", 15360, true, func(v []models.StorageVolume) { v[2].AvailableBytes = 40292626432 }},
		{"15 GiB exact reserve", 15360, true, func(v []models.StorageVolume) { v[2].AvailableBytes = 34048 << 20 }},
		{"15 GiB short by one byte", 15360, false, func(v []models.StorageVolume) { v[2].AvailableBytes = (34048 << 20) - 1 }},
		{"15 GiB insufficient home", 15360, false, func(v []models.StorageVolume) { v[2].AvailableBytes = 40 << 30; v[1].AvailableBytes = (16 << 30) - 1 }},
		{"25 GiB on 40 GiB ext4", 25600, false, func(v []models.StorageVolume) { v[2].AvailableBytes = 40292626432 }},
		{"Plus short by one byte", 2048, false, func(v []models.StorageVolume) { v[2].AvailableBytes = (7 << 30) - 1 }},
		{"unbounded", 0, false, nil},
		{"overflow", math.MaxInt64, false, nil},
		{"home short", 512, false, func(v []models.StorageVolume) { v[1].AvailableBytes = (1536 << 20) - 1 }},
		{"missing history", 512, false, func(v []models.StorageVolume) { v[2].Roles = nil }},
		{"shared history", 512, false, func(v []models.StorageVolume) { v[1].Roles = append(v[1].Roles, "releases"); v[2].Roles = nil }},
		{"no inodes", 512, false, func(v []models.StorageVolume) { v[1].UsedInodes = 1; v[1].FreeInodes = 0 }},
		{"staging down", 512, false, func(v []models.StorageVolume) { v[0].Unavailable = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := []models.StorageVolume{
				{Roles: []string{"system", "uploads"}, AvailableBytes: 30 << 30, FreeInodes: 500000},
				{Roles: []string{"homes"}, AvailableBytes: 59 << 30, FreeInodes: 500000},
				{Roles: []string{"releases"}, AvailableBytes: 9450 << 20, FreeInodes: 500000},
			}
			if tc.change != nil {
				tc.change(v)
			}
			h := &models.NodeHealth{ReceivedAt: now, StorageObservedAt: &now, Storage: v}
			require.Equal(t, tc.allow, fitsStaticStorage(h, tc.disk, now))
			h.ReceivedAt = now.Add(time.Second)
			require.False(t, fitsStaticStorage(h, tc.disk, h.ReceivedAt))
		})
	}
}

// A node that keeps earlier versions in the homes puts nothing new on the
// release volume, so orders do not depend on it, present or not.
func TestCapacityWithoutReleaseVolume(t *testing.T) {
	now := time.Now()
	const disk = 25600
	enough := uint64(disk)<<20 + 1<<30
	for _, tc := range []struct {
		name    string
		homes   uint64
		release *models.StorageVolume
		with    bool // allowed with the capability
		without bool // and without it
		paused  bool // without the capability
	}{
		{name: "no volume", homes: enough, with: true},
		{name: "no volume, homes short by one byte", homes: enough - 1},
		{name: "free volume", homes: enough, release: &models.StorageVolume{AvailableBytes: 100 << 30, FreeInodes: 5}, with: true, without: true},
		{name: "full volume", homes: enough, release: &models.StorageVolume{UsedBytes: 1 << 30}, with: true, paused: true},
		{name: "volume without inodes", homes: enough, release: &models.StorageVolume{AvailableBytes: 100 << 30, UsedInodes: 5}, with: true, paused: true},
		{name: "unavailable volume", homes: enough, release: &models.StorageVolume{Unavailable: true}, with: true},
		{name: "releases beside the homes", homes: enough, release: &models.StorageVolume{Roles: []string{"homes"}}, with: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homes := models.StorageVolume{Roles: []string{"homes"}, AvailableBytes: tc.homes, FreeInodes: 5}
			volumes := []models.StorageVolume{{Roles: []string{"system", "uploads"}, AvailableBytes: 1 << 30, FreeInodes: 5}}
			if tc.release != nil && tc.release.Roles != nil {
				homes.Roles = append(homes.Roles, "releases")
			} else if tc.release != nil {
				tc.release.Roles = []string{"releases"}
				volumes = append(volumes, *tc.release)
			}
			h := &models.NodeHealth{ReceivedAt: now, StorageObservedAt: &now, Storage: append(volumes, homes)}
			require.Equal(t, tc.without, fitsStaticStorage(h, disk, now), "without the capability")
			require.Equal(t, tc.paused, h.StaticOrdersPaused())
			h.Capabilities = []string{models.StaticRevisionsCapability}
			require.Equal(t, tc.with, fitsStaticStorage(h, disk, now), "with the capability")
			require.False(t, h.StaticOrdersPaused())
			h.Storage[len(h.Storage)-1].UsedBytes = 100 * tc.homes
			require.True(t, h.StaticOrdersPaused(), "full homes")
		})
	}
}
