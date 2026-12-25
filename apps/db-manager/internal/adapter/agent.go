// Package adapter — agent.go implements DatabaseAdapter as an HTTP
// client of the panel's /api/account/agent-databases proxy. The
// panel forwards each call to the tenant's agent over the existing
// mTLS channel; the agent runs the SQL using credentials it already
// has cached in DesiredState.
//
// The adapter prefers typed proxy endpoints for schema/data reads
// and keeps guarded SQL fallbacks for rolling upgrades. Focused table
// index, row mutation, DDL, and export operations are still routed
// through guarded SQL builders.
package adapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// AgentAdapter implements DatabaseAdapter by proxying SQL through
// the panel's /api/account/agent-databases endpoints.
type AgentAdapter struct {
	panelURL string
	token    string
	database string
	httpc    *http.Client

	mu       sync.Mutex
	dialects map[string]sqlDialect // per database, guarded by mu
}

// NewAgentAdapter builds an adapter from the panel-issued bootstrap
// credentials.
func NewAgentAdapter(panelURL, token, database string) (*AgentAdapter, error) {
	if panelURL == "" {
		return nil, fmt.Errorf("agent db adapter: panel_url is required")
	}
	if token == "" {
		return nil, fmt.Errorf("agent db adapter: api_token is required")
	}
	return &AgentAdapter{
		panelURL: strings.TrimRight(panelURL, "/"),
		token:    token,
		database: database,
		httpc:    &http.Client{Timeout: 90 * time.Second},
		dialects: make(map[string]sqlDialect),
	}, nil
}

// ErrAgentNotImplemented marks DatabaseAdapter methods that are not available
// through the agent backend.
var ErrAgentNotImplemented = errors.New("not implemented for agent backend")

// ErrPanelUnauthorized reports that the panel rejected the session's access
// token. Core mints that token at launch with a short lifetime, so this is
// the normal end of a web session, not a server fault.
var ErrPanelUnauthorized = errors.New("panel rejected the session token")

// Ping does a lightweight check.
func (a *AgentAdapter) Ping(ctx context.Context) error {
	if a.database == "" {
		_, err := a.callList(ctx)
		return err
	}
	_, err := a.runQuery(ctx, a.database, "SELECT 1")
	return err
}

// Close is a no-op for the HTTP adapter.
func (a *AgentAdapter) Close() error { return nil }

// DriverName returns "agent".
func (a *AgentAdapter) DriverName() string { return "agent" }

// ListDatabases returns the tenant's owned databases.
func (a *AgentAdapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	items, err := a.callList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(items))
	for _, item := range items {
		out = append(out, DatabaseInfo{Name: item.Name})
	}
	return out, nil
}

// ListTables prefers the native typed proxy and falls back to SQL introspection.
func (a *AgentAdapter) ListTables(ctx context.Context, database string) ([]TableInfo, error) {
	var native struct {
		Tables []TableInfo `json:"tables"`
	}
	if err := a.postNative(ctx, "tables", map[string]any{"database": database}, &native); err != nil {
		if !isMissingAgentDBEndpoint(err) {
			return nil, err
		}
	} else {
		return native.Tables, nil
	}

	res, err := a.runQuery(ctx, database, "SHOW TABLES")
	if errors.Is(err, ErrPanelUnauthorized) {
		return nil, err
	}
	if err != nil {
		res, err = a.runQuery(ctx, database, "SELECT tablename FROM pg_tables WHERE schemaname = 'public'")
		if err != nil {
			return nil, err
		}
	}
	out := make([]TableInfo, 0, len(res.Rows))
	for _, r := range res.Rows {
		if len(r) == 0 {
			continue
		}
		if name, ok := r[0].(string); ok && name != "" {
			out = append(out, TableInfo{Name: name})
		}
	}
	return out, nil
}

// ListViews is best-effort: empty on failure, except when the panel rejects
// the session token, which must still reach the SPA as a 401.
func (a *AgentAdapter) ListViews(ctx context.Context, database string) ([]ViewInfo, error) {
	res, err := a.runQuery(ctx, database, "SHOW FULL TABLES WHERE Table_type = 'VIEW'")
	if errors.Is(err, ErrPanelUnauthorized) {
		return nil, err
	}
	if err != nil {
		return []ViewInfo{}, nil //nolint:nilerr // best-effort: empty list when SHOW TABLES isn't supported on the target engine
	}
	out := make([]ViewInfo, 0, len(res.Rows))
	for _, r := range res.Rows {
		if len(r) == 0 {
			continue
		}
		if name, ok := r[0].(string); ok {
			out = append(out, ViewInfo{Name: name})
		}
	}
	return out, nil
}

