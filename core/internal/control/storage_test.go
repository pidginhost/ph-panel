package control

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"
)

func TestStorageSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sample *panelv1.StorageVolume
	}{
		{"nil", nil},
		{"unknown", &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads", "/tmp"}, UsedBytes: 1}},
		{"duplicate", &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads", "uploads"}, UsedBytes: 1}},
		{"order", &panelv1.StorageVolume{Roles: []string{"homes", "system", "uploads"}, UsedBytes: 1}},
		{"partial", &panelv1.StorageVolume{Roles: []string{"system"}, UsedBytes: 1}},
		{"empty", &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads"}}},
		{"overflow", &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads"}, UsedBytes: math.MaxUint64, AvailableBytes: 1}},
		{"inode overflow", &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads"}, UsedBytes: 1, UsedInodes: math.MaxUint64, FreeInodes: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Nil(t, storageSnapshot([]*panelv1.StorageVolume{tc.sample}))
		})
	}
	valid := &panelv1.StorageVolume{Roles: []string{"system", "homes", "uploads"}, UsedBytes: 1}
	require.Len(t, storageSnapshot([]*panelv1.StorageVolume{valid, {Roles: []string{"releases"}, Unavailable: true}}), 2)
	require.Nil(t, storageSnapshot([]*panelv1.StorageVolume{valid, valid}))
}
