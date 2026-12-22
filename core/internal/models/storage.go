package models

import "math/bits"

// StaticOrderPausePercent applies to any filesystem serving a static node.
const StaticOrderPausePercent = 95

// Use a double-width product to avoid overflow and rounding up at thresholds.
// The receiver has already checked that used + free fits in a uint64.
func storagePercent(used, free uint64) int {
	total := used + free
	if total == 0 {
		return 0
	}
	hi, lo := bits.Mul64(used, 100)
	pct, _ := bits.Div64(hi, lo, total)
	return int(pct) // #nosec G115 -- percentage bounded by 100
}

// UsagePercent uses available blocks, excluding the filesystem reserve.
func (v StorageVolume) UsagePercent() (int, int) {
	return storagePercent(v.UsedBytes, v.AvailableBytes), storagePercent(v.UsedInodes, v.FreeInodes)
}

// StaticOrdersPaused uses the same sample as the alert, independently of
// the notification schedule and any silence the Owner has applied.
func (h *NodeHealth) StaticOrdersPaused() bool {
	if h == nil {
		return false
	}
	for _, v := range h.Storage {
		space, inodes := v.UsagePercent()
		if max(space, inodes) >= StaticOrderPausePercent {
			return true
		}
	}
	return false
}