// ListColumns prefers the native typed proxy and falls back to information_schema.
func (a *AgentAdapter) ListColumns(ctx context.Context, database, table string) ([]ColumnInfo, error) {
	var native struct {
		Columns []ColumnInfo `json:"columns"`
	}
	if err := a.postNative(ctx, "columns", map[string]any{"database": database, "table": table}, &native); err != nil {
		if !isMissingAgentDBEndpoint(err) {
			return nil, err
		}
	} else {
		return native.Columns, nil
	}

	d, err := a.dialect(ctx, database)
	if err != nil {
		return nil, err
	}
	if !d.postgres && strings.ContainsAny(database+table, "'`\\") {
		return nil, errors.New("unsupported database or table name")
	}
	sql := "SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT, COLUMN_KEY, EXTRA, CHARACTER_MAXIMUM_LENGTH, ORDINAL_POSITION FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = " + sqlLiteral(database) + " AND TABLE_NAME = " + sqlLiteral(table) + " ORDER BY ORDINAL_POSITION"
	if d.postgres {
		sql = strings.Join([]string{
			"SELECT c.column_name, c.data_type, c.is_nullable, c.column_default,",
			"CASE WHEN EXISTS (SELECT 1 FROM information_schema.key_column_usage k",
			"JOIN information_schema.table_constraints t USING (constraint_schema, constraint_name, table_schema, table_name)",
			"WHERE t.constraint_type = 'PRIMARY KEY' AND k.table_schema = c.table_schema",
			"AND k.table_name = c.table_name AND k.column_name = c.column_name) THEN 'PRI' ELSE '' END,",
			"CASE WHEN c.is_identity = 'YES' OR c.column_default LIKE 'nextval(%' THEN 'auto_increment' ELSE '' END,",
			"c.character_maximum_length, c.ordinal_position FROM information_schema.columns c",
			"WHERE c.table_schema = 'public' AND c.table_name = " + sqlLiteral(table),
			"ORDER BY c.ordinal_position",
		}, " ")
	}
	res, err := a.runQuery(ctx, database, sql)
	if err != nil {
		return nil, err
	}
	out := make([]ColumnInfo, 0, len(res.Rows))
	for _, r := range res.Rows {
		if len(r) < 8 {
			continue
		}
		col := ColumnInfo{
			Name:            asString(r[0]),
			DataType:        asString(r[1]),
			Nullable:        strings.EqualFold(asString(r[2]), "YES"),
			IsPrimaryKey:    strings.EqualFold(asString(r[4]), "PRI"),
			IsAutoIncrement: strings.Contains(strings.ToLower(asString(r[5])), "auto_increment"),
			OrdinalPosition: asInt(r[7]),
		}
		if d, ok := r[3].(string); ok && d != "" {
			col.DefaultValue = &d
		}
		out = append(out, col)
	}
	return out, nil
}

// ListIndexes reads index metadata through information_schema on MySQL and
// MariaDB, and through the catalog on PostgreSQL.
func (a *AgentAdapter) ListIndexes(ctx context.Context, database, table string) ([]IndexInfo, error) {
	sql := strings.Join([]string{
		"SELECT INDEX_NAME, COLUMN_NAME, NON_UNIQUE, IFNULL(INDEX_TYPE, 'BTREE')",
		"FROM INFORMATION_SCHEMA.STATISTICS",
		"WHERE TABLE_SCHEMA = " + sqlLiteral(database) + " AND TABLE_NAME = " + sqlLiteral(table),
		"ORDER BY INDEX_NAME, SEQ_IN_INDEX",
	}, " ")
	d, err := a.dialect(ctx, database)
	if err != nil {
		return nil, err
	}
	if d.postgres {
		sql = strings.Join([]string{
			"SELECT i.relname, a.attname, CASE WHEN ix.indisunique THEN 0 ELSE 1 END, upper(am.amname)",
			"FROM pg_index ix JOIN pg_class i ON i.oid = ix.indexrelid JOIN pg_class t ON t.oid = ix.indrelid",
			"JOIN pg_am am ON am.oid = i.relam",
			"JOIN LATERAL unnest(ix.indkey) WITH ORDINALITY AS k(attnum, n) ON k.n <= ix.indnkeyatts",
			"JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum",
			"WHERE t.relname = " + sqlLiteral(table) + " AND pg_table_is_visible(t.oid)",
			"ORDER BY i.relname, k.n",
		}, " ")
	}
	res, err := a.runQuery(ctx, database, sql)
	if err != nil {
		return nil, err
	}
	indexMap := make(map[string]*IndexInfo)
	order := make([]string, 0)
	for _, row := range res.Rows {
		if len(row) < 4 {
			continue
		}
		name := asString(row[0])
		column := asString(row[1])
		if name == "" || column == "" {
			continue
		}
		if idx, ok := indexMap[name]; ok {
			idx.Columns = append(idx.Columns, column)
			continue
		}
		indexMap[name] = &IndexInfo{
			Name:     name,
			Columns:  []string{column},
			IsUnique: asInt(row[2]) == 0,
			Type:     asString(row[3]),
		}
		order = append(order, name)
	}
	out := make([]IndexInfo, 0, len(order))
	for _, name := range order {
		out = append(out, *indexMap[name])
	}
	return out, nil
}

func (a *AgentAdapter) ListForeignKeys(_ context.Context, _ string, _ string) ([]ForeignKeyInfo, error) {
	return []ForeignKeyInfo{}, nil
}

func (a *AgentAdapter) ListRoutines(_ context.Context, _ string) ([]RoutineInfo, error) {
	return []RoutineInfo{}, nil
}

