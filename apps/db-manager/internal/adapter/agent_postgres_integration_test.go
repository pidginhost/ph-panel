package adapter

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/testutil"
)

// newPostgresAgent answers as a panel whose agent runs every statement on a
// real PostgreSQL server and reads the result the way the agent reads psql's
// tab-separated output.
func newPostgresAgent(t *testing.T) (*AgentAdapter, *pgx.Conn, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}
	env := loadTestEnv()
	connect := func(database string) (*pgx.Conn, error) {
		cfg, err := pgx.ParseConfig(fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=disable",
			env.pgHost, env.pgPort, env.pgUser, env.pgPass, database))
		require.NoError(t, err)
		return pgx.ConnectConfig(context.Background(), cfg)
	}
	admin, err := connect("postgres")
	testutil.RequireService(t, "PostgreSQL", err)
	database := uniqueDB(t)
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+database)
	require.NoError(t, err)
	conn, err := connect(database)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = conn.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP DATABASE "+database)
		_ = admin.Close(ctx)
	})

	a, err := NewAgentAdapter("http://agent-db.test", "token", "")
	require.NoError(t, err)
	a.httpc = agentAdapterTestClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/account/agent-databases/list":
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": []listItem{{Name: database, Engine: "postgresql"}}}))
			return
		case "/api/account/agent-databases/execute":
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct{ Database, SQL string }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		assert.Equal(t, database, req.Database)
		results := conn.PgConn().Exec(r.Context(), req.SQL)
		var out strings.Builder
		for results.NextResult() {
			out.Reset()
			result := results.ResultReader()
			// psql prints the header even for an empty table. pgx ReadAll
			// only copies field descriptions when there is a first row.
			fields := result.FieldDescriptions()
			if len(fields) > 0 {
				line := make([]string, len(fields))
				for i, f := range fields {
					line[i] = f.Name
				}
				out.WriteString(strings.Join(line, "\t") + "\n")
			}
			for result.NextRow() {
				out.WriteString(string(bytes.Join(result.Values(), []byte("\t"))) + "\n")
			}
		}
		if err := results.Close(); err != nil {
			w.WriteHeader(http.StatusBadGateway)
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{"error": err.Error()}))
			return
		}
		reader := csv.NewReader(strings.NewReader(out.String()))
		reader.Comma = '\t'
		reader.FieldsPerRecord = -1
		records, err := reader.ReadAll()
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		resp := runResp{}
		for i, record := range records {
			if i == 0 {
				resp.Columns = record
				continue
			}
			row := make([]any, len(record))
			for j, v := range record {
				row[j] = v
			}
			resp.Rows = append(resp.Rows, row)
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": resp}))
	}))
	return a, conn, database
}

