package adapter

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A result is held whole in memory and sent back as JSON by a process every
// tenant shares, so one query must not be able to return without bound. The
// row cap matches the agent's own SQL result cap.
const (
	maxResultRows  = 10000
	maxResultBytes = 32 << 20
)

// ErrResultTooLarge is a query result over maxResultRows or maxResultBytes.
var ErrResultTooLarge = fmt.Errorf("query result is larger than %d rows or %d MiB; narrow it with WHERE or LIMIT",
	maxResultRows, maxResultBytes>>20)

// baseAdapter provides shared functionality for SQL-based database adapters.
type baseAdapter struct {
	db *sql.DB
}

// scanQueryRows reads all rows from a *sql.Rows and returns column metadata
// and row data as a slice of maps. Values are converted to JSON-friendly types.
func scanQueryRows(rows *sql.Rows) ([]ColumnMeta, []map[string]any, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, fmt.Errorf("column types: %w", err)
	}

	columns := make([]ColumnMeta, len(colTypes))
	keySizes := make([]int, len(colTypes))
	size := 4 // The columns and rows arrays each need brackets.
	for i, ct := range colTypes {
		columns[i] = ColumnMeta{
			Name:     ct.Name(),
			DataType: ct.DatabaseTypeName(),
		}
		keySizes[i] = jsonStringSize(columns[i].Name)
		size += len(`{"name":,"data_type":}`) + keySizes[i] + jsonStringSize(columns[i].DataType)
		if i > 0 {
			size++
		}
		if size > maxResultBytes {
			return nil, nil, ErrResultTooLarge
		}
	}

	var result []map[string]any
	scanDest := make([]any, len(columns))
	scanPtrs := make([]any, len(columns))
	for i := range scanDest {
		scanPtrs[i] = &scanDest[i]
	}

	for rows.Next() {
		if len(result) == maxResultRows {
			return columns, nil, ErrResultTooLarge
		}
		if err := rows.Scan(scanPtrs...); err != nil {
			return columns, result, fmt.Errorf("scan row: %w", err)
		}
		size += 2
		if len(result) > 0 {
			size++
		}
		row := make(map[string]any, len(columns))
		for i, col := range columns {
			// Reject large driver buffers before normalization makes a copy.
			switch v := scanDest[i].(type) {
			case []byte:
				if len(v) > maxResultBytes-size {
					return columns, nil, ErrResultTooLarge
				}
			case string:
				if len(v) > maxResultBytes-size {
					return columns, nil, ErrResultTooLarge
				}
			}
			v := normalizeValue(scanDest[i])
			valueSize, err := jsonValueSize(v)
			if err != nil {
				return columns, nil, fmt.Errorf("encode query value: %w", err)
			}
			size += keySizes[i] + 1 + valueSize
			if i > 0 {
				size++
			}
			if size > maxResultBytes {
				return columns, nil, ErrResultTooLarge
			}
			row[col.Name] = v
		}
		result = append(result, row)
	}

	if err := rows.Err(); err != nil {
		return columns, result, fmt.Errorf("rows iteration: %w", err)
	}

	return columns, result, nil
}

func jsonValueSize(v any) (int, error) {
	if s, ok := v.(string); ok {
		return jsonStringSize(s), nil
	}
	encoded, err := json.Marshal(v)
	return len(encoded), err
}

// Count string escapes without allocating a potentially oversized JSON value.
func jsonStringSize(s string) int {
	size := 2
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
			case '\\', '"', '\b', '\f', '\n', '\r', '\t':
				size += 2
			case '<', '>', '&':
				size += 6
			default:
				if c < 0x20 {
					size += 6
				} else {
					size++
				}
			}
			i++
		} else {
			r, width := utf8.DecodeRuneInString(s[i:])
			switch {
			case r == utf8.RuneError && width == 1:
				// encoding/json writes U+FFFD for each invalid byte, unescaped.
				size += utf8.RuneLen(utf8.RuneError)
			case r == '\u2028' || r == '\u2029':
				size += 6
			default:
				size += width
			}
			i += width
		}
		if size > maxResultBytes {
			return maxResultBytes + 1
		}
	}
	return size
}

// normalizeValue converts database driver values to JSON-serializable types.
func normalizeValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case []byte:
		// Try to interpret as string if valid UTF-8
		s := string(val)
		return s
	case time.Time:
		return val.Format(time.RFC3339)
	case int64:
		// The browser holds JSON numbers as doubles. Past 2^53 a key would come
		// back as its neighbour, and an edit would change another row.
		if val > 1<<53 || val < -1<<53 {
			return strconv.FormatInt(val, 10)
		}
		return val
	case float64:
		return val
	case bool:
		return val
	case string:
		return val
	default:
		return fmt.Sprintf("%v", val)
	}
}