// GetTableData prefers the native typed proxy and falls back to guarded SELECT.
func (a *AgentAdapter) GetTableData(ctx context.Context, database, table string, opts TableDataOptions) (*TableDataResult, error) {
	var native struct {
		Columns           []string `json:"columns"`
		Rows              [][]any  `json:"rows"`
		TotalRows         int64    `json:"total_rows"`
		PrimaryKeyColumns []string `json:"primary_key_columns"`
	}
	if err := a.postNative(ctx, "table-data", map[string]any{
		"database": database,
		"table":    table,
		"offset":   opts.Offset,
		"limit":    opts.Limit,
		"sort_by":  opts.SortBy,
		"sort_dir": opts.SortDir,
		"filters":  opts.Filters,
	}, &native); err != nil {
		if !isMissingAgentDBEndpoint(err) {
			return nil, err
		}
	} else {
		cols := make([]ColumnMeta, len(native.Columns))
		for i, name := range native.Columns {
			cols[i] = ColumnMeta{Name: name}
		}
		// A partial composite key would target more than the displayed row.
		for _, key := range native.PrimaryKeyColumns {
			if !slices.Contains(native.Columns, key) {
				return nil, fmt.Errorf("missing primary key column %q", key)
			}
		}
		rows := make([]map[string]any, 0, len(native.Rows))
		for _, row := range native.Rows {
			if len(row) != len(native.Columns) {
				return nil, errors.New("unexpected column count in table data")
			}
			m := make(map[string]any, len(native.Columns))
			for i, name := range native.Columns {
				m[name] = row[i]
			}
			rows = append(rows, m)
		}
		return &TableDataResult{
			Columns:           cols,
			Rows:              rows,
			TotalRows:         native.TotalRows,
			PrimaryKeyColumns: native.PrimaryKeyColumns,
		}, nil
	}

	d, err := a.dialect(ctx, database)
	if err != nil {
		return nil, err
	}
	tableSQL := d.wrapIdent(table)
	sql := "SELECT * FROM " + tableSQL
	if opts.SortBy != "" {
		dir := "ASC"
		if strings.EqualFold(opts.SortDir, "desc") {
			dir = "DESC"
		}
		sql += " ORDER BY " + d.wrapIdent(opts.SortBy) + " " + dir
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	sql += fmt.Sprintf(" LIMIT %d OFFSET %d", limit, opts.Offset)

	res, err := a.runQuery(ctx, database, sql)
	if err != nil {
		return nil, err
	}
	cols := make([]ColumnMeta, len(res.Columns))
	for i, c := range res.Columns {
		cols[i] = ColumnMeta{Name: c}
	}
	rows := make([]map[string]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		m := make(map[string]any, len(res.Columns))
		for i, name := range res.Columns {
			if i < len(r) {
				m[name] = r[i]
			}
		}
		rows = append(rows, m)
	}
	var total int64
	cnt, err := a.runQuery(ctx, database, "SELECT COUNT(*) FROM "+tableSQL)
	if errors.Is(err, ErrPanelUnauthorized) {
		return nil, err
	}
	if err == nil {
		if len(cnt.Rows) > 0 && len(cnt.Rows[0]) > 0 {
			total = int64(asInt(cnt.Rows[0][0]))
		}
	}
	return &TableDataResult{
		Columns:   cols,
		Rows:      rows,
		TotalRows: total,
	}, nil
}

func (a *AgentAdapter) UpdateRow(ctx context.Context, database, table string, primaryKey map[string]any, changes map[string]any) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	setSQL, err := d.assignments(changes)
	if err != nil {
		return err
	}
	whereSQL, err := d.predicate(primaryKey)
	if err != nil {
		return err
	}
	_, err = a.runQuery(ctx, database, "UPDATE "+tableSQL+" SET "+strings.Join(setSQL, ", ")+" WHERE "+whereSQL)
	return err
}

func (a *AgentAdapter) InsertRow(ctx context.Context, database, table string, values map[string]any) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	if len(values) == 0 {
		return fmt.Errorf("insert row: at least one value is required")
	}
	keys := sortedMapKeys(values)
	cols := make([]string, 0, len(keys))
	vals := make([]string, 0, len(keys))
	for _, key := range keys {
		col, err := d.quoteIdent(key)
		if err != nil {
			return err
		}
		cols = append(cols, col)
		vals = append(vals, sqlLiteral(values[key]))
	}
	_, err = a.runQuery(ctx, database, "INSERT INTO "+tableSQL+" ("+strings.Join(cols, ", ")+") VALUES ("+strings.Join(vals, ", ")+")")
	return err
}

func (a *AgentAdapter) DeleteRows(ctx context.Context, database, table string, keys []map[string]any) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("delete rows: at least one primary-key predicate is required")
	}
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		p, err := d.predicate(key)
		if err != nil {
			return err
		}
		parts = append(parts, "("+p+")")
	}
	_, err = a.runQuery(ctx, database, "DELETE FROM "+tableSQL+" WHERE "+strings.Join(parts, " OR "))
	return err
}

// ExecuteQuery runs arbitrary SQL via the proxy.
func (a *AgentAdapter) ExecuteQuery(ctx context.Context, database, sql string) (*QueryResult, error) {
	start := time.Now()
	res, err := a.runQuery(ctx, database, sql)
	if err != nil {
		return nil, err
	}
	cols := make([]ColumnMeta, len(res.Columns))
	for i, c := range res.Columns {
		cols[i] = ColumnMeta{Name: c}
	}
	rows := make([]map[string]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		m := make(map[string]any, len(res.Columns))
		for i, name := range res.Columns {
			if i < len(r) {
				m[name] = r[i]
			}
		}
		rows = append(rows, m)
	}
	return &QueryResult{
		Columns:       cols,
		Rows:          rows,
		RowsAffected:  res.AffectedRows,
		ExecutionTime: time.Since(start).Milliseconds(),
		IsSelect:      len(res.Columns) > 0,
	}, nil
}

