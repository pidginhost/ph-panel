// Integration tests for all DatabaseAdapter implementations.
//
// These tests require running database services. Start them with:
//
//	docker compose -f docker-compose.test.yml up -d
//
// Then run:
//
//	go test -v -run TestIntegration ./internal/adapter/
//
// Tests skip in short mode. Unreachable databases fail when PHPANEL_INTEGRATION
// is set and skip otherwise.
package adapter

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/testutil"
)

// testEnv holds connection parameters for each engine.
type testEnv struct {
	mysqlHost string
	mysqlPort int
	mysqlUser string
	mysqlPass string
	pgHost    string
	pgPort    int
	pgUser    string
	pgPass    string
	mariaHost string
	mariaPort int
	mariaUser string
	mariaPass string
}

func loadTestEnv() testEnv {
	return testEnv{
		mysqlHost: envOr("TEST_MYSQL_HOST", "127.0.0.1"),
		mysqlPort: envIntOr("TEST_MYSQL_PORT", 3307),
		mysqlUser: envOr("TEST_MYSQL_USER", "root"),
		mysqlPass: envOr("TEST_MYSQL_PASS", "testpass"),
		pgHost:    envOr("TEST_PG_HOST", "127.0.0.1"),
		pgPort:    envIntOr("TEST_PG_PORT", 5433),
		pgUser:    envOr("TEST_PG_USER", "testuser"),
		pgPass:    envOr("TEST_PG_PASS", "testpass"),
		mariaHost: envOr("TEST_MARIA_HOST", "127.0.0.1"),
		mariaPort: envIntOr("TEST_MARIA_PORT", 3308),
		mariaUser: envOr("TEST_MARIA_USER", "root"),
		mariaPass: envOr("TEST_MARIA_PASS", "testpass"),
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	var n int
	fmt.Sscanf(v, "%d", &n) //nolint:errcheck
	if n == 0 {
		return fallback
	}
	return n
}

// adapterFactory creates a DatabaseAdapter and a cleanup function.
type adapterFactory struct {
	name   string
	create func(t *testing.T) DatabaseAdapter
	hasDBs bool // supports multiple databases (false for SQLite)
}

func allAdapters(t *testing.T) []adapterFactory {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}

	env := loadTestEnv()

	factories := []adapterFactory{
		{
			name:   "mysql",
			hasDBs: true,
			create: func(t *testing.T) DatabaseAdapter {
				t.Helper()
				a, err := NewMySQLAdapter(MySQLConfig{
					Host: env.mysqlHost, Port: env.mysqlPort,
					Username: env.mysqlUser, Password: env.mysqlPass,
				})
				testutil.RequireService(t, "MySQL", err)
				return a
			},
		},
		{
			name:   "postgresql",
			hasDBs: true,
			create: func(t *testing.T) DatabaseAdapter {
				t.Helper()
				a, err := NewPostgresAdapter(PostgresConfig{
					Host: env.pgHost, Port: env.pgPort,
					Username: env.pgUser, Password: env.pgPass, SSLMode: "disable",
				})
				testutil.RequireService(t, "PostgreSQL", err)
				return a
			},
		},
		{
			name:   "mariadb",
			hasDBs: true,
			create: func(t *testing.T) DatabaseAdapter {
				t.Helper()
				a, err := NewMySQLAdapter(MySQLConfig{
					Host: env.mariaHost, Port: env.mariaPort,
					Username: env.mariaUser, Password: env.mariaPass,
				})
				testutil.RequireService(t, "MariaDB", err)
				return a
			},
		},
		{
			name:   "sqlite",
			hasDBs: false,
			create: func(t *testing.T) DatabaseAdapter {
				t.Helper()
				dbPath := filepath.Join(t.TempDir(), "test.db")
				a, err := NewSQLiteAdapter(dbPath)
				if err != nil {
					t.Fatalf("SQLite creation failed: %v", err)
				}
				return a
			},
		},
	}

	return factories
}

