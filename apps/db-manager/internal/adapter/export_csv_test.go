package adapter

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A small table fits the CSV buffer, so the write fails only at the last flush.
func TestExportCSVReportsAFailedFlush(t *testing.T) {
	db := sql.OpenDB(&databaseTrackingDriver{})
	t.Cleanup(func() { _ = db.Close() })
	require.ErrorContains(t, exportCSV(t.Context(), db, "SELECT 1", brokenWriter{}), "disk full")
}
