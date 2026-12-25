package adapter

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAgentAdapterSQLRecorder(t *testing.T) (*AgentAdapter, *[]string, func()) {
	t.Helper()
	return newAgentAdapterSQLResponder(t, func(_ string) runResp {
		return runResp{AffectedRows: 1}
	})
}

func newAgentAdapterSQLResponder(t *testing.T, respond func(sql string) runResp) (*AgentAdapter, *[]string, func()) {
	t.Helper()
	var seen []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/account/agent-databases/list" {
			_, err := io.WriteString(w, `{"data":[{"name":"app_db","engine":"mariadb"}]}`)
			require.NoError(t, err)
			return
		}
		require.Equal(t, "/api/account/agent-databases/execute", r.URL.Path)
		require.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		var req struct {
			Database string `json:"database"`
			SQL      string `json:"sql"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Equal(t, "app_db", req.Database)
		seen = append(seen, req.SQL)
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]runResp{"data": respond(req.SQL)}))
	})
	adapter, err := NewAgentAdapter("http://agent-db.test", "test-token", "app_db")
	require.NoError(t, err)
	adapter.httpc = agentAdapterTestClient(handler)
	return adapter, &seen, func() {}
}

func TestAgentAdapterInsertRowUsesExecuteSQLWithEscapedValues(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.InsertRow(context.Background(), "app_db", "users", map[string]any{
		"name":       "O'Reilly",
		"age":        42,
		"active":     true,
		"deleted_at": nil,
	})
	require.NoError(t, err)
	require.Len(t, *seen, 1)
	assert.Equal(t,
		"INSERT INTO `users` (`active`, `age`, `deleted_at`, `name`) VALUES (TRUE, 42, NULL, 'O''Reilly')",
		(*seen)[0],
	)
}

func TestAgentAdapterUpdateRowUsesPrimaryKeyPredicate(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.UpdateRow(context.Background(), "app_db", "users",
		map[string]any{"id": 7},
		map[string]any{"name": "Ada", "enabled": false},
	)
	require.NoError(t, err)
	require.Len(t, *seen, 1)
	assert.Equal(t,
		"UPDATE `users` SET `enabled` = FALSE, `name` = 'Ada' WHERE `id` = 7",
		(*seen)[0],
	)
}

func TestAgentAdapterDeleteRowsBuildsGuardedPredicate(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.DeleteRows(context.Background(), "app_db", "users", []map[string]any{
		{"id": 1},
		{"id": 2},
	})
	require.NoError(t, err)
	require.Len(t, *seen, 1)
	assert.Equal(t,
		"DELETE FROM `users` WHERE (`id` = 1) OR (`id` = 2)",
		(*seen)[0],
	)
}

func TestAgentAdapterTypedMutationsRejectUnsafeInput(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.InsertRow(context.Background(), "app_db", "users; DROP TABLE users", map[string]any{"name": "x"})
	require.Error(t, err)

	err = a.UpdateRow(context.Background(), "app_db", "users", nil, map[string]any{"name": "x"})
	require.Error(t, err)

	err = a.DeleteRows(context.Background(), "app_db", "users", []map[string]any{{}})
	require.Error(t, err)
}

func TestAgentAdapterListIndexesUsesInformationSchema(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLResponder(t, func(sql string) runResp {
		assert.Contains(t, sql, "INFORMATION_SCHEMA.STATISTICS")
		return runResp{
			Columns: []string{"INDEX_NAME", "COLUMN_NAME", "NON_UNIQUE", "INDEX_TYPE"},
			Rows: [][]any{
				{"PRIMARY", "id", float64(0), "BTREE"},
				{"idx_email", "email", float64(1), "BTREE"},
				{"idx_name", "first_name", float64(0), "BTREE"},
				{"idx_name", "last_name", float64(0), "BTREE"},
			},
		}
	})
	t.Cleanup(cleanup)

	indexes, err := a.ListIndexes(context.Background(), "app_db", "users")
	require.NoError(t, err)

	require.Len(t, *seen, 1)
	assert.Equal(t, []IndexInfo{
		{Name: "PRIMARY", Columns: []string{"id"}, IsUnique: true, Type: "BTREE"},
		{Name: "idx_email", Columns: []string{"email"}, IsUnique: false, Type: "BTREE"},
		{Name: "idx_name", Columns: []string{"first_name", "last_name"}, IsUnique: true, Type: "BTREE"},
	}, indexes)
}

func TestAgentAdapterListTablesUsesNativeEndpoint(t *testing.T) {
	a, seen, cleanup := newAgentAdapterNativeResponder(t, func(path string, body map[string]any) any {
		require.Equal(t, "/api/account/agent-databases/tables", path)
		require.Equal(t, "app_db", body["database"])
		return map[string]any{"tables": []map[string]any{{
			"name": "users", "row_count": float64(12), "data_size": float64(4096), "comment": "Customer logins", "engine": "InnoDB",
		}}}
	})
	t.Cleanup(cleanup)

	tables, err := a.ListTables(context.Background(), "app_db")
	require.NoError(t, err)

	assert.Equal(t, []string{"/api/account/agent-databases/tables"}, *seen)
	assert.Equal(t, []TableInfo{{Name: "users", RowCount: 12, DataSize: 4096, Comment: "Customer logins", Engine: "InnoDB"}}, tables)
}

func TestAgentAdapterListColumnsUsesNativeEndpoint(t *testing.T) {
	a, seen, cleanup := newAgentAdapterNativeResponder(t, func(path string, body map[string]any) any {
		require.Equal(t, "/api/account/agent-databases/columns", path)
		require.Equal(t, "app_db", body["database"])
		require.Equal(t, "users", body["table"])
		return map[string]any{"columns": []map[string]any{{
			"name": "id", "data_type": "bigint", "nullable": false, "is_primary_key": true, "is_auto_increment": true, "ordinal_position": float64(1),
		}}}
	})
	t.Cleanup(cleanup)

	columns, err := a.ListColumns(context.Background(), "app_db", "users")
	require.NoError(t, err)

	assert.Equal(t, []string{"/api/account/agent-databases/columns"}, *seen)
	assert.Equal(t, []ColumnInfo{{Name: "id", DataType: "bigint", Nullable: false, IsPrimaryKey: true, IsAutoIncrement: true, OrdinalPosition: 1}}, columns)
}

func TestAgentAdapterGetTableDataUsesNativeEndpoint(t *testing.T) {
	a, seen, cleanup := newAgentAdapterNativeResponder(t, func(path string, body map[string]any) any {
		require.Equal(t, "/api/account/agent-databases/table-data", path)
		require.Equal(t, "app_db", body["database"])
		require.Equal(t, "users", body["table"])
		require.Equal(t, float64(10), body["offset"])
		return map[string]any{
			"columns":             []string{"id", "name"},
			"rows":                [][]any{{"1", "Ada"}},
			"total_rows":          float64(1),
			"primary_key_columns": []string{"id"},
		}
	})
	t.Cleanup(cleanup)

	result, err := a.GetTableData(context.Background(), "app_db", "users", TableDataOptions{Offset: 10, Limit: 1, SortBy: "name", SortDir: "desc"})
	require.NoError(t, err)

	assert.Equal(t, []string{"/api/account/agent-databases/table-data"}, *seen)
	assert.Equal(t, int64(1), result.TotalRows)
	assert.Equal(t, []string{"id"}, result.PrimaryKeyColumns)
	require.Len(t, result.Rows, 1)
	assert.Equal(t, "Ada", result.Rows[0]["name"])
}

func TestAgentAdapterListSlowQueriesUsesNativeEndpoint(t *testing.T) {
	a, seen, cleanup := newAgentAdapterNativeResponder(t, func(path string, body map[string]any) any {
		require.Equal(t, "/api/account/agent-databases/slow-queries", path)
		require.Equal(t, "app_db", body["database"])
		require.Equal(t, float64(5), body["limit"])
		return map[string]any{"slow_queries": []map[string]any{{
			"digest":        "abc123",
			"sample":        "SELECT * FROM users WHERE id = ?",
			"count":         float64(7),
			"total_time_ms": float64(245.5),
			"avg_time_ms":   float64(35.071),
			"max_time_ms":   float64(90.25),
			"rows_examined": float64(700),
			"rows_sent":     float64(7),
			"first_seen":    "2026-05-10 12:00:00",
			"last_seen":     "2026-05-10 12:15:00",
		}}}
	})
	t.Cleanup(cleanup)

	queries, err := a.ListSlowQueries(context.Background(), "app_db", 5)
	require.NoError(t, err)

	assert.Equal(t, []string{"/api/account/agent-databases/slow-queries"}, *seen)
	require.Len(t, queries, 1)
	assert.Equal(t, SlowQueryInfo{
		Digest:       "abc123",
		Sample:       "SELECT * FROM users WHERE id = ?",
		Count:        7,
		TotalTimeMS:  245.5,
		AvgTimeMS:    35.071,
		MaxTimeMS:    90.25,
		RowsExamined: 700,
		RowsSent:     7,
		FirstSeen:    "2026-05-10 12:00:00",
		LastSeen:     "2026-05-10 12:15:00",
	}, queries[0])
}

func TestAgentAdapterCreateAndDropIndexUseGuardedSQL(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.CreateIndex(context.Background(), "app_db", "users", IndexDefinition{
		Name:     "idx_email",
		Columns:  []string{"email", "created_at"},
		IsUnique: true,
		Type:     "BTREE",
	})
	require.NoError(t, err)
	err = a.DropIndex(context.Background(), "app_db", "users", "idx_email")
	require.NoError(t, err)

	assert.Equal(t, []string{
		"CREATE UNIQUE INDEX `idx_email` ON `users` (`email`, `created_at`) USING BTREE",
		"DROP INDEX `idx_email` ON `users`",
	}, *seen)

	err = a.CreateIndex(context.Background(), "app_db", "users", IndexDefinition{Name: "bad;idx", Columns: []string{"email"}})
	require.Error(t, err)
}

func newAgentAdapterNativeResponder(t *testing.T, respond func(path string, body map[string]any) any) (*AgentAdapter, *[]string, func()) {
	t.Helper()
	var seen []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		seen = append(seen, r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": respond(r.URL.Path, body)}))
	})
	adapter, err := NewAgentAdapter("http://agent-db.test", "test-token", "app_db")
	require.NoError(t, err)
	adapter.httpc = agentAdapterTestClient(handler)
	return adapter, &seen, func() {}
}

func TestAgentAdapterExportTableCSVUsesQueryResult(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLResponder(t, func(sql string) runResp {
		assert.Equal(t, "SELECT * FROM `users`", sql)
		return runResp{
			Columns: []string{"id", "name"},
			Rows: [][]any{
				{float64(1), "Ada"},
				{float64(2), "O'Reilly"},
			},
		}
	})
	t.Cleanup(cleanup)

	var buf bytes.Buffer
	err := a.ExportTableCSV(context.Background(), "app_db", "users", &buf)
	require.NoError(t, err)

	records, err := csv.NewReader(strings.NewReader(buf.String())).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, [][]string{
		{"id", "name"},
		{"1", "Ada"},
		{"2", "O'Reilly"},
	}, records)
}

func TestAgentAdapterExportTableSQLUsesEscapedInsertStatements(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLResponder(t, func(sql string) runResp {
		assert.Equal(t, "SELECT * FROM `users`", sql)
		return runResp{
			Columns: []string{"id", "name", "deleted_at"},
			Rows: [][]any{
				{float64(1), "Ada", nil},
				{float64(2), "O'Reilly", "2026-05-10"},
			},
		}
	})
	t.Cleanup(cleanup)

	var buf bytes.Buffer
	err := a.ExportTableSQL(context.Background(), "app_db", "users", &buf)
	require.NoError(t, err)

	assert.Equal(t, strings.Join([]string{
		"INSERT INTO `users` (`id`, `name`, `deleted_at`) VALUES (1, 'Ada', NULL);",
		"INSERT INTO `users` (`id`, `name`, `deleted_at`) VALUES (2, 'O''Reilly', '2026-05-10');",
		"",
	}, "\n"), buf.String())
}

func TestAgentAdapterCreateTableUsesGuardedDDL(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)
	length := int64(255)

	err := a.CreateTable(context.Background(), "app_db", TableDefinition{
		Name: "users",
		Columns: []ColumnDef{
			{Name: "id", DataType: "BIGINT", Nullable: false, AutoIncrement: true},
			{Name: "email", DataType: "VARCHAR", Length: &length, Nullable: false},
		},
		PrimaryKey: []string{"id"},
		Indexes: []IndexDefinition{
			{Name: "idx_email", Columns: []string{"email"}, IsUnique: true},
		},
		Engine:  "InnoDB",
		Charset: "utf8mb4",
		Comment: "Customer logins",
	})
	require.NoError(t, err)

	assert.Equal(t, strings.Join([]string{
		"CREATE TABLE `users` (",
		"  `id` BIGINT NOT NULL AUTO_INCREMENT,",
		"  `email` VARCHAR(255) NOT NULL,",
		"  PRIMARY KEY (`id`),",
		"  UNIQUE KEY `idx_email` (`email`)",
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='Customer logins'",
	}, "\n"), (*seen)[0])
}

func TestAgentAdapterAlterAndDropTableUseGuardedDDL(t *testing.T) {
	a, seen, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.AlterTable(context.Background(), "app_db", "users", []AlterChange{
		{Type: "add_column", Column: &ColumnDef{Name: "nickname", DataType: "VARCHAR(64)", Nullable: true, DefaultValue: ptrString("guest")}},
		{Type: "drop_index", OldName: "idx_old"},
	})
	require.NoError(t, err)
	err = a.DropTable(context.Background(), "app_db", "users")
	require.NoError(t, err)

	assert.Equal(t, []string{
		"ALTER TABLE `users` ADD COLUMN `nickname` VARCHAR(64) DEFAULT 'guest'",
		"ALTER TABLE `users` DROP INDEX `idx_old`",
		"DROP TABLE `users`",
	}, *seen)
}

func TestAgentAdapterTableDDLRejectsUnsafeDefinitions(t *testing.T) {
	a, _, cleanup := newAgentAdapterSQLRecorder(t)
	t.Cleanup(cleanup)

	err := a.CreateTable(context.Background(), "app_db", TableDefinition{
		Name:    "users",
		Columns: []ColumnDef{{Name: "payload", DataType: "TEXT; DROP TABLE users", Nullable: true}},
	})
	require.Error(t, err)

	err = a.AlterTable(context.Background(), "app_db", "users", []AlterChange{{Type: "drop_column", OldName: "name; DROP"}})
	require.Error(t, err)
}

func ptrString(s string) *string {
	return &s
}

type agentAdapterRoundTripFunc func(*http.Request) (*http.Response, error)

func (f agentAdapterRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func agentAdapterTestClient(handler http.Handler) *http.Client {
	return &http.Client{
		Transport: agentAdapterRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			resp := rec.Result()
			if resp.Body == nil {
				resp.Body = io.NopCloser(strings.NewReader(""))
			}
			return resp, nil
		}),
	}
}