// uniqueDB generates a unique test database name.
func uniqueDB(t *testing.T) string {
	t.Helper()
	name := strings.ReplaceAll(t.Name(), "/", "_")
	name = strings.ReplaceAll(name, " ", "_")
	name = strings.ToLower(name)
	if len(name) > 40 {
		name = name[:40]
	}
	return fmt.Sprintf("test_%s_%d", name, time.Now().UnixNano()%100000)
}

// ─── Ping ────────────────────────────────────────────────────────────────────

func TestIntegrationPing(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			if err := a.Ping(ctx); err != nil {
				t.Fatalf("Ping failed: %v", err)
			}
		})
	}
}

// ─── DriverName ──────────────────────────────────────────────────────────────

func TestIntegrationDriverName(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			name := a.DriverName()
			if name == "" {
				t.Fatal("DriverName returned empty string")
			}
			t.Logf("DriverName: %s", name)
		})
	}
}

// ─── ServerInfo ──────────────────────────────────────────────────────────────

func TestIntegrationServerInfo(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			info, err := a.GetServerInfo(ctx)
			if err != nil {
				t.Fatalf("GetServerInfo failed: %v", err)
			}
			if info.Version == "" {
				t.Error("Version is empty")
			}
			if info.Engine == "" {
				t.Error("Engine is empty")
			}
			t.Logf("Engine: %s, Version: %s", info.Engine, info.Version)
		})
	}
}

// ─── ListDatabases ───────────────────────────────────────────────────────────

func TestIntegrationListDatabases(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			dbs, err := a.ListDatabases(ctx)
			if err != nil {
				t.Fatalf("ListDatabases failed: %v", err)
			}
			if len(dbs) == 0 {
				t.Error("ListDatabases returned empty list")
			}
			for _, db := range dbs {
				t.Logf("Database: %s (tables: %d)", db.Name, db.TableCount)
			}
		})
	}
}

// ─── CreateDatabase / DropDatabase ───────────────────────────────────────────

func TestIntegrationCreateDropDatabase(t *testing.T) {
	for _, f := range allAdapters(t) {
		if !f.hasDBs {
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			dbName := uniqueDB(t)

			// Create
			if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
				t.Fatalf("CreateDatabase failed: %v", err)
			}

			// Verify it exists
			dbs, err := a.ListDatabases(ctx)
			if err != nil {
				t.Fatalf("ListDatabases failed: %v", err)
			}
			found := false
			for _, db := range dbs {
				if db.Name == dbName {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("Created database %q not found in ListDatabases", dbName)
			}

			// Drop
			if err := a.DropDatabase(ctx, dbName); err != nil {
				t.Fatalf("DropDatabase failed: %v", err)
			}

			// Verify it's gone
			dbs, _ = a.ListDatabases(ctx)
			for _, db := range dbs {
				if db.Name == dbName {
					t.Errorf("Database %q still exists after drop", dbName)
				}
			}
		})
	}
}

// ─── Full Table Lifecycle ────────────────────────────────────────────────────
// Creates a database (if supported), creates a table, inserts data, queries it,
// modifies structure, exports, and cleans up.

