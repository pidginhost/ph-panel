package adapter

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanQueryRowsCapsResults(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	scan := func(query string, args ...any) ([]map[string]any, error) {
		t.Helper()
		rows, err := db.Query(query, args...)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer rows.Close() //nolint:errcheck
		_, result, err := scanQueryRows(rows)
		return result, err
	}
	const countTo = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT i FROM n`

	result, err := scan(countTo, maxResultRows)
	if err != nil || len(result) != maxResultRows {
		t.Fatalf("%d rows: got %d rows, err %v", maxResultRows, len(result), err)
	}
	if _, err := scan(countTo, maxResultRows+1); !errors.Is(err, ErrResultTooLarge) {
		t.Fatalf("%d rows: err %v, want ErrResultTooLarge", maxResultRows+1, err)
	}
	if _, err := scan(`SELECT zeroblob(?)`, maxResultBytes+1); !errors.Is(err, ErrResultTooLarge) {
		t.Fatalf("value over %d bytes: err %v, want ErrResultTooLarge", maxResultBytes, err)
	}
}

func TestScanQueryRowsCountsEncodedBytes(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	scan := func(query string, args ...any) ([]ColumnMeta, []map[string]any, error) {
		t.Helper()
		rows, err := db.Query(query, args...)
		require.NoError(t, err)
		defer rows.Close() //nolint:errcheck
		return scanQueryRows(rows)
	}

	t.Run("escaped values", func(t *testing.T) {
		_, result, err := scan(`SELECT zeroblob(?) AS value`, maxResultBytes/6)
		assert.ErrorIs(t, err, ErrResultTooLarge)
		assert.Nil(t, result)
	})
	t.Run("repeated column names", func(t *testing.T) {
		// #nosec G202 -- the alias contains only a fixed test character; the row count is bound
		query := `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT i AS "` + strings.Repeat("x", 4096) + `" FROM n`
		_, result, err := scan(query, maxResultRows)
		assert.ErrorIs(t, err, ErrResultTooLarge)
		assert.Nil(t, result)
	})
	t.Run("byte boundary", func(t *testing.T) {
		columns, result, err := scan(`SELECT ? AS value`, "")
		require.NoError(t, err)
		columnJSON, err := json.Marshal(columns)
		require.NoError(t, err)
		rowJSON, err := json.Marshal(result)
		require.NoError(t, err)
		value := strings.Repeat("x", maxResultBytes-len(columnJSON)-len(rowJSON))
		_, result, err = scan(`SELECT ? AS value`, value)
		require.NoError(t, err)
		require.Len(t, result, 1)
		assert.True(t, value == result[0]["value"], "query value differs")
		_, result, err = scan(`SELECT ? AS value`, value+"x")
		assert.ErrorIs(t, err, ErrResultTooLarge)
		assert.Nil(t, result)
	})
}

func TestJSONValueSizeMatchesEncoding(t *testing.T) {
	for _, value := range []any{
		nil, true, false, int64(-9223372036854775808), 1.23456789e-10,
		"", "plain", "\"\\\b\f\n\r\t\x00\x01<>&", "\xff\xfe", "\u2028\u2029\u00e9\U0001f600",
	} {
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		size, err := jsonValueSize(value)
		require.NoError(t, err)
		assert.Equal(t, len(encoded), size, "%q", encoded)
	}
}
