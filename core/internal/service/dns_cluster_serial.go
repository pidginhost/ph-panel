package service

// SerialCompare compares two SOA serials in RFC 1982 arithmetic. It
// returns -1, 0 or 1 when a is behind, equal to or ahead of b. Serials
// exactly half the number space apart have no defined order: defined is
// false and callers must treat the pair as inconsistent, never as ordered.
func SerialCompare(a, b uint32) (cmp int, defined bool) {
	const half = uint32(1) << 31
	switch d := b - a; {
	case d == 0:
		return 0, true
	case d == half:
		return 0, false
	case d < half:
		return -1, true
	default:
		return 1, true
	}
}