func TestIntegrationTableLifecycle(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			var dbName string

			if f.hasDBs {
				dbName = uniqueDB(t)
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("CreateDatabase: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			} else {
				// SQLite: use the filename as the "database"
				dbs, _ := a.ListDatabases(ctx)
				if len(dbs) > 0 {
					dbName = dbs[0].Name
				}
			}

			// ── CreateTable ──
			def := TableDefinition{
				Name: "users",
				Columns: []ColumnDef{
					{Name: "id", DataType: colType(f.name, "bigint_auto"), Nullable: false, AutoIncrement: true},
					{Name: "name", DataType: colType(f.name, "varchar255"), Nullable: false},
					{Name: "email", DataType: colType(f.name, "varchar255"), Nullable: true},
					{Name: "age", DataType: colType(f.name, "int"), Nullable: true},
					{Name: "created_at", DataType: colType(f.name, "timestamp"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}
			if f.name == "mysql" || f.name == "mariadb" {
				def.Engine = "InnoDB"
				def.Charset = "utf8mb4"
			}

			if err := a.CreateTable(ctx, dbName, def); err != nil {
				t.Fatalf("CreateTable: %v", err)
			}

			// ── ListTables ──
			tables, err := a.ListTables(ctx, dbName)
			if err != nil {
				t.Fatalf("ListTables: %v", err)
			}
			if !containsTable(tables, "users") {
				t.Fatalf("ListTables does not contain 'users': %v", tableNames(tables))
			}

			// ── ListColumns ──
			cols, err := a.ListColumns(ctx, dbName, "users")
			if err != nil {
				t.Fatalf("ListColumns: %v", err)
			}
			if len(cols) != 5 {
				t.Errorf("Expected 5 columns, got %d", len(cols))
			}
			// Verify PK detection
			pkFound := false
			for _, c := range cols {
				if c.Name == "id" && c.IsPrimaryKey {
					pkFound = true
				}
			}
			if !pkFound {
				t.Error("Primary key 'id' not detected in ListColumns")
			}

			// ── InsertRow ──
			for i, name := range []string{"Alice", "Bob", "Charlie"} {
				values := map[string]any{
					"name":  name,
					"email": fmt.Sprintf("%s@test.com", strings.ToLower(name)),
					"age":   25 + i*5,
				}
				if err := a.InsertRow(ctx, dbName, "users", values); err != nil {
					t.Fatalf("InsertRow(%s): %v", name, err)
				}
			}

			// ── GetTableData ──
			result, err := a.GetTableData(ctx, dbName, "users", TableDataOptions{
				Offset: 0, Limit: 10, SortBy: "name", SortDir: "asc",
			})
			if err != nil {
				t.Fatalf("GetTableData: %v", err)
			}
			if result.TotalRows != 3 {
				t.Errorf("Expected 3 total rows, got %d", result.TotalRows)
			}
			if len(result.Rows) != 3 {
				t.Errorf("Expected 3 rows, got %d", len(result.Rows))
			}
			if len(result.PrimaryKeyColumns) == 0 {
				t.Error("PrimaryKeyColumns is empty")
			}
			// Verify sort order (Alice, Bob, Charlie)
			if len(result.Rows) == 3 {
				firstName := fmt.Sprintf("%v", result.Rows[0]["name"])
				if firstName != "Alice" {
					t.Errorf("Expected first row name 'Alice', got %q", firstName)
				}
			}

			// ── GetTableData with pagination ──
			page, err := a.GetTableData(ctx, dbName, "users", TableDataOptions{
				Offset: 1, Limit: 1, SortBy: "name", SortDir: "asc",
			})
			if err != nil {
				t.Fatalf("GetTableData (page): %v", err)
			}
			if len(page.Rows) != 1 {
				t.Errorf("Expected 1 row in page, got %d", len(page.Rows))
			}
			if page.TotalRows != 3 {
				t.Errorf("Total should still be 3, got %d", page.TotalRows)
			}

			// ── GetTableData with sort desc ──
			desc, err := a.GetTableData(ctx, dbName, "users", TableDataOptions{
				Offset: 0, Limit: 10, SortBy: "name", SortDir: "desc",
			})
			if err != nil {
				t.Fatalf("GetTableData (desc): %v", err)
			}
			if len(desc.Rows) > 0 {
				firstName := fmt.Sprintf("%v", desc.Rows[0]["name"])
				if firstName != "Charlie" {
					t.Errorf("Expected first row in desc sort 'Charlie', got %q", firstName)
				}
			}

			// ── UpdateRow ──
			pk := map[string]any{"id": result.Rows[0]["id"]}
			if err := a.UpdateRow(ctx, dbName, "users", pk, map[string]any{"email": "alice-updated@test.com"}); err != nil {
				t.Fatalf("UpdateRow: %v", err)
			}
			// Verify
			updated, _ := a.GetTableData(ctx, dbName, "users", TableDataOptions{
				Offset: 0, Limit: 10, SortBy: "name", SortDir: "asc",
			})
			if len(updated.Rows) > 0 {
				email := fmt.Sprintf("%v", updated.Rows[0]["email"])
				if email != "alice-updated@test.com" {
					t.Errorf("Expected updated email, got %q", email)
				}
			}

			// ── DeleteRows ──
			lastPK := map[string]any{"id": result.Rows[2]["id"]}
			if err := a.DeleteRows(ctx, dbName, "users", []map[string]any{lastPK}); err != nil {
				t.Fatalf("DeleteRows: %v", err)
			}
			afterDel, _ := a.GetTableData(ctx, dbName, "users", TableDataOptions{Offset: 0, Limit: 10})
			if afterDel.TotalRows != 2 {
				t.Errorf("Expected 2 rows after delete, got %d", afterDel.TotalRows)
			}

			// ── ListIndexes (primary key should exist) ──
			indexes, err := a.ListIndexes(ctx, dbName, "users")
			if err != nil {
				t.Fatalf("ListIndexes: %v", err)
			}
			t.Logf("Indexes: %d", len(indexes))

			// ── ListForeignKeys (empty for this table) ──
			fks, err := a.ListForeignKeys(ctx, dbName, "users")
			if err != nil {
				t.Fatalf("ListForeignKeys: %v", err)
			}
			if len(fks) != 0 {
				t.Errorf("Expected 0 foreign keys, got %d", len(fks))
			}

			// ── ListViews ──
			views, err := a.ListViews(ctx, dbName)
			if err != nil {
				t.Fatalf("ListViews: %v", err)
			}
			t.Logf("Views: %d", len(views))

			// ── ListRoutines ──
			routines, err := a.ListRoutines(ctx, dbName)
			if err != nil {
				t.Fatalf("ListRoutines: %v", err)
			}
			t.Logf("Routines: %d", len(routines))

			// ── GetTableDDL ──
			ddl, err := a.GetTableDDL(ctx, dbName, "users")
			if err != nil {
				t.Fatalf("GetTableDDL: %v", err)
			}
			if ddl == "" {
				t.Error("GetTableDDL returned empty string")
			}
			if !strings.Contains(strings.ToLower(ddl), "users") {
				t.Errorf("DDL does not contain table name: %s", ddl[:min(len(ddl), 200)])
			}
			t.Logf("DDL length: %d chars", len(ddl))

			// ── ExportTableCSV ──
			var csvBuf bytes.Buffer
			if err := a.ExportTableCSV(ctx, dbName, "users", &csvBuf); err != nil {
				t.Fatalf("ExportTableCSV: %v", err)
			}
			csvStr := csvBuf.String()
			if !strings.Contains(csvStr, "name") {
				t.Error("CSV does not contain 'name' header")
			}
			if !strings.Contains(csvStr, "Alice") {
				t.Error("CSV does not contain 'Alice' data")
			}
			csvLines := strings.Split(strings.TrimSpace(csvStr), "\n")
			if len(csvLines) != 3 { // header + 2 data rows
				t.Errorf("Expected 3 CSV lines (header + 2 rows), got %d", len(csvLines))
			}

			// ── ExportTableSQL ──
			var sqlBuf bytes.Buffer
			if err := a.ExportTableSQL(ctx, dbName, "users", &sqlBuf); err != nil {
				t.Fatalf("ExportTableSQL: %v", err)
			}
			sqlStr := sqlBuf.String()
			if !strings.Contains(sqlStr, "INSERT INTO") {
				t.Error("SQL export does not contain INSERT statements")
			}
			insertCount := strings.Count(sqlStr, "INSERT INTO")
			if insertCount != 2 {
				t.Errorf("Expected 2 INSERT statements, got %d", insertCount)
			}

			// ── DropTable ──
			if err := a.DropTable(ctx, dbName, "users"); err != nil {
				t.Fatalf("DropTable: %v", err)
			}
			tablesAfter, _ := a.ListTables(ctx, dbName)
			if containsTable(tablesAfter, "users") {
				t.Error("Table 'users' still exists after DropTable")
			}
		})
	}
}

// ─── ExecuteQuery ────────────────────────────────────────────────────────────

func TestIntegrationExecuteQuery(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			var dbName string

			if f.hasDBs {
				dbName = uniqueDB(t)
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("CreateDatabase: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			} else {
				dbs, _ := a.ListDatabases(ctx)
				if len(dbs) > 0 {
					dbName = dbs[0].Name
				}
			}

			// SELECT query
			selectResult, err := a.ExecuteQuery(ctx, dbName, "SELECT 1 AS val, 'hello' AS msg")
			if err != nil {
				t.Fatalf("ExecuteQuery SELECT: %v", err)
			}
			if !selectResult.IsSelect {
				t.Error("Expected IsSelect=true for SELECT query")
			}
			if len(selectResult.Columns) != 2 {
				t.Errorf("Expected 2 columns, got %d", len(selectResult.Columns))
			}
			if len(selectResult.Rows) != 1 {
				t.Errorf("Expected 1 row, got %d", len(selectResult.Rows))
			}
			if selectResult.ExecutionTime < 0 {
				t.Error("ExecutionTime should be >= 0")
			}

			// DDL + DML query
			createSQL := fmt.Sprintf("CREATE TABLE %s (id INTEGER PRIMARY KEY, name TEXT)", quoteTableForEngine(f.name, "exec_test"))
			createResult, err := a.ExecuteQuery(ctx, dbName, createSQL)
			if err != nil {
				t.Fatalf("ExecuteQuery CREATE: %v", err)
			}
			if createResult.IsSelect {
				t.Error("Expected IsSelect=false for CREATE TABLE")
			}

			// INSERT via ExecuteQuery
			insertSQL := fmt.Sprintf("INSERT INTO %s (id, name) VALUES (1, 'test')", quoteTableForEngine(f.name, "exec_test"))
			insertResult, err := a.ExecuteQuery(ctx, dbName, insertSQL)
			if err != nil {
				t.Fatalf("ExecuteQuery INSERT: %v", err)
			}
			if insertResult.IsSelect {
				t.Error("Expected IsSelect=false for INSERT")
			}
			if insertResult.RowsAffected != 1 {
				t.Errorf("Expected 1 row affected, got %d", insertResult.RowsAffected)
			}

			// Cleanup
			a.ExecuteQuery(ctx, dbName, fmt.Sprintf("DROP TABLE %s", quoteTableForEngine(f.name, "exec_test"))) //nolint:errcheck
		})
	}
}

