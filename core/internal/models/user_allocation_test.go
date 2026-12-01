package models

import (
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// TestNodeAllocationFailsClosedOnAnUnusableAllocation pins the distinction a
// permissive default would erase: an allocation that is configured but parses
// to no usable node must not read as "unrestricted", which is what an empty
// slice means to every caller.
func TestNodeAllocationFailsClosedOnAnUnusableAllocation(t *testing.T) {
	node := uuid.New()

	cases := []struct {
		name       string
		allocation []string
		wantOK     bool
		wantLen    int
		allows     bool
	}{
		{"no allocation is unrestricted", nil, true, 0, true},
		{"an empty allocation is unrestricted", []string{}, true, 0, true},
		{"a usable allocation admits its own node", []string{node.String()}, true, 1, true},
		{"a usable allocation refuses a stranger", []string{uuid.NewString()}, true, 1, false},
		{"an unparseable allocation fails closed", []string{"not-a-uuid"}, false, 0, false},
		{"a partly unparseable allocation keeps what parses", []string{"not-a-uuid", node.String()}, true, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &User{AllowedNodeIDs: pq.StringArray(c.allocation)}
			ids, ok := u.NodeAllocation()
			if ok != c.wantOK {
				t.Fatalf("usable = %v, want %v", ok, c.wantOK)
			}
			if len(ids) != c.wantLen {
				t.Fatalf("parsed %d node ids, want %d", len(ids), c.wantLen)
			}
			if got := u.AllowsNode(node); got != c.allows {
				t.Fatalf("AllowsNode = %v, want %v", got, c.allows)
			}
		})
	}
}

// TestNodeAllocationOfANilUserIsUnrestricted keeps the helper safe on the
// path where a caller has no user loaded; the ownership check that matters
// happens before it.
func TestNodeAllocationOfANilUserIsUnrestricted(t *testing.T) {
	var u *User
	ids, ok := u.NodeAllocation()
	if !ok || len(ids) != 0 {
		t.Fatalf("nil user: got (%v, %v), want (empty, true)", ids, ok)
	}
}
