package service

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClusterSerialCompare(t *testing.T) {
	const half = uint32(1) << 31
	tests := []struct {
		name        string
		a, b        uint32
		want        int
		wantDefined bool
	}{
		{"equal", 7, 7, 0, true},
		{"equal at max", math.MaxUint32, math.MaxUint32, 0, true},
		{"behind", 1, 2, -1, true},
		{"ahead", 2, 1, 1, true},
		{"wrap: max is behind zero", math.MaxUint32, 0, -1, true},
		{"wrap: zero is ahead of max", 0, math.MaxUint32, 1, true},
		{"wrap: small is ahead of near max", 5, math.MaxUint32 - 5, 1, true},
		{"just under half range is ahead", half - 1, 0, 1, true},
		{"just over half range is behind", half + 1, 0, -1, true},
		{"exact half range forward", 0, half, 0, false},
		{"exact half range backward", half, 0, 0, false},
		{"exact half range across wrap", 10, 10 + half, 0, false},
		{"brief: 1 vs 2", 1, 2, -1, true},
		{"brief: 4294967295 vs 1, 1 is newer", 4294967295, 1, -1, true},
		{"brief: 0 vs 2147483648 is undefined", 0, 2147483648, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, defined := SerialCompare(tt.a, tt.b)
			assert.Equal(t, tt.wantDefined, defined)
			assert.Equal(t, tt.want, got)
		})
	}
}
