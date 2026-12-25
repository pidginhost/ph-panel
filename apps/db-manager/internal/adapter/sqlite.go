package adapter

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SQLiteAdapter implements DatabaseAdapter for SQLite.
type SQLiteAdapter struct {
	baseAdapter
	filePath string
}

// NewSQLiteAdapter creates a new SQLite adapter.
func NewSQLiteAdapter(filePath string) (*SQLiteAdapter, error) {
	db, err := sql.Open("sqlite", filePath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite supports only one writer at a time

	if err := db.Ping(); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	// Enable foreign keys
	db.Exec("PRAGMA foreign_keys = ON") //nolint:errcheck

	return &SQLiteAdapter{baseAdapter: baseAdapter{db: db}, filePath: filePath}, nil
}

func (a *SQLiteAdapter) Ping(ctx context.Context) error {
	return a.db.PingContext(ctx)
}

func (a *SQLiteAdapter) Close() error {
	return a.db.Close()
}

func (a *SQLiteAdapter) DriverName() string {
	return "sqlite"
}

func (a *SQLiteAdapter) quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// ListDatabases returns a single entry for the SQLite file.
func (a *SQLiteAdapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	return []DatabaseInfo{{
		Name: filepath.Base(a.filePath),
	}}, nil
}

func (a *SQLiteAdapter) ListTables(ctx context.Context, database string) ([]TableInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	// Collect names first to avoid nested queries on a single-connection pool.
	var result []TableInfo
	for rows.Next() {
		var t TableInfo
		if err := rows.Scan(&t.Name); err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() //nolint:errcheck

	// Now enrich with row counts (separate queries).
	for i := range result {
		var count int64
		// #nosec G201 -- the identifier is escaped by quoteIdent; there is no value to parameterise
		countQ := fmt.Sprintf("SELECT COUNT(*) FROM %s", a.quoteIdent(result[i].Name))
		if err := a.db.QueryRowContext(ctx, countQ).Scan(&count); err != nil {
			return nil, fmt.Errorf("count rows in %s: %w", result[i].Name, err)
		}
		result[i].RowCount = count
	}
	return result, nil
}

func (a *SQLiteAdapter) ListViews(ctx context.Context, database string) ([]ViewInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT name, COALESCE(sql, '')
		FROM sqlite_master
		WHERE type = 'view'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list views: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []ViewInfo
	for rows.Next() {
		var v ViewInfo
		if err := rows.Scan(&v.Name, &v.Definition); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (a *SQLiteAdapter) ListColumns(ctx context.Context, database, table string) ([]ColumnInfo, error) {
	rows, err := a.db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", a.quoteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("list columns: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []ColumnInfo
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, pk int
		var defaultVal sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultVal, &pk); err != nil {
			return nil, err
		}
		col := ColumnInfo{
			Name:            name,
			DataType:        dataType,
			Nullable:        notNull == 0,
			IsPrimaryKey:    pk > 0,
			OrdinalPosition: cid + 1,
		}
		if defaultVal.Valid {
			col.DefaultValue = &defaultVal.String
		}
		// Check for autoincrement (INTEGER PRIMARY KEY is auto-increment in SQLite)
		if pk > 0 && strings.ToUpper(dataType) == "INTEGER" {
			col.IsAutoIncrement = true
		}
		result = append(result, col)
	}
	return result, rows.Err()
}

func (a *SQLiteAdapter) ListIndexes(ctx context.Context, database, table string) ([]IndexInfo, error) {
	rows, err := a.db.QueryContext(ctx, fmt.Sprintf("PRAGMA index_list(%s)", a.quoteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("list indexes: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	// Collect indexes first, then enrich with columns (avoid nested queries on single-conn pool).
	var result []IndexInfo
	for rows.Next() {
		var seq int
		var name, origin string
		var unique, partial int
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			return nil, err
		}
		result = append(result, IndexInfo{
			Name:     name,
			IsUnique: unique == 1,
			Type:     "BTREE",
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() //nolint:errcheck

	// Enrich each index with its column list.
	for i := range result {
		colRows, err := a.db.QueryContext(ctx, fmt.Sprintf("PRAGMA index_info(%s)", a.quoteIdent(result[i].Name)))
		if err != nil {
			continue
		}
		for colRows.Next() {
			var seqno, cid int
			var colName string
			if err := colRows.Scan(&seqno, &cid, &colName); err != nil {
				break
			}
			result[i].Columns = append(result[i].Columns, colName)
		}
		colRows.Close() //nolint:errcheck
	}
	return result, nil
}

func (a *SQLiteAdapter) ListForeignKeys(ctx context.Context, database, table string) ([]ForeignKeyInfo, error) {
	rows, err := a.db.QueryContext(ctx, fmt.Sprintf("PRAGMA foreign_key_list(%s)", a.quoteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("list foreign keys: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	fkMap := make(map[int]*ForeignKeyInfo)
	var order []int

	for rows.Next() {
		var id, seq int
		var refTable, from, to, onUpdate, onDelete, match string
		if err := rows.Scan(&id, &seq, &refTable, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			return nil, err
		}
		if fk, ok := fkMap[id]; ok {
			fk.Columns = append(fk.Columns, from)
			fk.RefColumns = append(fk.RefColumns, to)
		} else {
			fkMap[id] = &ForeignKeyInfo{
				Name:       fmt.Sprintf("fk_%s_%d", table, id),
				Columns:    []string{from},
				RefTable:   refTable,
				RefColumns: []string{to},
				OnDelete:   onDelete,
				OnUpdate:   onUpdate,
			}
			order = append(order, id)
		}
	}

	result := make([]ForeignKeyInfo, 0, len(order))
	for _, id := range order {
		result = append(result, *fkMap[id])
	}
	return result, rows.Err()
}

// ListRoutines returns an empty list — SQLite has no stored procedures.
func (a *SQLiteAdapter) ListRoutines(ctx context.Context, database string) ([]RoutineInfo, error) {
	return []RoutineInfo{}, nil
}

func (a *SQLiteAdapter) getPrimaryKeyColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", a.quoteIdent(table)))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var cols []string
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, pk int
		var defaultVal sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultVal, &pk); err != nil {
			return nil, err
		}
		if pk > 0 {
			cols = append(cols, name)
		}
	}
	return cols, rows.Err()
}

func (a *SQLiteAdapter) GetTableData(ctx context.Context, database, table string, opts TableDataOptions) (*TableDataResult, error) {
	if opts.Limit <= 0 {
		opts.Limit = 100
	}

	pkCols, err := a.getPrimaryKeyColumns(ctx, table)
	if err != nil {
		return nil, fmt.Errorf("get pk columns: %w", err)
	}

	// Count
	// #nosec G201 -- the identifier is escaped by quoteIdent; there is no value to parameterise
	countQ := fmt.Sprintf("SELECT COUNT(*) FROM %s", a.quoteIdent(table))
	var total int64
	if err := a.db.QueryRowContext(ctx, countQ).Scan(&total); err != nil {
		return nil, fmt.Errorf("count rows: %w", err)
	}

	// Data
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("SELECT * FROM %s", a.quoteIdent(table))
	if opts.SortBy != "" {
		query += fmt.Sprintf(" ORDER BY %s %s", a.quoteIdent(opts.SortBy), validSortDir(opts.SortDir))
	}
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", opts.Limit, opts.Offset)

	rows, err := a.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("get table data: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	columns, rowData, err := scanQueryRows(rows)
	if err != nil {
		return nil, err
	}
	if rowData == nil {
		rowData = []map[string]any{}
	}

	return &TableDataResult{
		Columns: columns, Rows: rowData,
		TotalRows: total, PrimaryKeyColumns: pkCols,
	}, nil
}

func (a *SQLiteAdapter) UpdateRow(ctx context.Context, database, table string, primaryKey map[string]any, changes map[string]any) error {
	if len(primaryKey) == 0 {
		return fmt.Errorf("primary key required for update")
	}
	setClauses := make([]string, 0, len(changes))
	params := make([]any, 0, len(changes)+len(primaryKey))
	for col, val := range changes {
		setClauses = append(setClauses, a.quoteIdent(col)+" = ?")
		params = append(params, val)
	}
	whereClause, whereParams := buildWhereFromPK(primaryKey, a.quoteIdent)
	params = append(params, whereParams...)

	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s",
		a.quoteIdent(table), strings.Join(setClauses, ", "), whereClause)
	_, err := a.db.ExecContext(ctx, query, params...)
	return err
}

func (a *SQLiteAdapter) InsertRow(ctx context.Context, database, table string, values map[string]any) error {
	cols := make([]string, 0, len(values))
	placeholders := make([]string, 0, len(values))
	params := make([]any, 0, len(values))
	for col, val := range values {
		cols = append(cols, a.quoteIdent(col))
		placeholders = append(placeholders, "?")
		params = append(params, val)
	}
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		a.quoteIdent(table), strings.Join(cols, ", "), strings.Join(placeholders, ", "))
	_, err := a.db.ExecContext(ctx, query, params...)
	return err
}

func (a *SQLiteAdapter) DeleteRows(ctx context.Context, database, table string, primaryKeys []map[string]any) error {
	for _, pk := range primaryKeys {
		whereClause, params := buildWhereFromPK(pk, a.quoteIdent)
		// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
		query := fmt.Sprintf("DELETE FROM %s WHERE %s", a.quoteIdent(table), whereClause)
		if _, err := a.db.ExecContext(ctx, query, params...); err != nil {
			return fmt.Errorf("delete row: %w", err)
		}
	}
	return nil
}

func (a *SQLiteAdapter) ExecuteQuery(ctx context.Context, database, sqlStr string) (*QueryResult, error) {
	start := time.Now()
	if isSelectQuery(sqlStr) {
		rows, err := a.db.QueryContext(ctx, sqlStr)
		if err != nil {
			return nil, fmt.Errorf("query: %w", err)
		}
		defer rows.Close() //nolint:errcheck
		columns, rowData, err := scanQueryRows(rows)
		if err != nil {
			return nil, err
		}
		if rowData == nil {
			rowData = []map[string]any{}
		}
		return &QueryResult{
			Columns: columns, Rows: rowData,
			RowsAffected: int64(len(rowData)), ExecutionTime: time.Since(start).Milliseconds(), IsSelect: true,
		}, nil
	}
	result, err := a.db.ExecContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}
	affected, _ := result.RowsAffected()
	return &QueryResult{
		RowsAffected: affected, ExecutionTime: time.Since(start).Milliseconds(), IsSelect: false,
	}, nil
}

func (a *SQLiteAdapter) ListSlowQueries(_ context.Context, _ string, _ int) ([]SlowQueryInfo, error) {
	return []SlowQueryInfo{}, nil
}

func (a *SQLiteAdapter) CreateDatabase(ctx context.Context, name, charset, collation string) error {
	return fmt.Errorf("SQLite does not support CREATE DATABASE — create a new file instead")
}

func (a *SQLiteAdapter) DropDatabase(ctx context.Context, name string) error {
	return fmt.Errorf("SQLite does not support DROP DATABASE — delete the file instead")
}

func (a *SQLiteAdapter) CreateTable(ctx context.Context, database string, def TableDefinition) error {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (\n", a.quoteIdent(def.Name))

	for i, col := range def.Columns {
		b.WriteString("  " + a.quoteIdent(col.Name) + " " + col.DataType)
		if !col.Nullable {
			b.WriteString(" NOT NULL")
		}
		if col.DefaultValue != nil {
			b.WriteString(" DEFAULT " + *col.DefaultValue)
		}
		// SQLite: INTEGER PRIMARY KEY is automatically AUTOINCREMENT
		// No explicit AUTOINCREMENT keyword needed
		if i < len(def.Columns)-1 || len(def.PrimaryKey) > 0 || len(def.ForeignKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	if len(def.PrimaryKey) > 0 {
		quotedPK := make([]string, len(def.PrimaryKey))
		for i, c := range def.PrimaryKey {
			quotedPK[i] = a.quoteIdent(c)
		}
		fmt.Fprintf(&b, "  PRIMARY KEY (%s)", strings.Join(quotedPK, ", "))
		if len(def.ForeignKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	for i, fk := range def.ForeignKeys {
		quotedCols := make([]string, len(fk.Columns))
		for j, c := range fk.Columns {
			quotedCols[j] = a.quoteIdent(c)
		}
		quotedRefCols := make([]string, len(fk.RefColumns))
		for j, c := range fk.RefColumns {
			quotedRefCols[j] = a.quoteIdent(c)
		}
		fmt.Fprintf(&b, "  FOREIGN KEY (%s) REFERENCES %s (%s)",
			strings.Join(quotedCols, ", "), a.quoteIdent(fk.RefTable), strings.Join(quotedRefCols, ", "))
		if fk.OnDelete != "" {
			b.WriteString(" ON DELETE " + fk.OnDelete)
		}
		if fk.OnUpdate != "" {
			b.WriteString(" ON UPDATE " + fk.OnUpdate)
		}
		if i < len(def.ForeignKeys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	b.WriteString(")")

	_, err := a.db.ExecContext(ctx, b.String())
	return err
}

func (a *SQLiteAdapter) AlterTable(ctx context.Context, database, table string, changes []AlterChange) error {
	for _, change := range changes {
		var query string
		prefix := fmt.Sprintf("ALTER TABLE %s", a.quoteIdent(table))
		switch change.Type {
		case "add_column":
			if change.Column == nil {
				continue
			}
			colDef := a.quoteIdent(change.Column.Name) + " " + change.Column.DataType
			if !change.Column.Nullable {
				colDef += " NOT NULL"
			}
			if change.Column.DefaultValue != nil {
				colDef += " DEFAULT " + *change.Column.DefaultValue
			}
			query = prefix + " ADD COLUMN " + colDef
		case "drop_column":
			if change.OldName == "" {
				continue
			}
			query = prefix + " DROP COLUMN " + a.quoteIdent(change.OldName)
		case "rename_column":
			if change.OldName == "" || change.NewName == "" {
				continue
			}
			query = prefix + fmt.Sprintf(" RENAME COLUMN %s TO %s", a.quoteIdent(change.OldName), a.quoteIdent(change.NewName))
		default:
			return fmt.Errorf("SQLite does not support alter operation: %s", change.Type)
		}
		if _, err := a.db.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("alter table (%s): %w", change.Type, err)
		}
	}
	return nil
}

func (a *SQLiteAdapter) DropTable(ctx context.Context, database, table string) error {
	_, err := a.db.ExecContext(ctx, "DROP TABLE "+a.quoteIdent(table))
	return err
}

func (a *SQLiteAdapter) CreateIndex(ctx context.Context, database, table string, def IndexDefinition) error {
	quotedCols := make([]string, len(def.Columns))
	for i, c := range def.Columns {
		quotedCols[i] = a.quoteIdent(c)
	}
	unique := ""
	if def.IsUnique {
		unique = "UNIQUE "
	}
	query := fmt.Sprintf("CREATE %sINDEX %s ON %s (%s)",
		unique, a.quoteIdent(def.Name), a.quoteIdent(table), strings.Join(quotedCols, ", "))
	_, err := a.db.ExecContext(ctx, query)
	return err
}

func (a *SQLiteAdapter) DropIndex(ctx context.Context, database, table, indexName string) error {
	_, err := a.db.ExecContext(ctx, "DROP INDEX "+a.quoteIdent(indexName))
	return err
}

func (a *SQLiteAdapter) ExportTableCSV(ctx context.Context, database, table string, w io.Writer) error {
	query := fmt.Sprintf("SELECT * FROM %s", a.quoteIdent(table))
	return exportCSV(ctx, a.db, query, w)
}

func (a *SQLiteAdapter) ExportTableSQL(ctx context.Context, database, table string, w io.Writer) error {
	cols, err := a.ListColumns(ctx, database, table)
	if err != nil {
		return err
	}
	// SQLite writes its own literals: the driver would reformat date columns
	// and hide whether a value is stored as text or as a blob.
	quoted := make([]string, len(cols))
	for i, c := range cols {
		// quote() stops at the first NUL in text. Quote the underlying bytes
		// in that case and restore the storage class on import.
		quoted[i] = fmt.Sprintf(`CASE WHEN typeof(%[1]s) = 'text' AND instr(%[1]s, char(0)) > 0
			THEN 'CAST(' || quote(CAST(%[1]s AS BLOB)) || ' AS TEXT)'
			ELSE quote(%[1]s) END AS %[1]s`, a.quoteIdent(c.Name))
	}
	query := fmt.Sprintf("SELECT %s FROM %s", strings.Join(quoted, ", "), a.quoteIdent(table))
	literal := func(v any, _ string) string { return fmt.Sprint(v) }
	return exportInsertStatements(ctx, a.db, query, table, a.quoteIdent, literal, w)
}

func (a *SQLiteAdapter) GetTableDDL(ctx context.Context, database, table string) (string, error) {
	var ddl string
	err := a.db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&ddl)
	if err != nil {
		return "", fmt.Errorf("get table DDL: %w", err)
	}
	return ddl, nil
}

func (a *SQLiteAdapter) GetServerInfo(ctx context.Context) (*ServerInfo, error) {
	info := &ServerInfo{Engine: "sqlite"}
	a.db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&info.Version) //nolint:errcheck
	return info, nil
}

func (a *SQLiteAdapter) SupportsExtensions() bool { return false }
func (a *SQLiteAdapter) ListExtensions(_ context.Context, _ string) ([]ExtensionInfo, error) {
	return nil, nil
}
func (a *SQLiteAdapter) EnableExtension(_ context.Context, _, _ string) error {
	return fmt.Errorf("extensions not supported")
}
func (a *SQLiteAdapter) DisableExtension(_ context.Context, _, _ string) error {
	return fmt.Errorf("extensions not supported")
}
