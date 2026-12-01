package control

import "slices"

// Bounds on the capability list an agent may report. The list is a small
// fixed vocabulary in practice; these caps exist so a buggy or hostile
// agent cannot grow its node_health row without limit. Anything over the
// count cap is truncated rather than rejected, because dropping the whole
// heartbeat over a malformed extra token would cost the panel its liveness
// signal for that node. Candidate inspection is separately capped so an
// attacker cannot amplify protobuf decoding with an unbounded scan or map.
const (
	maxCapabilities     = 32
	maxCapabilityLen    = 64
	maxCapabilityInputs = maxCapabilities * 4
)

// sanitizeCapabilities normalises the capability tokens from a heartbeat
// into what the panel is willing to store: within the contract's alphabet,
// deduplicated, sorted, and bounded.
//
// Sorting keeps the stored value stable across beats so an unchanged node
// does not produce a different row each time. Tokens outside the agreed
// alphabet are dropped rather than coerced — the panel matches these
// exactly when gating tenant controls, so guessing at a near-miss would be
// worse than ignoring it.
func sanitizeCapabilities(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	inputCount := min(len(in), maxCapabilityInputs)
	seen := make(map[string]struct{}, min(inputCount, maxCapabilities))
	out := make([]string, 0, min(inputCount, maxCapabilities))
	for _, raw := range in[:inputCount] {
		if raw == "" || len(raw) > maxCapabilityLen || !isCapabilityToken(raw) {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		out = append(out, raw)
		if len(out) == maxCapabilities {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}

// isCapabilityToken reports whether a token matches the wire contract:
// lowercase ASCII letters, digits, '-' and '_'.
func isCapabilityToken(token string) bool {
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
