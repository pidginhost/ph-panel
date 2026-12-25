package control

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFloat64AcceptsPlainDecimalsOnly(t *testing.T) {
	for in, want := range map[string]float64{"0.0": 0, "12.34": 12.34, "100.00": 100, "3200": 3200} {
		got, err := parseFloat64(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "NaN", "Inf", "-1", "+1", "1e3", "0x1p4", " 1", "1.", ".5", "1_0"} {
		_, err := parseFloat64(in)
		assert.Error(t, err, in)
	}
}

// Fleet totals add the stored sizes up, so one absurd value would overflow
// the sum for everyone.
func TestTenantUsageRefusesAbsurdSizes(t *testing.T) {
	node, account := uuid.New(), uuid.New()
	for _, field := range []string{"disk_used_mb", "bandwidth_used_mb", "redis_used_mb", "memory_used_mb", "memory_limit_mb"} {
		writer := &placedUsageWriter{homes: placement{account.String(): node}}
		svc := quietService().WithUsageWriter(writer)
		md := map[string]string{"tenant_id": account.String(), field: "9223372036854775807"}
		require.NoError(t, svc.applyTenantUsage(t.Context(), node, md))
		assert.Empty(t, writer.writes, field)
		md[field] = "1048576"
		require.NoError(t, svc.applyTenantUsage(t.Context(), node, md))
		assert.Len(t, writer.writes, 1, field)
	}
}