func (a *AgentAdapter) ListSlowQueries(ctx context.Context, database string, limit int) ([]SlowQueryInfo, error) {
	var native struct {
		SlowQueries []SlowQueryInfo `json:"slow_queries"`
	}
	if err := a.postNative(ctx, "slow-queries", map[string]any{
		"database": database,
		"limit":    clampSlowQueryLimit(limit),
	}, &native); err != nil {
		if isMissingAgentDBEndpoint(err) {
			return []SlowQueryInfo{}, nil
		}
		return nil, err
	}
	return native.SlowQueries, nil
}

func (a *AgentAdapter) CreateDatabase(_ context.Context, _, _, _ string) error {
	return ErrAgentNotImplemented
}
func (a *AgentAdapter) DropDatabase(_ context.Context, _ string) error {
	return ErrAgentNotImplemented
}
func (a *AgentAdapter) CreateTable(ctx context.Context, database string, def TableDefinition) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(def.Name)
	if err != nil {
		return err
	}
	if len(def.Columns) == 0 {
		return fmt.Errorf("create table: at least one column is required")
	}
	defs := make([]string, 0, len(def.Columns)+len(def.PrimaryKey)+len(def.Indexes)+len(def.ForeignKeys))
	for _, col := range def.Columns {
		colDef, err := d.buildAgentColumnDef(col)
		if err != nil {
			return err
		}
		defs = append(defs, "  "+colDef)
	}
	if len(def.PrimaryKey) > 0 {
		cols, err := d.quoteIdentList(def.PrimaryKey)
		if err != nil {
			return err
		}
		defs = append(defs, "  PRIMARY KEY ("+strings.Join(cols, ", ")+")")
	}
	var after []string // PostgreSQL has no inline indexes or comments
	for _, idx := range def.Indexes {
		if d.postgres {
			idxSQL, err := d.createIndex(tableSQL, idx)
			if err != nil {
				return err
			}
			after = append(after, idxSQL)
			continue
		}
		idxSQL, err := d.buildAgentInlineIndex(idx)
		if err != nil {
			return err
		}
		defs = append(defs, "  "+idxSQL)
	}
	for _, fk := range def.ForeignKeys {
		fkSQL, err := d.buildAgentForeignKey(fk)
		if err != nil {
			return err
		}
		defs = append(defs, "  "+fkSQL)
	}
	var b strings.Builder
	b.WriteString("CREATE TABLE " + tableSQL + " (\n")
	b.WriteString(strings.Join(defs, ",\n"))
	b.WriteString("\n)")
	if d.postgres {
		// Engine, charset and collation are MySQL table options.
		if def.Comment != "" {
			after = append(after, "COMMENT ON TABLE "+tableSQL+" IS "+sqlLiteral(def.Comment))
		}
		for _, col := range def.Columns {
			comment, err := d.columnComment(tableSQL, col)
			if err != nil {
				return err
			}
			after = append(after, comment...)
		}
		_, err = a.runQuery(ctx, database, strings.Join(append([]string{b.String()}, after...), ";\n"))
		return err
	}
	if def.Engine != "" {
		token, err := safeSQLOption("engine", def.Engine)
		if err != nil {
			return err
		}
		b.WriteString(" ENGINE=" + token)
	}
	if def.Charset != "" {
		token, err := safeSQLOption("charset", def.Charset)
		if err != nil {
			return err
		}
		b.WriteString(" DEFAULT CHARSET=" + token)
	}
	if def.Collation != "" {
		token, err := safeSQLOption("collation", def.Collation)
		if err != nil {
			return err
		}
		b.WriteString(" COLLATE=" + token)
	}
	if def.Comment != "" {
		b.WriteString(" COMMENT=" + sqlLiteral(def.Comment))
	}
	_, err = a.runQuery(ctx, database, b.String())
	return err
}

