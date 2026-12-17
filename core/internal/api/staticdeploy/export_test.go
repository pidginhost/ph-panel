package staticdeploy

import "time"

// SetSliceReadTime replaces the time a slice may take to arrive until the
// test ends.
func SetSliceReadTime(f func(length int64) time.Duration) (restore func()) {
	previous := sliceReadTime
	sliceReadTime = f
	return func() { sliceReadTime = previous }
}
