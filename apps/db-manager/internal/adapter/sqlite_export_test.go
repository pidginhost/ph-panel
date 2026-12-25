package adapter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteExportPreservesEmbeddedNULInText(t *testing.T) {
	a, err := NewSQLiteAdapter(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Close()) })
	ctx := t.Context()
	_, err = a.db.ExecContext(ctx, "CREATE TABLE samples (value TEXT)")
	require.NoError(t, err)
	const want = "before\x00after;'"
	_, err = a.db.ExecContext(ctx, "INSERT INTO samples VALUES (?)", want)
	require.NoError(t, err)
	var dump strings.Builder
	require.NoError(t, a.ExportTableSQL(ctx, "main", "samples", &dump))
	_, err = a.db.ExecContext(ctx, "DELETE FROM samples")
	require.NoError(t, err)
	_, err = a.db.ExecContext(ctx, dump.String())
	require.NoError(t, err)
	var kind, value string
	require.NoError(t, a.db.QueryRowContext(ctx, "SELECT typeof(value), value FROM samples").Scan(&kind, &value))
	require.Equal(t, "text", kind)
	require.Equal(t, want, value)
}
