package control

import (
	"math"
	"slices"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Validate the entire snapshot before replacing any last-known readings.
// Only fixed role names can become alert scopes or leave via webhooks.
func storageSnapshot(samples []*panelv1.StorageVolume) []models.StorageVolume {
	roles := []string{"system", "homes", "releases", "uploads"}
	if len(samples) == 0 || len(samples) > len(roles) {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]models.StorageVolume, 0, len(samples))
	for _, v := range samples {
		if len(v.GetRoles()) == 0 || len(v.GetRoles()) > len(roles) {
			return nil
		}
		last := -1
		for _, role := range v.Roles {
			idx := slices.Index(roles, role)
			if idx <= last || seen[role] {
				return nil
			}
			seen[role] = true
			last = idx
		}
		if v.UsedBytes > math.MaxUint64-v.AvailableBytes || v.UsedInodes > math.MaxUint64-v.FreeInodes ||
			(!v.Unavailable && v.UsedBytes+v.AvailableBytes == 0) {
			return nil
		}
		out = append(out, models.StorageVolume{
			Roles:     v.Roles,
			UsedBytes: v.UsedBytes, AvailableBytes: v.AvailableBytes,
			UsedInodes: v.UsedInodes, FreeInodes: v.FreeInodes,
			Unavailable: v.Unavailable,
		})
	}
	if !seen["system"] || !seen["homes"] || !seen["uploads"] {
		return nil
	}
	return out
}
