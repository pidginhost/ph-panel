package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/apps/db-manager/internal/testutil"
)

// Integration tests for database export/import.
//
// These tests require running database services. Start them with:
//
//	docker compose -f docker-compose.test.yml up -d
//
// Then run:
//
//	go test -v -run TestExportImport ./internal/desktop/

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

type testFactory struct {
	name   string
	create func(t *testing.T) adapter.DatabaseAdapter
	dbName func(t *testing.T) string
}

func colType(engine, logical string) string {
	switch logical {
	case "int":
		if engine == "sqlite" {
			return "INTEGER"
		}
		return "integer"
	case "varchar255":
		switch engine {
		case "sqlite":
			return "TEXT"
		case "postgresql":
			return "varchar(255)"
		default:
			return "VARCHAR(255)"
		}
	case "text":
		if engine == "sqlite" {
			return "TEXT"
		}
		return "text"
	}
	return logical
}

func allTestFactories(t *testing.T) []testFactory {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration tests in short mode")
	}

	return []testFactory{
		{
			name: "mysql",
			create: func(t *testing.T) adapter.DatabaseAdapter {
				t.Helper()
				a, err := adapter.NewMySQLAdapter(adapter.MySQLConfig{
					Host:     envOr("TEST_MYSQL_HOST", "127.0.0.1"),
					Port:     envIntOr("TEST_MYSQL_PORT", 3307),
					Username: envOr("TEST_MYSQL_USER", "root"),
					Password: envOr("TEST_MYSQL_PASS", "testpass"),
				})
				testutil.RequireService(t, "MySQL", err)
				return a
			},
			dbName: func(t *testing.T) string {
				return fmt.Sprintf("test_export_%d", time.Now().UnixNano()%100000)
			},
		},
		{
			name: "postgresql",
			create: func(t *testing.T) adapter.DatabaseAdapter {
				t.Helper()
				a, err := adapter.NewPostgresAdapter(adapter.PostgresConfig{
					Host:     envOr("TEST_PG_HOST", "127.0.0.1"),
					Port:     envIntOr("TEST_PG_PORT", 5433),
					Username: envOr("TEST_PG_USER", "testuser"),
					Password: envOr("TEST_PG_PASS", "testpass"),
					SSLMode:  "disable",
				})
				testutil.RequireService(t, "PostgreSQL", err)
				return a
			},
			dbName: func(t *testing.T) string {
				return fmt.Sprintf("test_export_%d", time.Now().UnixNano()%100000)
			},
		},
		{
			name: "sqlite",
			create: func(t *testing.T) adapter.DatabaseAdapter {
				t.Helper()
				dbPath := filepath.Join(t.TempDir(), "test.db")
				a, err := adapter.NewSQLiteAdapter(dbPath)
				if err != nil {
					t.Fatalf("SQLite creation failed: %v", err)
				}
				return a
			},
			dbName: func(_ *testing.T) string { return "main" },
		},
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	for _, f := range allTestFactories(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			dbName := f.dbName(t)

			// Create test database (skip for SQLite which uses "main")
			if f.name != "sqlite" {
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("create database: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			}

			// Create tables with data
			if err := a.CreateTable(ctx, dbName, adapter.TableDefinition{
				Name: "users",
				Columns: []adapter.ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "name", DataType: colType(f.name, "varchar255"), Nullable: false},
					{Name: "email", DataType: colType(f.name, "varchar255"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}); err != nil {
				t.Fatalf("create users table: %v", err)
			}

			if err := a.CreateTable(ctx, dbName, adapter.TableDefinition{
				Name: "posts",
				Columns: []adapter.ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "title", DataType: colType(f.name, "varchar255"), Nullable: false},
					{Name: "body", DataType: colType(f.name, "text"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}); err != nil {
				t.Fatalf("create posts table: %v", err)
			}

			// Insert data
			for i := 1; i <= 3; i++ {
				if err := a.InsertRow(ctx, dbName, "users", map[string]any{
					"id":    i,
					"name":  fmt.Sprintf("user%d", i),
					"email": fmt.Sprintf("user%d@example.com", i),
				}); err != nil {
					t.Fatalf("insert user %d: %v", i, err)
				}
			}
			for i := 1; i <= 2; i++ {
				if err := a.InsertRow(ctx, dbName, "posts", map[string]any{
					"id":    i,
					"title": fmt.Sprintf("Post %d", i),
					"body":  fmt.Sprintf("Body of post %d", i),
				}); err != nil {
					t.Fatalf("insert post %d: %v", i, err)
				}
			}

			// Create DBService wrapping the adapter
			svc := &DBService{ctx: ctx, adapter: a}

			// --- EXPORT ---
			var buf bytes.Buffer
			tables, err := a.ListTables(ctx, dbName)
			if err != nil {
				t.Fatalf("list tables: %v", err)
			}

			zw := zip.NewWriter(&buf)
			var tableNames []string
			for _, tbl := range tables {
				tableNames = append(tableNames, tbl.Name)
			}

			for _, name := range tableNames {
				ddl, err := a.GetTableDDL(ctx, dbName, name)
				if err != nil {
					t.Fatalf("get DDL for %s: %v", name, err)
				}
				w, _ := zw.Create("schema/" + name + ".sql")
				w.Write([]byte(ddl + ";")) //nolint:errcheck
			}
			for _, name := range tableNames {
				w, _ := zw.Create("data/" + name + ".sql")
				if err := a.ExportTableSQL(ctx, dbName, name, w); err != nil {
					t.Fatalf("export data for %s: %v", name, err)
				}
			}
			meta := ExportMetadata{
				Database:   dbName,
				Driver:     a.DriverName(),
				ExportedAt: time.Now().Format(time.RFC3339),
				Tables:     tableNames,
				Version:    "test",
			}
			mw, _ := zw.Create("metadata.json")
			json.NewEncoder(mw).Encode(meta) //nolint:errcheck
			zw.Close()                       //nolint:errcheck

			exportedZip := buf.Bytes()
			t.Logf("Exported ZIP size: %d bytes, tables: %v", len(exportedZip), tableNames)

			// Verify ZIP structure
			zr, err := zip.NewReader(bytes.NewReader(exportedZip), int64(len(exportedZip)))
			if err != nil {
				t.Fatalf("open zip: %v", err)
			}
			fileNames := make([]string, 0, len(zr.File))
			for _, f := range zr.File {
				fileNames = append(fileNames, f.Name)
			}
			t.Logf("ZIP contents: %v", fileNames)

			if !containsFile(fileNames, "metadata.json") {
				t.Error("ZIP missing metadata.json")
			}
			if !containsFile(fileNames, "schema/users.sql") {
				t.Error("ZIP missing schema/users.sql")
			}
			if !containsFile(fileNames, "data/users.sql") {
				t.Error("ZIP missing data/users.sql")
			}

			// --- DROP & REIMPORT ---
			// Drop existing tables
			for _, name := range tableNames {
				if err := a.DropTable(ctx, dbName, name); err != nil {
					t.Fatalf("drop table %s: %v", name, err)
				}
			}

			// Verify tables are gone
			tablesAfterDrop, _ := a.ListTables(ctx, dbName)
			for _, name := range tableNames {
				for _, tbl := range tablesAfterDrop {
					if tbl.Name == name {
						t.Fatalf("table %s still exists after drop", name)
					}
				}
			}

			// Import
			imported, err := svc.importDatabaseFromBytes(dbName, exportedZip, false)
			if err != nil {
				t.Fatalf("import: %v", err)
			}
			t.Logf("Imported %d tables", imported)

			// Verify tables exist again
			tablesAfterImport, err := a.ListTables(ctx, dbName)
			if err != nil {
				t.Fatalf("list tables after import: %v", err)
			}
			for _, name := range tableNames {
				found := false
				for _, tbl := range tablesAfterImport {
					if tbl.Name == name {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("table %s not found after import", name)
				}
			}

			// Verify data
			usersData, err := a.GetTableData(ctx, dbName, "users", adapter.TableDataOptions{Limit: 100})
			if err != nil {
				t.Fatalf("get users data: %v", err)
			}
			if len(usersData.Rows) != 3 {
				t.Errorf("expected 3 user rows, got %d", len(usersData.Rows))
			}

			postsData, err := a.GetTableData(ctx, dbName, "posts", adapter.TableDataOptions{Limit: 100})
			if err != nil {
				t.Fatalf("get posts data: %v", err)
			}
			if len(postsData.Rows) != 2 {
				t.Errorf("expected 2 post rows, got %d", len(postsData.Rows))
			}
		})
	}
}

func TestExportImportDropFirst(t *testing.T) {
	for _, f := range allTestFactories(t) {
		t.Run(f.name, func(t *testing.T) {
			a := f.create(t)
			defer a.Close() //nolint:errcheck

			ctx := context.Background()
			dbName := f.dbName(t)

			if f.name != "sqlite" {
				if err := a.CreateDatabase(ctx, dbName, "", ""); err != nil {
					t.Fatalf("create database: %v", err)
				}
				defer a.DropDatabase(ctx, dbName) //nolint:errcheck
			}

			// Create a table with data
			if err := a.CreateTable(ctx, dbName, adapter.TableDefinition{
				Name: "items",
				Columns: []adapter.ColumnDef{
					{Name: "id", DataType: colType(f.name, "int"), Nullable: false},
					{Name: "value", DataType: colType(f.name, "varchar255"), Nullable: true},
				},
				PrimaryKey: []string{"id"},
			}); err != nil {
				t.Fatalf("create table: %v", err)
			}

			a.InsertRow(ctx, dbName, "items", map[string]any{"id": 1, "value": "original"}) //nolint:errcheck
			a.InsertRow(ctx, dbName, "items", map[string]any{"id": 2, "value": "data"})     //nolint:errcheck

			// Build a ZIP manually with different data
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)

			sw, _ := zw.Create("schema/items.sql")
			ddl, _ := a.GetTableDDL(ctx, dbName, "items")
			sw.Write([]byte(ddl + ";")) //nolint:errcheck

			dw, _ := zw.Create("data/items.sql")
			// Write different data — 3 rows instead of 2
			for i := 10; i <= 12; i++ {
				fmt.Fprintf(dw, "INSERT INTO %s (%s, %s) VALUES (%d, 'imported_%d');\n", //nolint:errcheck
					quoteIdentifier(f.name, "items"), quoteIdentifier(f.name, "id"), quoteIdentifier(f.name, "value"), i, i)
			}

			mw, _ := zw.Create("metadata.json")
			json.NewEncoder(mw).Encode(ExportMetadata{ //nolint:errcheck
				Database: dbName, Tables: []string{"items"}, Driver: a.DriverName(),
			})
			zw.Close() //nolint:errcheck

			svc := &DBService{ctx: ctx, adapter: a}

			// Import WITH drop
			imported, err := svc.importDatabaseFromBytes(dbName, buf.Bytes(), true)
			if err != nil {
				t.Fatalf("import with drop: %v", err)
			}
			if imported != 1 {
				t.Errorf("expected 1 imported table, got %d", imported)
			}

			// Verify the old data is gone and new data is present
			data, err := a.GetTableData(ctx, dbName, "items", adapter.TableDataOptions{Limit: 100})
			if err != nil {
				t.Fatalf("get data: %v", err)
			}
			if len(data.Rows) != 3 {
				t.Errorf("expected 3 rows after import, got %d", len(data.Rows))
			}
		})
	}
}

func TestSplitStatements(t *testing.T) {
	tests := []struct {
		input    string
		expected int
	}{
		{"SELECT 1; SELECT 2;", 2},
		{"INSERT INTO t VALUES ('a;b'); INSERT INTO t VALUES ('c')", 2},
		{`INSERT INTO t VALUES ("x;y"); SELECT 1`, 2},
		{"", 0},
		{"SELECT 1", 1},
		{"SELECT 1;", 1},
		{";;", 0},
	}

	for _, tc := range tests {
		stmts := splitStatements(tc.input, false)
		if len(stmts) != tc.expected {
			t.Errorf("splitStatements(%q) = %d statements, want %d: %v", tc.input, len(stmts), tc.expected, stmts)
		}
	}
}

// MySQL reads a backslash in a string as an escape, the other engines do not.
// The wrong reading ends the string early and runs stored text as SQL.
func TestSplitStatementsBackslash(t *testing.T) {
	const mysql = `INSERT INTO t VALUES ('C:\\', 'a\'b;c'); SELECT 1`
	if got := splitStatements(mysql, true); len(got) != 2 {
		t.Errorf("MySQL: got %d statements: %q", len(got), got)
	}
	const standard = "INSERT INTO t VALUES ('C:\\', '; DELETE FROM t; \xff'); SELECT 1"
	got := splitStatements(standard, false)
	if len(got) != 2 || got[0]+"; "+got[1] != standard {
		t.Errorf("standard SQL: got %d statements: %q", len(got), got)
	}
}

func containsFile(files []string, name string) bool {
	for _, f := range files {
		if f == name {
			return true
		}
	}
	return false
}

func quoteIdentifier(engine, name string) string {
	if strings.Contains(engine, "mysql") || strings.Contains(engine, "maria") {
		return "`" + name + "`"
	}
	return `"` + name + `"`
}
