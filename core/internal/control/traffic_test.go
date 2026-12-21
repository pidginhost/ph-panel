package control

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExactTrafficEnvelope(t *testing.T) {
	m := map[string]string{"bandwidth_month": "2026-01", "bandwidth_used_bytes": "100", "bandwidth_previous_bytes": "19", "bandwidth_sites": `{"demo.example":91}`}
	r, ok := parseTraffic(m)
	require.True(t, ok)
	require.Equal(t, int64(100), r.Bytes)
	require.Equal(t, int64(19), r.PreviousBytes)
	for k, v := range map[string]string{"bandwidth_month": "2026-13", "bandwidth_used_bytes": "-1", "bandwidth_previous_bytes": "-2", "bandwidth_sites": `{"demo.example":101}`} {
		old := m[k]
		m[k] = v
		_, ok = parseTraffic(m)
		require.False(t, ok, k)
		m[k] = old
	}
}