func (a *AgentAdapter) AlterTable(ctx context.Context, database, table string, changes []AlterChange) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	for _, change := range changes {
		prefix := "ALTER TABLE " + tableSQL
		var query string
		switch change.Type {
		case "add_column":
			if change.Column == nil {
				return fmt.Errorf("alter table add_column: column definition is required")
			}
			colDef, err := d.buildAgentColumnDef(*change.Column)
			if err != nil {
				return err
			}
			comment, err := d.columnComment(tableSQL, *change.Column)
			if err != nil {
				return err
			}
			query = strings.Join(append([]string{prefix + " ADD COLUMN " + colDef}, comment...), ";\n")
		case "modify_column":
			if change.Column == nil {
				return fmt.Errorf("alter table modify_column: column definition is required")
			}
			if d.postgres {
				if query, err = d.alterColumn(tableSQL, *change.Column); err != nil {
					return err
				}
				break
			}
			colDef, err := d.buildAgentColumnDef(*change.Column)
			if err != nil {
				return err
			}
			query = prefix + " MODIFY COLUMN " + colDef
		case "drop_column":
			colSQL, err := d.quoteIdent(change.OldName)
			if err != nil {
				return err
			}
			query = prefix + " DROP COLUMN " + colSQL
		case "rename_column":
			if d.postgres && change.NewName != "" {
				names, err := d.quoteIdentList([]string{change.OldName, change.NewName})
				if err != nil {
					return err
				}
				query = prefix + " RENAME COLUMN " + names[0] + " TO " + names[1]
				break
			}
			if d.postgres {
				return fmt.Errorf("alter table rename_column: new name is required")
			}
			if change.Column == nil {
				return fmt.Errorf("alter table rename_column: column definition is required")
			}
			oldSQL, err := d.quoteIdent(change.OldName)
			if err != nil {
				return err
			}
			colDef, err := d.buildAgentColumnDef(*change.Column)
			if err != nil {
				return err
			}
			query = prefix + " CHANGE " + oldSQL + " " + colDef
		case "add_index":
			if change.Index == nil {
				return fmt.Errorf("alter table add_index: index definition is required")
			}
			if d.postgres {
				if query, err = d.createIndex(tableSQL, *change.Index); err != nil {
					return err
				}
				break
			}
			idxSQL, err := d.buildAgentInlineIndex(*change.Index)
			if err != nil {
				return err
			}
			query = prefix + " ADD " + idxSQL
		case "drop_index":
			idxSQL, err := d.quoteIdent(change.OldName)
			if err != nil {
				return err
			}
			query = prefix + " DROP INDEX " + idxSQL
			if d.postgres {
				query = "DROP INDEX " + idxSQL
			}
		case "add_fk":
			if change.ForeignKey == nil {
				return fmt.Errorf("alter table add_fk: foreign-key definition is required")
			}
			fkSQL, err := d.buildAgentForeignKey(*change.ForeignKey)
			if err != nil {
				return err
			}
			query = prefix + " ADD " + fkSQL
		case "drop_fk":
			fkSQL, err := d.quoteIdent(change.OldName)
			if err != nil {
				return err
			}
			query = prefix + " DROP FOREIGN KEY " + fkSQL
			if d.postgres {
				query = prefix + " DROP CONSTRAINT " + fkSQL
			}
		default:
			return fmt.Errorf("unsupported alter table change %q", change.Type)
		}
		if _, err := a.runQuery(ctx, database, query); err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentAdapter) DropTable(ctx context.Context, database, table string) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	_, err = a.runQuery(ctx, database, "DROP TABLE "+tableSQL)
	return err
}
func (a *AgentAdapter) CreateIndex(ctx context.Context, database, table string, def IndexDefinition) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	query, err := d.createIndex(tableSQL, def)
	if err != nil {
		return err
	}
	_, err = a.runQuery(ctx, database, query)
	return err
}

func (a *AgentAdapter) DropIndex(ctx context.Context, database, table, indexName string) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	indexSQL, err := d.quoteIdent(indexName)
	if err != nil {
		return err
	}
	query := "DROP INDEX " + indexSQL
	if !d.postgres {
		query += " ON " + tableSQL
	}
	_, err = a.runQuery(ctx, database, query)
	return err
}