func TestIntegrationAgentAdapterChangesPostgresDatabases(t *testing.T) {
	a, conn, db := newPostgresAgent(t)
	ctx := t.Context()
	length := int64(200)
	query := func(sql string) [][]string {
		t.Helper()
		results, err := conn.PgConn().Exec(ctx, sql).ReadAll()
		require.NoError(t, err, sql)
		var out [][]string
		for _, row := range results[len(results)-1].Rows {
			values := make([]string, len(row))
			for i, v := range row {
				if v == nil {
					values[i] = "<null>"
				} else {
					values[i] = string(v)
				}
			}
			out = append(out, values)
		}
		return out
	}

	require.NoError(t, a.CreateTable(ctx, db, TableDefinition{
		Name:       "customers",
		Columns:    []ColumnDef{{Name: "id", DataType: "BIGINT", AutoIncrement: true}},
		PrimaryKey: []string{"id"},
	}))
	// The dialog always sends the MySQL engine and charset.
	require.NoError(t, a.CreateTable(ctx, db, TableDefinition{
		Name: "Orders",
		Columns: []ColumnDef{
			{Name: "id", DataType: "BIGINT", AutoIncrement: true},
			{Name: "note", DataType: "VARCHAR", Length: &length, Nullable: true, Comment: "it's a note"},
			{Name: "customer", DataType: "bigint", Nullable: true},
		},
		PrimaryKey: []string{"id"},
		Indexes: []IndexDefinition{
			{Name: "orders_note", Columns: []string{"note", "customer"}, IsUnique: true, Type: "BTREE"},
		},
		ForeignKeys: []ForeignKeyDefinition{{
			Name: "orders_customer", Columns: []string{"customer"}, RefTable: "customers", RefColumns: []string{"id"}, OnDelete: "SET NULL",
		}},
		Engine: "InnoDB", Charset: "utf8mb4", Comment: "Shop's orders",
	}))
	assert.Equal(t, [][]string{{"Shop's orders", "it's a note"}},
		query(`SELECT obj_description('"Orders"'::regclass), col_description('"Orders"'::regclass, 2)`))

	// Exercise PostgreSQL's base64 line wrapping through the tabular
	// agent response and both export formats.
	notes := []string{`App\Models\User`, `it's "quoted" \`, strings.Repeat("two\nlines\r\tand a tab", 8), `'); DROP TABLE "Orders"; --`, "", "NULL"}
	for _, note := range notes {
		require.NoError(t, a.InsertRow(ctx, db, "Orders", map[string]any{"note": note}))
	}
	require.NoError(t, a.InsertRow(ctx, db, "Orders", map[string]any{"note": nil}))
	stored := query(`SELECT note FROM "Orders" ORDER BY id`)
	require.Len(t, stored, len(notes)+1)
	for i, note := range notes {
		assert.Equal(t, note, stored[i][0])
	}

	require.NoError(t, a.UpdateRow(ctx, db, "Orders", map[string]any{"id": "1"}, map[string]any{"note": `C:\new\'`}))
	require.NoError(t, a.UpdateRow(ctx, db, "Orders", map[string]any{"note": `it's "quoted" \`}, map[string]any{"note": "by text key"}))
	require.NoError(t, a.DeleteRows(ctx, db, "Orders", []map[string]any{{"id": "4"}, {"id": "6"}}))
	want := [][]string{{"1", `C:\new\'`}, {"2", "by text key"}, {"3", notes[2]}, {"5", ""}, {"7", "<null>"}}
	assert.Equal(t, want, query(`SELECT id, note FROM "Orders" ORDER BY id`))

	cols, err := a.ListColumns(ctx, db, "Orders")
	require.NoError(t, err)
	require.Len(t, cols, 3)
	assert.Equal(t, "id", cols[0].Name)
	assert.True(t, cols[0].IsPrimaryKey)
	assert.True(t, cols[0].IsAutoIncrement)
	assert.Equal(t, "note", cols[1].Name)
	assert.False(t, cols[1].IsPrimaryKey)

	indexes, err := a.ListIndexes(ctx, db, "Orders")
	require.NoError(t, err)
	assert.Equal(t, []IndexInfo{
		{Name: "Orders_pkey", Columns: []string{"id"}, IsUnique: true, Type: "BTREE"},
		{Name: "orders_note", Columns: []string{"note", "customer"}, IsUnique: true, Type: "BTREE"},
	}, indexes)

	require.NoError(t, a.CreateIndex(ctx, db, "Orders", IndexDefinition{Name: "orders_hash", Columns: []string{"note"}, Type: "HASH"}))
	require.NoError(t, a.DropIndex(ctx, db, "Orders", "orders_hash"))
	require.Error(t, a.CreateIndex(ctx, db, "Orders", IndexDefinition{Name: "orders_text", Columns: []string{"note"}, Type: "FULLTEXT"}))

	for _, change := range []AlterChange{
		{Type: "add_column", Column: &ColumnDef{Name: "total", DataType: "numeric(10,2)", DefaultValue: ptrString("0"), Comment: "net"}},
		{Type: "modify_column", Column: &ColumnDef{Name: "total", DataType: "numeric(12,4)", Nullable: true, DefaultValue: ptrString("1.5")}},
		{Type: "rename_column", OldName: "total", NewName: "amount"},
		{Type: "add_index", Index: &IndexDefinition{Name: "orders_amount", Columns: []string{"amount"}}},
		{Type: "drop_index", OldName: "orders_amount"},
		{Type: "drop_fk", OldName: "orders_customer"},
		{Type: "add_fk", ForeignKey: &ForeignKeyDefinition{Name: "orders_customer", Columns: []string{"customer"}, RefTable: "customers", RefColumns: []string{"id"}}},
		{Type: "drop_column", OldName: "customer"},
	} {
		require.NoError(t, a.AlterTable(ctx, db, "Orders", []AlterChange{change}), change.Type)
	}
	assert.Equal(t, [][]string{{"amount", "numeric", "4", "YES", "1.5"}},
		query(`SELECT column_name, data_type, numeric_scale, is_nullable, column_default FROM information_schema.columns WHERE table_name = 'Orders' AND ordinal_position > 2`))

	data, err := a.GetTableData(ctx, db, "Orders", TableDataOptions{SortBy: "id", SortDir: "desc", Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, int64(5), data.TotalRows)
	require.Len(t, data.Rows, 1)
	assert.Equal(t, "7", data.Rows[0]["id"])

	before := query(`SELECT * FROM "Orders" ORDER BY id`)
	var export bytes.Buffer
	require.NoError(t, a.ExportTableSQL(ctx, db, "Orders", &export))
	query(`TRUNCATE "Orders"`)
	query(export.String())
	assert.Equal(t, before, query(`SELECT * FROM "Orders" ORDER BY id`))

	_, err = a.GetTableDDL(ctx, db, "Orders")
	require.ErrorIs(t, err, ErrAgentNotImplemented)
	export.Reset()
	require.NoError(t, a.ExportTableCSV(ctx, db, "customers", &export))
	assert.Equal(t, "id\n", export.String())
	export.Reset()
	require.NoError(t, a.ExportTableCSV(ctx, db, "Orders", &export))
	records, err := csv.NewReader(&export).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, len(want)+1)
	assert.Contains(t, records, []string{"3", notes[2], "0.0000"})
	require.NoError(t, a.DropTable(ctx, db, "Orders"))
	assert.Empty(t, query(`SELECT 1 FROM pg_tables WHERE tablename = 'Orders'`))
}