// buildWhereFromPK constructs a WHERE clause and parameter list from primary key values.
func buildWhereFromPK(pk map[string]any, quoteIdent func(string) string) (string, []any) {
	clauses := make([]string, 0, len(pk))
	params := make([]any, 0, len(pk))
	for col, val := range pk {
		clauses = append(clauses, quoteIdent(col)+" = ?")
		params = append(params, val)
	}
	return strings.Join(clauses, " AND "), params
}

// exportCSV writes query results as CSV to the writer.
func exportCSV(ctx context.Context, db *sql.DB, query string, w io.Writer) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	cols, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("columns: %w", err)
	}

	cw := csv.NewWriter(w)

	if err := cw.Write(cols); err != nil {
		return fmt.Errorf("write header: %w", err)
	}

	scanDest := make([]any, len(cols))
	scanPtrs := make([]any, len(cols))
	for i := range scanDest {
		scanPtrs[i] = &scanDest[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		record := make([]string, len(cols))
		for i, v := range scanDest {
			if v == nil {
				record[i] = "NULL"
			} else {
				record[i] = fmt.Sprintf("%v", normalizeValue(v))
			}
		}
		if err := cw.Write(record); err != nil {
			return fmt.Errorf("write row: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

// exportInsertStatements writes table data as INSERT statements. literal turns
// one non-NULL driver value of the named column type into SQL the same engine
// reads back unchanged.
func exportInsertStatements(ctx context.Context, db *sql.DB, query, tableName string, quoteIdent func(string) string, literal func(v any, dbType string) string, w io.Writer) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	cols, err := rows.ColumnTypes()
	if err != nil {
		return fmt.Errorf("columns: %w", err)
	}

	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteIdent(c.Name())
	}
	colList := strings.Join(quotedCols, ", ")

	scanDest := make([]any, len(cols))
	scanPtrs := make([]any, len(cols))
	for i := range scanDest {
		scanPtrs[i] = &scanDest[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			return fmt.Errorf("scan: %w", err)
		}

		vals := make([]string, len(cols))
		for i, v := range scanDest {
			if v == nil {
				vals[i] = "NULL"
			} else {
				vals[i] = literal(v, cols[i].DatabaseTypeName())
			}
		}

		stmt := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s);\n",
			quoteIdent(tableName), colList, strings.Join(vals, ", "))
		if _, err := io.WriteString(w, stmt); err != nil {
			return fmt.Errorf("write: %w", err)
		}
	}
	return rows.Err()
}

// quoteStringValue writes a value as a standard SQL literal, in which only the
// single quote is special.
func quoteStringValue(v any) string {
	switch val := v.(type) {
	case int64:
		return fmt.Sprintf("%d", val)
	case float64:
		return fmt.Sprintf("%g", val)
	case bool:
		if val {
			return "true"
		}
		return "false"
	default:
		return "'" + strings.ReplaceAll(fmt.Sprintf("%v", val), "'", "''") + "'"
	}
}

// isSelectQuery returns true if the SQL looks like a SELECT/SHOW/DESCRIBE/EXPLAIN statement.
func isSelectQuery(sql string) bool {
	trimmed := strings.TrimSpace(strings.ToUpper(sql))
	return strings.HasPrefix(trimmed, "SELECT") ||
		strings.HasPrefix(trimmed, "SHOW") ||
		strings.HasPrefix(trimmed, "DESCRIBE") ||
		strings.HasPrefix(trimmed, "DESC ") ||
		strings.HasPrefix(trimmed, "EXPLAIN") ||
		strings.HasPrefix(trimmed, "PRAGMA") ||
		strings.HasPrefix(trimmed, "WITH")
}

// validSortDir validates and normalizes a sort direction.
func validSortDir(dir string) string {
	switch strings.ToUpper(dir) {
	case "DESC":
		return "DESC"
	default:
		return "ASC"
	}
}

// validFilterOp validates a filter operator.
func validFilterOp(op string) bool {
	switch strings.ToUpper(op) {
	case "=", "!=", "<>", "LIKE", ">", "<", ">=", "<=", "IS NULL", "IS NOT NULL":
		return true
	}
	return false
}

func clampSlowQueryLimit(limit int) int {
	if limit <= 0 {
		return 20
	}
	if limit > 100 {
		return 100
	}
	return limit
}