func (a *AgentAdapter) ExportTableCSV(ctx context.Context, database, table string, w io.Writer) error {
	res, err := a.selectAll(ctx, database, table)
	if err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(res.Columns); err != nil {
		return err
	}
	for _, row := range res.Rows {
		record := make([]string, len(res.Columns))
		for i, value := range row {
			record[i] = asString(value)
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func (a *AgentAdapter) ExportTableSQL(ctx context.Context, database, table string, w io.Writer) error {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return err
	}
	res, err := a.selectAll(ctx, database, table)
	if err != nil {
		return err
	}
	cols, err := d.quoteIdentList(res.Columns)
	if err != nil {
		return err
	}
	for _, row := range res.Rows {
		values := make([]string, len(row))
		for i, value := range row {
			values[i] = sqlLiteral(value)
		}
		if _, err := fmt.Fprintf(w, "INSERT INTO %s (%s) VALUES (%s);\n", tableSQL, strings.Join(cols, ", "), strings.Join(values, ", ")); err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentAdapter) GetTableDDL(ctx context.Context, database, table string) (string, error) {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return "", err
	}
	if d.postgres {
		return "", ErrAgentNotImplemented
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	res, err := a.runQuery(ctx, database, "SHOW CREATE TABLE "+tableSQL)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", fmt.Errorf("table DDL not found for %q", table)
	}
	if len(res.Rows[0]) > 1 {
		return asString(res.Rows[0][1]), nil
	}
	if len(res.Rows[0]) == 1 {
		return asString(res.Rows[0][0]), nil
	}
	return "", fmt.Errorf("table DDL not found for %q", table)
}

// GetServerInfo returns a minimal stub.
func (a *AgentAdapter) GetServerInfo(_ context.Context) (*ServerInfo, error) {
	return &ServerInfo{Version: "agent-proxied", Engine: "agent"}, nil
}

func (a *AgentAdapter) SupportsExtensions() bool { return false }
func (a *AgentAdapter) ListExtensions(_ context.Context, _ string) ([]ExtensionInfo, error) {
	return []ExtensionInfo{}, nil
}
func (a *AgentAdapter) EnableExtension(_ context.Context, _, _ string) error {
	return ErrAgentNotImplemented
}
func (a *AgentAdapter) DisableExtension(_ context.Context, _, _ string) error {
	return ErrAgentNotImplemented
}

// --- HTTP plumbing ---

type listItem struct {
	Name     string `json:"name"`
	Engine   string `json:"engine"`
	Username string `json:"username"`
}

func (a *AgentAdapter) callList(ctx context.Context) ([]listItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.panelURL+"/api/account/agent-databases/list", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return nil, &agentDBHTTPError{statusCode: resp.StatusCode, message: "list databases: " + resp.Status + ": " + string(body)}
	}
	var wrap struct {
		Data []listItem `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrap); err != nil {
		return nil, err
	}
	return wrap.Data, nil
}

type runResp struct {
	Columns      []string `json:"columns"`
	Rows         [][]any  `json:"rows"`
	AffectedRows int64    `json:"affected_rows"`
}

type agentDBHTTPError struct {
	statusCode int
	message    string
}

func (e *agentDBHTTPError) Error() string {
	return e.message
}

func (e *agentDBHTTPError) Is(target error) bool {
	return target == ErrPanelUnauthorized && e.statusCode == http.StatusUnauthorized
}

func isMissingAgentDBEndpoint(err error) bool {
	var httpErr *agentDBHTTPError
	return errors.As(err, &httpErr) && httpErr.statusCode == http.StatusNotFound
}

func (a *AgentAdapter) postNative(ctx context.Context, op string, body any, out any) error {
	reqBody, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal native %s request: %w", op, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.panelURL+"/api/account/agent-databases/"+op, bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &errBody)
		if errBody.Error == "" {
			errBody.Error = strings.TrimSpace(string(b))
		}
		if errBody.Error == "" {
			errBody.Error = resp.Status
		}
		return &agentDBHTTPError{statusCode: resp.StatusCode, message: "agent native " + op + ": " + errBody.Error}
	}
	var wrap struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrap); err != nil {
		return err
	}
	return json.Unmarshal(wrap.Data, out)
}

func (a *AgentAdapter) runQuery(ctx context.Context, database, sql string) (*runResp, error) {
	body, _ := json.Marshal(map[string]string{"database": database, "sql": sql})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.panelURL+"/api/account/agent-databases/execute", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &errBody)
		message := "agent run: " + resp.Status + ": " + string(b)
		if errBody.Error != "" {
			message = "agent run: " + errBody.Error
		}
		return nil, &agentDBHTTPError{statusCode: resp.StatusCode, message: message}
	}
	var wrap struct {
		Data runResp `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrap); err != nil {
		return nil, err
	}
	return &wrap.Data, nil
}

func (a *AgentAdapter) selectAll(ctx context.Context, database, table string) (*runResp, error) {
	d, err := a.dialect(ctx, database)
	if err != nil {
		return nil, err
	}
	tableSQL, err := d.quoteIdent(table)
	if err != nil {
		return nil, err
	}
	query := "SELECT * FROM " + tableSQL
	var names []string
	if d.postgres {
		// psql's unaligned output cannot distinguish NULL, empty strings,
		// quotes, tabs and line breaks. Frame each field before it reaches
		// the agent. LIMIT 0 gives the exact projection even on older panels.
		header, err := a.runQuery(ctx, database, query+" LIMIT 0")
		if err != nil {
			return nil, err
		}
		names = header.Columns
		if len(names) == 0 {
			return nil, errors.New("missing export columns")
		}
		cols, err := d.quoteIdentList(names)
		if err != nil {
			return nil, err
		}
		for i, col := range cols {
			// PostgreSQL breaks base64 into lines, which the agent would read as rows.
			cols[i] = "coalesce('x' || translate(encode(convert_to(" + col + "::text, 'UTF8'), 'base64'), chr(10), ''), 'n') AS " + col
		}
		query = "SELECT " + strings.Join(cols, ", ") + " FROM " + tableSQL
	}
	res, err := a.runQuery(ctx, database, query)
	if err != nil {
		return nil, err
	}
	if len(res.Columns) == 0 || (d.postgres && !slices.Equal(names, res.Columns)) {
		return nil, errors.New("unexpected export columns")
	}
	for n, row := range res.Rows {
		if len(row) != len(res.Columns) {
			return nil, fmt.Errorf("unexpected column count in export row %d", n+1)
		}
		if d.postgres {
			for i, value := range row {
				if value == "n" {
					row[i] = nil
					continue
				}
				encoded, ok := strings.CutPrefix(asString(value), "x")
				if !ok {
					return nil, fmt.Errorf("missing field marker in export row %d", n+1)
				}
				data, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					return nil, fmt.Errorf("decode export row %d: %w", n+1, err)
				}
				row[i] = string(data)
			}
		}
	}
	return res, nil
}