// ─── AlterTable ──────────────────────────────────────────────────────────────

func TestIntegrationAlterTable(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			var dbName string

			if f.hasDBs {
				dbName = uniqueDB(t)
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("CreateDatabase: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			} else {
				dbs, _ := a.ListDatabases(ctx)
				if len(dbs) > 0 {
					dbName = dbs[0].Name
				}
			}

			// Create base table
			def := TableDefinition{
				Name: "alter_test",
				Columns: []ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "name", DataType: colType(f.name, "varchar255"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}
			if err := a.CreateTable(ctx, dbName, def); err != nil {
				t.Fatalf("CreateTable: %v", err)
			}
			defer a.DropTable(ctx, dbName, "alter_test") //nolint:errcheck

			// Add column
			if err := a.AlterTable(ctx, dbName, "alter_test", []AlterChange{
				{Type: "add_column", Column: &ColumnDef{Name: "email", DataType: colType(f.name, "varchar255"), Nullable: true}},
			}); err != nil {
				t.Fatalf("AlterTable add_column: %v", err)
			}

			cols, _ := a.ListColumns(ctx, dbName, "alter_test")
			if !containsColumn(cols, "email") {
				t.Error("Added column 'email' not found")
			}

			// Rename column (SQLite and PG support this, MySQL uses CHANGE)
			if err := a.AlterTable(ctx, dbName, "alter_test", []AlterChange{
				{Type: "rename_column", OldName: "email", NewName: "email_address",
					Column: &ColumnDef{Name: "email_address", DataType: colType(f.name, "varchar255"), Nullable: true}},
			}); err != nil {
				t.Fatalf("AlterTable rename_column: %v", err)
			}

			cols, _ = a.ListColumns(ctx, dbName, "alter_test")
			if !containsColumn(cols, "email_address") {
				t.Error("Renamed column 'email_address' not found")
			}

			// Drop column (skip for SQLite if it doesn't support it)
			err := a.AlterTable(ctx, dbName, "alter_test", []AlterChange{
				{Type: "drop_column", OldName: "email_address"},
			})
			if err != nil && f.name == "sqlite" {
				t.Logf("SQLite drop_column: %v (may not be supported)", err)
			} else if err != nil {
				t.Fatalf("AlterTable drop_column: %v", err)
			} else {
				cols, _ = a.ListColumns(ctx, dbName, "alter_test")
				if containsColumn(cols, "email_address") {
					t.Error("Dropped column 'email_address' still exists")
				}
			}
		})
	}
}

