// Package http hosts the JMAP-envelope RPC dispatcher. Domain packages
// register handlers here but do not speak HTTP directly.
package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// maxRefPathDepth caps the number of "/"-separated path segments a
// single back-reference may walk. Without a cap a malicious client can
// burn CPU by submitting "#0/a/a/a/.../a". 16 is well above any
// realistic JMAP shape but low enough to bound work per request.
const maxRefPathDepth = 16

// MethodResponse is the on-wire shape of a single JMAP response tuple:
// [methodName, args, callID]. We use [3]any rather than a struct so
// that encoding/json marshals it as a JSON array, which is what the
// JMAP envelope requires. The args slot is always populated with
// json.RawMessage so callers can either inspect the bytes or stream
// them straight back to the client without a re-encode.
type MethodResponse [3]any

// ResolveBackRef resolves a JMAP-shape back-reference of the form
// "#N", "#N/field", or "#N/field/0/nested" against the slice of
// already-completed method responses for the current batch.
//
// Rules:
//   - The raw string MUST start with '#'. Anything else is rejected so
//     callers can cheaply pre-screen string arguments with
//     strings.HasPrefix.
//   - N is the zero-based index into prev. Out-of-range indices are an
//     error -- we never silently return null.
//   - Each path segment walks into either a JSON object (by field
//     name) or a JSON array (by integer index). Scalars cannot be
//     indexed.
//   - Empty path segments (caused by "#0/", "#0//foo", trailing
//     slashes) are rejected -- JMAP does not define them and silently
//     accepting them would mask client bugs.
//   - Path depth is capped at maxRefPathDepth.
func ResolveBackRef(prev []MethodResponse, raw string) (json.RawMessage, error) {
	if !strings.HasPrefix(raw, "#") {
		return nil, errors.New("rpc: not a back-reference")
	}
	body := raw[1:]
	if body == "" {
		return nil, errors.New("rpc: empty back-reference")
	}
	// SplitN with n=2 gives us ["N"] for "#N" and ["N", "rest"] for
	// "#N/rest". We never want to split the rest further here so the
	// path walker can apply its own validation.
	head, tail, hasTail := strings.Cut(body, "/")
	idx, err := strconv.Atoi(head)
	if err != nil {
		return nil, fmt.Errorf("rpc: ref index not an integer: %q", head)
	}
	if idx < 0 || idx >= len(prev) {
		return nil, fmt.Errorf("rpc: ref index %d out of range [0,%d)", idx, len(prev))
	}
	base, err := rawArgs(prev[idx])
	if err != nil {
		return nil, err
	}
	if !hasTail {
		return base, nil
	}
	if tail == "" {
		return nil, errors.New("rpc: trailing slash in back-reference")
	}
	segs := strings.Split(tail, "/")
	if len(segs) > maxRefPathDepth {
		return nil, fmt.Errorf("rpc: ref path depth %d exceeds max %d", len(segs), maxRefPathDepth)
	}
	for _, s := range segs {
		if s == "" {
			return nil, errors.New("rpc: empty path segment in back-reference")
		}
	}
	return walk(base, segs)
}

// rawArgs returns the args slot of a MethodResponse as a
// json.RawMessage. We accept either an already-encoded RawMessage (the
// fast path; that's what the dispatcher writes) or fall back to
// re-encoding whatever was placed there. The fallback exists so
// hand-built test fixtures don't have to pre-marshal every payload.
func rawArgs(m MethodResponse) (json.RawMessage, error) {
	switch v := m[1].(type) {
	case json.RawMessage:
		return v, nil
	case nil:
		return nil, errors.New("rpc: ref base is nil")
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("rpc: ref base re-encode: %w", err)
		}
		return b, nil
	}
}

// walk descends into data one path segment at a time. At every step it
// tries to interpret cur as a JSON object first; if that fails it
// tries an array. A scalar produces an explicit error so the client
// learns it asked for a field on a string or number.
func walk(data json.RawMessage, path []string) (json.RawMessage, error) {
	cur := data
	for _, p := range path {
		// Object branch.
		var asObj map[string]json.RawMessage
		if err := json.Unmarshal(cur, &asObj); err == nil && asObj != nil {
			next, ok := asObj[p]
			if !ok {
				return nil, fmt.Errorf("rpc: missing field %q", p)
			}
			cur = next
			continue
		}
		// Array branch.
		var asArr []json.RawMessage
		if err := json.Unmarshal(cur, &asArr); err == nil && asArr != nil {
			i, convErr := strconv.Atoi(p)
			if convErr != nil {
				return nil, fmt.Errorf("rpc: non-numeric index %q into array", p)
			}
			if i < 0 {
				return nil, fmt.Errorf("rpc: negative array index %d", i)
			}
			if i >= len(asArr) {
				return nil, fmt.Errorf("rpc: array index %d out of range [0,%d)", i, len(asArr))
			}
			cur = asArr[i]
			continue
		}
		// Anything else -- a JSON string/number/bool/null -- cannot be
		// further indexed.
		return nil, fmt.Errorf("rpc: cannot index scalar at %q", p)
	}
	return cur, nil
}