var (
	safeIdentRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	safeDataTypeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_ ]*(\([0-9]+(,[0-9]+)?\))?$`)
	numericSQLRE   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
)

// sqlDialect holds what differs between the engines an agent serves: MySQL and
// MariaDB share one form, PostgreSQL has its own.
type sqlDialect struct{ postgres bool }

// dialect returns the dialect of database, as the agent reports its engine.
func (a *AgentAdapter) dialect(ctx context.Context, database string) (sqlDialect, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if d, ok := a.dialects[database]; ok {
		return d, nil
	}
	items, err := a.callList(ctx)
	if isMissingAgentDBEndpoint(err) {
		return sqlDialect{}, nil
	}
	if err != nil {
		return sqlDialect{}, err
	}
	for _, item := range items {
		if item.Name == database {
			d := sqlDialect{postgres: strings.EqualFold(item.Engine, "postgresql")}
			a.dialects[database] = d
			return d, nil
		}
	}
	// The execute call reports an unknown database itself.
	return sqlDialect{}, nil
}

func (d sqlDialect) quoteIdent(s string) (string, error) {
	// Stripping punctuation could turn an unsupported name into the
	// name of a different table or column.
	if !safeIdentRE.MatchString(s) {
		return "", fmt.Errorf("unsafe SQL identifier %q", s)
	}
	return d.wrapIdent(s), nil
}

// Legacy table browsing can read names outside the mutation allowlist.
func (d sqlDialect) wrapIdent(s string) string {
	if d.postgres {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

func (d sqlDialect) quoteIdentList(items []string) ([]string, error) {
	out := make([]string, 0, len(items))
	for _, item := range items {
		quoted, err := d.quoteIdent(item)
		if err != nil {
			return nil, err
		}
		out = append(out, quoted)
	}
	return out, nil
}

func (d sqlDialect) buildAgentColumnDef(col ColumnDef) (string, error) {
	nameSQL, err := d.quoteIdent(col.Name)
	if err != nil {
		return "", err
	}
	dataType, err := formatAgentDataType(col)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(nameSQL + " " + dataType)
	if !col.Nullable {
		b.WriteString(" NOT NULL")
	}
	if col.AutoIncrement && d.postgres {
		b.WriteString(" GENERATED BY DEFAULT AS IDENTITY")
	} else if col.AutoIncrement {
		b.WriteString(" AUTO_INCREMENT")
	}
	if col.DefaultValue != nil {
		b.WriteString(" DEFAULT " + sqlDefaultLiteral(*col.DefaultValue))
	}
	if col.Comment != "" && !d.postgres {
		b.WriteString(" COMMENT " + sqlLiteral(col.Comment))
	}
	return b.String(), nil
}

// columnComment returns the statement PostgreSQL needs for a column comment,
// if there is one. MySQL takes it in the column definition.
func (d sqlDialect) columnComment(tableSQL string, col ColumnDef) ([]string, error) {
	if !d.postgres || col.Comment == "" {
		return nil, nil
	}
	nameSQL, err := d.quoteIdent(col.Name)
	if err != nil {
		return nil, err
	}
	return []string{"COMMENT ON COLUMN " + tableSQL + "." + nameSQL + " IS " + sqlLiteral(col.Comment)}, nil
}

// alterColumn is the PostgreSQL form of MODIFY COLUMN. Like MySQL, it replaces
// the type, the default and whether NULL is allowed.
func (d sqlDialect) alterColumn(tableSQL string, col ColumnDef) (string, error) {
	if col.AutoIncrement {
		return "", fmt.Errorf("alter table modify_column: auto increment cannot be set on an existing PostgreSQL column")
	}
	nameSQL, err := d.quoteIdent(col.Name)
	if err != nil {
		return "", err
	}
	dataType, err := formatAgentDataType(col)
	if err != nil {
		return "", err
	}
	comment, err := d.columnComment(tableSQL, col)
	if err != nil {
		return "", err
	}
	alter := "ALTER COLUMN " + nameSQL
	// The old default goes first: it may not cast to the new type.
	changes := []string{alter + " DROP DEFAULT", alter + " TYPE " + dataType}
	if col.DefaultValue != nil {
		changes = append(changes, alter+" SET DEFAULT "+sqlDefaultLiteral(*col.DefaultValue))
	}
	if col.Nullable {
		changes = append(changes, alter+" DROP NOT NULL")
	} else {
		changes = append(changes, alter+" SET NOT NULL")
	}
	return strings.Join(append([]string{"ALTER TABLE " + tableSQL + " " + strings.Join(changes, ", ")}, comment...), ";\n"), nil
}

func (d sqlDialect) createIndex(tableSQL string, def IndexDefinition) (string, error) {
	nameSQL, err := d.quoteIdent(def.Name)
	if err != nil {
		return "", err
	}
	if len(def.Columns) == 0 {
		return "", fmt.Errorf("create index: at least one column is required")
	}
	cols, err := d.quoteIdentList(def.Columns)
	if err != nil {
		return "", err
	}
	indexType, using, err := normalizeIndexType(def.Type)
	if err != nil {
		return "", err
	}
	if d.postgres && indexType != "" {
		return "", fmt.Errorf("unsupported PostgreSQL index type %q", indexType)
	}
	parts := []string{"CREATE"}
	if def.IsUnique {
		parts = append(parts, "UNIQUE")
	}
	if indexType != "" {
		parts = append(parts, indexType)
	}
	parts = append(parts, "INDEX", nameSQL, "ON", tableSQL)
	colSQL := "(" + strings.Join(cols, ", ") + ")"
	switch {
	case using == "":
		parts = append(parts, colSQL)
	case d.postgres:
		parts = append(parts, "USING", using, colSQL)
	default:
		parts = append(parts, colSQL, "USING", using)
	}
	return strings.Join(parts, " "), nil
}

func formatAgentDataType(col ColumnDef) (string, error) {
	dataType := strings.TrimSpace(col.DataType)
	if dataType == "" || !safeDataTypeRE.MatchString(dataType) {
		return "", fmt.Errorf("unsafe SQL data type %q", col.DataType)
	}
	if strings.Contains(dataType, "(") || col.Length == nil || *col.Length <= 0 {
		return dataType, nil
	}
	if col.Scale != nil {
		return fmt.Sprintf("%s(%d,%d)", dataType, *col.Length, *col.Scale), nil
	}
	if col.Precision != nil {
		return fmt.Sprintf("%s(%d,%d)", dataType, *col.Length, *col.Precision), nil
	}
	return fmt.Sprintf("%s(%d)", dataType, *col.Length), nil
}

func (d sqlDialect) buildAgentInlineIndex(def IndexDefinition) (string, error) {
	nameSQL, err := d.quoteIdent(def.Name)
	if err != nil {
		return "", err
	}
	if len(def.Columns) == 0 {
		return "", fmt.Errorf("index %q: at least one column is required", def.Name)
	}
	cols, err := d.quoteIdentList(def.Columns)
	if err != nil {
		return "", err
	}
	indexType, using, err := normalizeIndexType(def.Type)
	if err != nil {
		return "", err
	}
	prefix := "KEY"
	if def.IsUnique {
		prefix = "UNIQUE KEY"
	}
	if indexType != "" {
		prefix = indexType + " KEY"
	}
	out := prefix + " " + nameSQL + " (" + strings.Join(cols, ", ") + ")"
	if using != "" {
		out += " USING " + using
	}
	return out, nil
}

func (d sqlDialect) buildAgentForeignKey(fk ForeignKeyDefinition) (string, error) {
	nameSQL, err := d.quoteIdent(fk.Name)
	if err != nil {
		return "", err
	}
	cols, err := d.quoteIdentList(fk.Columns)
	if err != nil {
		return "", err
	}
	refTableSQL, err := d.quoteIdent(fk.RefTable)
	if err != nil {
		return "", err
	}
	refCols, err := d.quoteIdentList(fk.RefColumns)
	if err != nil {
		return "", err
	}
	out := "CONSTRAINT " + nameSQL + " FOREIGN KEY (" + strings.Join(cols, ", ") + ") REFERENCES " + refTableSQL + " (" + strings.Join(refCols, ", ") + ")"
	if fk.OnDelete != "" {
		action, err := normalizeReferentialAction(fk.OnDelete)
		if err != nil {
			return "", err
		}
		out += " ON DELETE " + action
	}
	if fk.OnUpdate != "" {
		action, err := normalizeReferentialAction(fk.OnUpdate)
		if err != nil {
			return "", err
		}
		out += " ON UPDATE " + action
	}
	return out, nil
}

func safeSQLOption(label, value string) (string, error) {
	value = strings.TrimSpace(value)
	if !safeIdentRE.MatchString(value) {
		return "", fmt.Errorf("unsafe SQL %s option %q", label, value)
	}
	return value, nil
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (d sqlDialect) assignments(values map[string]any) ([]string, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("update row: at least one changed value is required")
	}
	keys := sortedMapKeys(values)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		col, err := d.quoteIdent(key)
		if err != nil {
			return nil, err
		}
		out = append(out, col+" = "+sqlLiteral(values[key]))
	}
	return out, nil
}

func (d sqlDialect) predicate(values map[string]any) (string, error) {
	if len(values) == 0 {
		return "", fmt.Errorf("primary-key predicate is required")
	}
	keys := sortedMapKeys(values)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		col, err := d.quoteIdent(key)
		if err != nil {
			return "", err
		}
		if values[key] == nil {
			out = append(out, col+" IS NULL")
		} else {
			out = append(out, col+" = "+sqlLiteral(values[key]))
		}
	}
	return strings.Join(out, " AND "), nil
}

func sqlLiteral(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case bool:
		if x {
			return "TRUE"
		}
		return "FALSE"
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return fmt.Sprintf("%v", x)
	default:
		return "'" + strings.ReplaceAll(fmt.Sprintf("%v", x), "'", "''") + "'"
	}
}

func sqlDefaultLiteral(v string) string {
	v = strings.TrimSpace(v)
	upper := strings.ToUpper(v)
	switch upper {
	case "NULL", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME", "TRUE", "FALSE":
		return upper
	}
	if numericSQLRE.MatchString(v) {
		return v
	}
	if len(v) >= 2 && strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && !strings.Contains(v, ";") {
		return v
	}
	return sqlLiteral(v)
}

func normalizeIndexType(t string) (indexType string, using string, err error) {
	t = strings.ToUpper(strings.TrimSpace(t))
	switch t {
	case "":
		return "", "", nil
	case "BTREE", "HASH":
		return "", t, nil
	case "FULLTEXT", "SPATIAL":
		return t, "", nil
	default:
		return "", "", fmt.Errorf("unsupported index type %q", t)
	}
}

func normalizeReferentialAction(action string) (string, error) {
	action = strings.ToUpper(strings.Join(strings.Fields(action), " "))
	switch action {
	case "CASCADE", "SET NULL", "RESTRICT", "NO ACTION", "SET DEFAULT":
		return action, nil
	default:
		return "", fmt.Errorf("unsupported referential action %q", action)
	}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		var i int
		_, _ = fmt.Sscanf(n, "%d", &i)
		return i
	}
	return 0
}
