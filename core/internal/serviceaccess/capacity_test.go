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
