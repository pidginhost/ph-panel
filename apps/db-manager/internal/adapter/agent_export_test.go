package adapter

import (
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentPostgresExportsDelimitedText(t *testing.T) {
	const value = "one\ttwo\n\"three\" and it's four"
	columns := []string{"note", "empty", "missing"}
	a, _, cleanup := newAgentAdapterSQLResponder(t, func(sql string) runResp {
		if sql == `SELECT * FROM "Orders" LIMIT 0` {
			return runResp{Columns: columns}
		}
		require.Contains(t, sql, `translate(encode(convert_to("note"::text, 'UTF8'), 'base64'), chr(10), '')`)
		require.Contains(t, sql, `FROM "Orders"`)
		return runResp{Columns: columns, Rows: [][]any{{"x" + base64.StdEncoding.EncodeToString([]byte(value)), "x", "n"}}}
	})
	t.Cleanup(cleanup)
	a.dialects["app_db"] = sqlDialect{postgres: true}
	var out strings.Builder
	require.NoError(t, a.ExportTableCSV(t.Context(), "app_db", "Orders", &out))
	records, err := csv.NewReader(strings.NewReader(out.String())).ReadAll()
	require.NoError(t, err)
	require.Equal(t, [][]string{columns, {value, "", ""}}, records)
	out.Reset()
	require.NoError(t, a.ExportTableSQL(t.Context(), "app_db", "Orders", &out))
	require.Equal(t, "INSERT INTO \"Orders\" (\"note\", \"empty\", \"missing\") VALUES ('one\ttwo\n\"three\" and it''s four', '', NULL);\n", out.String())
}

func TestAgentRejectsMalformedExports(t *testing.T) {
	for _, postgres := range []bool{false, true} {
		for _, row := range [][]any{{"x"}, {"x", "x", "x"}, {"x", "bad"}} {
			if !postgres && len(row) == 2 {
				continue
			}
			a, _, cleanup := newAgentAdapterSQLResponder(t, func(sql string) runResp {
				return runResp{Columns: []string{"a", "b"}, Rows: [][]any{row}}
			})
			t.Cleanup(cleanup)
			a.dialects["app_db"] = sqlDialect{postgres: postgres}
			var out strings.Builder
			require.Error(t, a.ExportTableCSV(t.Context(), "app_db", "orders", &out))
			require.Error(t, a.ExportTableSQL(t.Context(), "app_db", "orders", &out))
			require.Empty(t, out.String())
		}
	}
}

func TestAgentPostgresLegacyColumns(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)
	a.dialects["app_db"] = sqlDialect{postgres: true}
	a.httpc = agentAdapterTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/columns") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct{ SQL string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Contains(t, req.SQL, "information_schema.columns")
		require.Contains(t, req.SQL, "table_name = 'Orders'")
		require.NotContains(t, req.SQL, "COLUMN_KEY")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]runResp{"data": {Rows: [][]any{{"id", "integer", "NO", "", "PRI", "auto_increment", "0", "1"}}}}))
	}))
	cols, err := a.ListColumns(t.Context(), "app_db", "Orders")
	require.NoError(t, err)
	require.Equal(t, []ColumnInfo{{Name: "id", DataType: "integer", IsPrimaryKey: true, IsAutoIncrement: true, OrdinalPosition: 1}}, cols)
}

func TestAgentMutationsNeverChangeIdentifierSpelling(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)
	a.dialects["app_db"] = sqlDialect{postgres: true}
	for _, table := range []string{"orders'", "orders ", "ord`ers", "ord\\ers"} {
		require.Error(t, a.DropTable(t.Context(), "app_db", table))
	}
	require.Empty(t, *seen)
}

func TestAgentLegacyTableReadKeepsQuotedNames(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)
	a.dialects["app_db"] = sqlDialect{postgres: true}
	a.httpc = agentAdapterTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/table-data") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct{ SQL string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		if strings.HasPrefix(req.SQL, "SELECT COUNT") {
			require.Equal(t, `SELECT COUNT(*) FROM "order-items"`, req.SQL)
		} else {
			require.Equal(t, `SELECT * FROM "order-items" ORDER BY "item ""name""" ASC LIMIT 100 OFFSET 0`, req.SQL)
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]runResp{"data": {Columns: []string{"id"}, Rows: [][]any{{"1"}}}}))
	}))
	data, err := a.GetTableData(t.Context(), "app_db", "order-items", TableDataOptions{SortBy: `item "name"`})
	require.NoError(t, err)
	require.Equal(t, int64(1), data.TotalRows)
}

func TestAgentTableRejectsIncompleteKeys(t *testing.T) {
	for _, columns := range [][]string{{"org", "id"}, {"org"}} {
		a, _, cleanup := newAgentAdapterNativeResponder(t, func(string, map[string]any) any {
			return map[string]any{
				"columns": columns, "rows": [][]any{{"1"}}, "primary_key_columns": []string{"org", "id"},
			}
		})
		t.Cleanup(cleanup)
		_, err := a.GetTableData(t.Context(), "app_db", "users", TableDataOptions{})
		require.Error(t, err)
	}
}