// ─── CreateIndex / DropIndex ─────────────────────────────────────────────────

func TestIntegrationCreateDropIndex(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			var dbName string

			if f.hasDBs {
				dbName = uniqueDB(t)
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("CreateDatabase: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			} else {
				dbs, _ := a.ListDatabases(ctx)
				if len(dbs) > 0 {
					dbName = dbs[0].Name
				}
			}

			// Create table
			def := TableDefinition{
				Name: "idx_test",
				Columns: []ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "email", DataType: colType(f.name, "varchar255"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}
			if err := a.CreateTable(ctx, dbName, def); err != nil {
				t.Fatalf("CreateTable: %v", err)
			}
			defer a.DropTable(ctx, dbName, "idx_test") //nolint:errcheck

			// Create index
			idxDef := IndexDefinition{
				Name:     "idx_email",
				Columns:  []string{"email"},
				IsUnique: true,
			}
			if err := a.CreateIndex(ctx, dbName, "idx_test", idxDef); err != nil {
				t.Fatalf("CreateIndex: %v", err)
			}

			indexes, _ := a.ListIndexes(ctx, dbName, "idx_test")
			found := false
			for _, idx := range indexes {
				if idx.Name == "idx_email" {
					found = true
					if !idx.IsUnique {
						t.Error("Index should be unique")
					}
					if len(idx.Columns) != 1 || idx.Columns[0] != "email" {
						t.Errorf("Index columns: %v", idx.Columns)
					}
				}
			}
			if !found {
				t.Error("Created index 'idx_email' not found in ListIndexes")
			}

			// Drop index
			if err := a.DropIndex(ctx, dbName, "idx_test", "idx_email"); err != nil {
				t.Fatalf("DropIndex: %v", err)
			}

			indexes, _ = a.ListIndexes(ctx, dbName, "idx_test")
			for _, idx := range indexes {
				if idx.Name == "idx_email" {
					t.Error("Index 'idx_email' still exists after DropIndex")
				}
			}
		})
	}
}

