package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// ProgressEvent is emitted during export/import to report progress.
type ProgressEvent struct {
	Phase   string `json:"phase"`   // "export-schema", "export-data", "import-schema", "import-data"
	Current int    `json:"current"` // current table index (1-based)
	Total   int    `json:"total"`   // total tables
	Table   string `json:"table"`   // current table name
}

func (s *DBService) emitProgress(phase string, current, total int, table string) {
	emit("db:progress", ProgressEvent{
		Phase: phase, Current: current, Total: total, Table: table,
	})
}

// ExportMetadata is stored as metadata.json inside the ZIP.
type ExportMetadata struct {
	Database   string   `json:"database"`
	Driver     string   `json:"driver"`
	ExportedAt string   `json:"exported_at"`
	Tables     []string `json:"tables"`
	Version    string   `json:"version"`
}

// ExportDatabase creates a ZIP file containing schema and data for all tables,
// opens a save dialog, and writes the file. Returns the saved file path.
func (s *DBService) ExportDatabase(database string) (string, error) {
	if err := s.ensureConnected(); err != nil {
		return "", err
	}

	// List tables
	tables, err := s.adapter.ListTables(s.ctx, database)
	if err != nil {
		return "", fmt.Errorf("list tables: %w", err)
	}

	// Build ZIP in memory
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	tableNames := make([]string, 0, len(tables))
	for _, t := range tables {
		tableNames = append(tableNames, t.Name)
	}
	sort.Strings(tableNames)

	total := len(tableNames)

	// Write schema files
	for i, name := range tableNames {
		s.emitProgress("export-schema", i+1, total, name)
		ddl, err := s.adapter.GetTableDDL(s.ctx, database, name)
		if err != nil {
			return "", fmt.Errorf("get DDL for %s: %w", name, err)
		}
		w, err := zw.Create("schema/" + name + ".sql")
		if err != nil {
			return "", err
		}
		if _, err := io.WriteString(w, ddl+";\n"); err != nil {
			return "", err
		}
	}

	// Write data files
	for i, name := range tableNames {
		s.emitProgress("export-data", i+1, total, name)
		w, err := zw.Create("data/" + name + ".sql")
		if err != nil {
			return "", err
		}
		if err := s.adapter.ExportTableSQL(s.ctx, database, name, w); err != nil {
			return "", fmt.Errorf("export data for %s: %w", name, err)
		}
	}

	// Write metadata
	meta := ExportMetadata{
		Database:   database,
		Driver:     s.adapter.DriverName(),
		ExportedAt: time.Now().Format(time.RFC3339),
		Tables:     tableNames,
		Version:    Version,
	}
	mw, err := zw.Create("metadata.json")
	if err != nil {
		return "", err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(meta); err != nil {
		return "", err
	}

	if err := zw.Close(); err != nil {
		return "", err
	}

	// Open save dialog
	defaultName := database + "_export_" + time.Now().Format("20060102_150405") + ".zip"
	app := application.Get()
	savePath, err := app.Dialog.SaveFileWithOptions(&application.SaveFileDialogOptions{
		Title:    "Export Database",
		Filename: defaultName,
		Filters: []application.FileFilter{
			{DisplayName: "ZIP Files", Pattern: "*.zip"},
		},
		Window: app.Window.Current(),
	}).PromptForSingleSelection()
	if err != nil {
		return "", err
	}
	if savePath == "" {
		return "", nil // user cancelled
	}

	if err := writeExportArchive(savePath, buf.Bytes()); err != nil {
		return "", err
	}

	return savePath, nil
}

// writeExportArchive writes a database export to disk. An export is a full
// copy of the data, so it is written private to the user and an existing file
// is tightened rather than keeping whatever mode it already had.
func writeExportArchive(path string, data []byte) error {
	if err := writePrivateFile(path, data); err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	return nil
}

// ImportDatabase reads a ZIP file (selected via file dialog) and imports
// schema and data into the given database. If dropFirst is true, existing
// tables are dropped before importing.
func (s *DBService) ImportDatabase(database string, dropFirst bool) (int, error) {
	if err := s.ensureConnected(); err != nil {
		return 0, err
	}

	// Open file dialog
	app := application.Get()
	filePath, err := app.Dialog.OpenFileWithOptions(&application.OpenFileDialogOptions{
		CanChooseFiles: true,
		Title:          "Import Database",
		Filters: []application.FileFilter{
			{DisplayName: "ZIP Files", Pattern: "*.zip"},
		},
		Window: app.Window.Current(),
	}).PromptForSingleSelection()
	if err != nil {
		return 0, err
	}
	if filePath == "" {
		return 0, nil // user cancelled
	}

	return s.importDatabaseFromFile(database, filePath, dropFirst)
}

// importDatabaseFromFile performs the actual import from a ZIP file path.
// Separated for testability.
func (s *DBService) importDatabaseFromFile(database, filePath string, dropFirst bool) (int, error) {
	// #nosec G304 -- filePath comes from the desktop file dialog, i.e. a file the user picked
	data, err := os.ReadFile(filePath)
	if err != nil {
		return 0, fmt.Errorf("read file: %w", err)
	}

	return s.importDatabaseFromBytes(database, data, dropFirst)
}

// importDatabaseFromBytes imports from raw ZIP bytes. Used by both the desktop
// dialog flow and integration tests.
func (s *DBService) importDatabaseFromBytes(database string, zipData []byte, dropFirst bool) (int, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return 0, fmt.Errorf("open zip: %w", err)
	}

	// Read metadata if present
	var meta ExportMetadata
	for _, f := range zr.File {
		if f.Name == "metadata.json" {
			rc, err := f.Open()
			if err != nil {
				break
			}
			json.NewDecoder(rc).Decode(&meta) //nolint:errcheck
			rc.Close()                        //nolint:errcheck
			break
		}
	}

	// Collect schema and data files
	schemaFiles := make(map[string]*zip.File)
	dataFiles := make(map[string]*zip.File)
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "schema/") && strings.HasSuffix(f.Name, ".sql") {
			name := strings.TrimSuffix(filepath.Base(f.Name), ".sql")
			schemaFiles[name] = f
		} else if strings.HasPrefix(f.Name, "data/") && strings.HasSuffix(f.Name, ".sql") {
			name := strings.TrimSuffix(filepath.Base(f.Name), ".sql")
			dataFiles[name] = f
		}
	}

	// Determine table order from metadata or schema files
	tableOrder := meta.Tables
	if len(tableOrder) == 0 {
		for name := range schemaFiles {
			tableOrder = append(tableOrder, name)
		}
		sort.Strings(tableOrder)
	}

	// Drop existing tables (in reverse order to handle FK dependencies)
	if dropFirst {
		existing, _ := s.adapter.ListTables(s.ctx, database)
		for i := len(existing) - 1; i >= 0; i-- {
			s.adapter.DropTable(s.ctx, database, existing[i].Name) //nolint:errcheck
		}
	}

	imported := 0
	failedTables := make(map[string]bool)
	var errors []string

	total := len(tableOrder)

	// Execute schema files
	isPostgres := s.adapter.DriverName() == "postgresql"
	isMySQL := s.adapter.DriverName() == "mysql"
	for i, name := range tableOrder {
		s.emitProgress("import-schema", i+1, total, name)
		f, ok := schemaFiles[name]
		if !ok {
			continue
		}
		sqlStr, err := readZipFile(f)
		if err != nil {
			errors = append(errors, fmt.Sprintf("read schema %s: %v", name, err))
			failedTables[name] = true
			continue
		}
		sqlStr = strings.TrimSpace(sqlStr)
		if sqlStr == "" {
			continue
		}
		// Fix PostgreSQL serial columns: replace nextval(...) defaults with SERIAL types
		if isPostgres {
			sqlStr = pgFixSerialColumns(sqlStr)
		}
		tableFailed := false
		for _, stmt := range splitStatements(sqlStr, isMySQL) {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			if _, err := s.adapter.ExecuteQuery(s.ctx, database, stmt); err != nil {
				errors = append(errors, fmt.Sprintf("%s: %v", name, err))
				tableFailed = true
				break
			}
		}
		if tableFailed {
			failedTables[name] = true
		}
	}

	// Execute data files (skip tables whose schema failed)
	for i, name := range tableOrder {
		s.emitProgress("import-data", i+1, total, name)
		if failedTables[name] {
			continue
		}
		f, ok := dataFiles[name]
		if !ok {
			continue
		}
		sqlData, err := readZipFile(f)
		if err != nil {
			errors = append(errors, fmt.Sprintf("read data %s: %v", name, err))
			continue
		}
		sqlData = strings.TrimSpace(sqlData)
		if sqlData == "" {
			imported++
			continue
		}
		dataFailed := false
		for _, stmt := range splitStatements(sqlData, isMySQL) {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" {
				continue
			}
			if _, err := s.adapter.ExecuteQuery(s.ctx, database, stmt); err != nil {
				errors = append(errors, fmt.Sprintf("data %s: %v", name, err))
				dataFailed = true
				break
			}
		}
		if !dataFailed {
			imported++
		}
	}

	if len(errors) > 0 && imported == 0 {
		return 0, fmt.Errorf("import failed: %s", errors[0])
	}
	if len(errors) > 0 {
		return imported, fmt.Errorf("imported %d tables, %d failed: %s", imported, len(errors), strings.Join(errors, "; "))
	}
	return imported, nil
}

