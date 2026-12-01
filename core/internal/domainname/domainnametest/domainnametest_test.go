package domainnametest

import (
	"strings"
	"testing"
)

func TestOfLength(t *testing.T) {
	for _, n := range []int{20, 22, 76, 77, 84, 148, 233, 234, 235, 253} {
		name := OfLength("u1234567", n)
		if len(name) != n || !strings.Contains(name, "u1234567.example.com") {
			t.Fatalf("OfLength(%d) = %q (%d characters)", n, name, len(name))
		}
		for _, label := range strings.Split(name, ".") {
			if len(label) == 0 || len(label) > 63 {
				t.Fatalf("OfLength(%d) has label %q", n, label)
			}
		}
	}
}