// ─── Foreign Keys ────────────────────────────────────────────────────────────

func TestIntegrationForeignKeys(t *testing.T) {
	for _, f := range allAdapters(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			var dbName string

			if f.hasDBs {
				dbName = uniqueDB(t)
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("CreateDatabase: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			} else {
				dbs, _ := a.ListDatabases(ctx)
				if len(dbs) > 0 {
					dbName = dbs[0].Name
				}
			}

			// Create parent table
			parentDef := TableDefinition{
				Name: "departments",
				Columns: []ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "name", DataType: colType(f.name, "varchar255"), Nullable: false},
				},
				PrimaryKey: []string{"id"},
			}
			if f.name == "mysql" || f.name == "mariadb" {
				parentDef.Engine = "InnoDB"
			}
			if err := a.CreateTable(ctx, dbName, parentDef); err != nil {
				t.Fatalf("CreateTable (departments): %v", err)
			}
			defer a.DropTable(ctx, dbName, "departments") //nolint:errcheck

			// Create child table with FK
			childDef := TableDefinition{
				Name: "employees",
				Columns: []ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "name", DataType: colType(f.name, "varchar255"), Nullable: false},
					{Name: "dept_id", DataType: colType(f.name, "int"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
				ForeignKeys: []ForeignKeyDefinition{
					{
						Name:       "fk_dept",
						Columns:    []string{"dept_id"},
						RefTable:   "departments",
						RefColumns: []string{"id"},
						OnDelete:   "CASCADE",
						OnUpdate:   "CASCADE",
					},
				},
			}
			if f.name == "mysql" || f.name == "mariadb" {
				childDef.Engine = "InnoDB"
			}
			if err := a.CreateTable(ctx, dbName, childDef); err != nil {
				t.Fatalf("CreateTable (employees): %v", err)
			}
			defer a.DropTable(ctx, dbName, "employees") //nolint:errcheck

			// Verify FK
			fks, err := a.ListForeignKeys(ctx, dbName, "employees")
			if err != nil {
				t.Fatalf("ListForeignKeys: %v", err)
			}
			if len(fks) == 0 {
				t.Fatal("Expected at least 1 foreign key")
			}

			fk := fks[0]
			if fk.RefTable != "departments" {
				t.Errorf("FK ref table: %s, expected 'departments'", fk.RefTable)
			}
			if len(fk.Columns) != 1 || fk.Columns[0] != "dept_id" {
				t.Errorf("FK columns: %v", fk.Columns)
			}
			t.Logf("FK: %s -> %s(%s) ON DELETE %s", fk.Columns, fk.RefTable, fk.RefColumns, fk.OnDelete)
		})
	}
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

