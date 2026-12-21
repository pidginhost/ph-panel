package control

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestLegacyTrafficOverflowCannotResetUsage(t *testing.T) {
	node, account := uuid.New(), uuid.New()
	writer := &placedUsageWriter{homes: placement{account.String(): node}}
	s := quietService().WithUsageWriter(writer)
	md := map[string]string{"tenant_id": account.String(), "bandwidth_used_mb": "18446744073709551616"}
	require.NoError(t, s.applyTenantUsage(t.Context(), node, md))
	require.Empty(t, writer.writes, "2^64 must not reach enforcement as zero MiB")
	md["bandwidth_used_mb"] = "0"
	md["bandwidth_used_bytes"] = "invalid"
	require.NoError(t, s.applyTenantUsage(t.Context(), node, md))
	require.Empty(t, writer.writes, "invalid exact snapshot must not fall back to legacy usage")
	delete(md, "bandwidth_used_bytes")
	require.NoError(t, s.applyTenantUsage(t.Context(), node, md))
	require.Len(t, writer.writes, 1, "a genuine legacy reset must still reach enforcement")
	n, err := parseInt64("9223372036854775807")
	require.NoError(t, err)
	require.Equal(t, int64(math.MaxInt64), n)
}

func TestTrafficSiteCounterBounds(t *testing.T) {
	md := map[string]string{"bandwidth_month": "2026-12", "bandwidth_used_bytes": "9223372036854775807", "bandwidth_previous_bytes": "0"}
	for sites, want := range map[string]bool{
		`{"a.example":9223372036854775806,"b.example":1}`: true,
		`{"a.example":9223372036854775807,"b.example":1}`: false,
		`{"a.example":null}`:                              false,
		`{"a.example":0}`:                                 true,
	} {
		md["bandwidth_sites"] = sites
		_, ok := parseTraffic(md)
		require.Equal(t, want, ok, sites)
	}
}

func TestTrafficSiteCountLimit(t *testing.T) {
	sites := map[string]int64{"large.example": math.MaxInt64 - 63}
	for i := range 63 {
		sites[fmt.Sprintf("site%d.example", i)] = 1
	}
	md := map[string]string{"bandwidth_month": "2027-01", "bandwidth_used_bytes": "9223372036854775807", "bandwidth_previous_bytes": "0"}
	parse := func() (map[string]int64, bool) {
		t.Helper()
		raw, err := json.Marshal(sites)
		require.NoError(t, err)
		md["bandwidth_sites"] = string(raw)
		snapshot, ok := parseTraffic(md)
		return snapshot.Sites, ok
	}
	got, ok := parse()
	require.True(t, ok)
	require.Equal(t, sites, got)
	sites["extra.example"] = 0
	_, ok = parse()
	require.False(t, ok)
}