func readZipFile(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close() //nolint:errcheck
	data, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// pgFixSerialColumns rewrites PostgreSQL DDL to replace integer columns with
// nextval(...) defaults with the appropriate SERIAL type. This ensures the
// sequence is auto-created when importing into a fresh database.
var nextvalPattern = regexp.MustCompile(`(?i)(\"?\w+\"?\s+)(bigint|integer|smallint|int)(\s+NOT\s+NULL)?\s+DEFAULT\s+nextval\([^)]+\)`)

func pgFixSerialColumns(sql string) string {
	return nextvalPattern.ReplaceAllStringFunc(sql, func(match string) string {
		sub := nextvalPattern.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		colName := sub[1]
		dataType := strings.ToLower(sub[2])
		notNull := sub[3]

		serialType := "SERIAL"
		switch dataType {
		case "bigint":
			serialType = "BIGSERIAL"
		case "smallint":
			serialType = "SMALLSERIAL"
		}
		// SERIAL implies NOT NULL, so we don't need to add it
		_ = notNull
		return colName + serialType
	})
}

// splitStatements splits SQL text on semicolons outside quoted strings.
// backslashEscapes is true for engines that read a backslash inside a string as
// an escape. Getting it wrong ends a string early and runs stored text as SQL.
func splitStatements(sql string, backslashEscapes bool) []string {
	var stmts []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			stmts = append(stmts, s)
		}
	}
	start := 0
	quote := byte(0)
	for i := 0; i < len(sql); i++ {
		switch ch := sql[i]; {
		case ch == '\\' && quote != 0 && quote != '`' && backslashEscapes:
			i++
		case ch == quote && quote != 0 && i+1 < len(sql) && sql[i+1] == quote:
			i++
		case ch == quote:
			quote = 0
		case quote == 0 && (ch == '\'' || ch == '"' || ch == '`'):
			quote = ch
		case quote == 0 && ch == ';':
			add(sql[start:i])
			start = i + 1
		}
	}
	add(sql[start:])
	return stmts
}