// colType returns the engine-specific data type for a logical type.
func colType(engine, logical string) string {
	switch logical {
	case "bigint_auto":
		switch engine {
		case "postgresql":
			return "BIGSERIAL"
		case "sqlite":
			return "INTEGER"
		default: // mysql, mariadb
			return "BIGINT"
		}
	case "int":
		switch engine {
		case "postgresql":
			return "integer"
		default:
			return "INT"
		}
	case "varchar255":
		switch engine {
		case "postgresql":
			return "varchar(255)"
		case "sqlite":
			return "TEXT"
		default:
			return "VARCHAR(255)"
		}
	case "timestamp":
		switch engine {
		case "postgresql":
			return "timestamp"
		case "sqlite":
			return "TEXT"
		default:
			return "DATETIME"
		}
	default:
		return logical
	}
}

func quoteTableForEngine(engine, name string) string {
	switch engine {
	case "mysql", "mariadb":
		return "`" + name + "`"
	default:
		return `"` + name + `"`
	}
}

func containsTable(tables []TableInfo, name string) bool {
	for _, t := range tables {
		if t.Name == name {
			return true
		}
	}
	return false
}

func containsColumn(cols []ColumnInfo, name string) bool {
	for _, c := range cols {
		if c.Name == name {
			return true
		}
	}
	return false
}

func tableNames(tables []TableInfo) []string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	return names
}
