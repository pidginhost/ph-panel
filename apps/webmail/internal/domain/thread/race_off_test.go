//go:build !race

package thread

// raceEnabled reports whether the race detector instruments this test
// binary. It slows the builder by more than an order of magnitude, so
// wall-clock bounds are scaled with it.
const raceEnabled = false
