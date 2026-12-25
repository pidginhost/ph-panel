package adapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// MySQLAdapter implements DatabaseAdapter for MySQL and MariaDB.
type MySQLAdapter struct {
	baseAdapter
}

// MySQLConfig holds connection parameters for MySQL/MariaDB.
type MySQLConfig struct {
	Host     string
	Port     int
	Username string
	Password string
}

// NewMySQLAdapter creates a new MySQL adapter and verifies the connection.
func NewMySQLAdapter(cfg MySQLConfig) (*MySQLAdapter, error) {
	if cfg.Port == 0 {
		cfg.Port = 3306
	}
	dsn := fmt.Sprintf("%s:%s@tcp(%s)/?parseTime=true&multiStatements=true&charset=utf8mb4",
		cfg.Username, cfg.Password, net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	if err := db.Ping(); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("ping mysql: %w", err)
	}

	return &MySQLAdapter{baseAdapter: baseAdapter{db: db}}, nil
}

func (a *MySQLAdapter) Ping(ctx context.Context) error {
	return a.db.PingContext(ctx)
}

func (a *MySQLAdapter) Close() error {
	return a.db.Close()
}

func (a *MySQLAdapter) DriverName() string {
	return "mysql"
}

// quoteIdent quotes a MySQL identifier with backticks.
func (a *MySQLAdapter) quoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// systemDatabases that should be filtered from ListDatabases.
var mysqlSystemDBs = map[string]bool{
	"information_schema": true,
	"mysql":              true,
	"performance_schema": true,
	"sys":                true,
}

func (a *MySQLAdapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			SCHEMA_NAME,
			IFNULL(DEFAULT_CHARACTER_SET_NAME, ''),
			IFNULL(DEFAULT_COLLATION_NAME, '')
		FROM INFORMATION_SCHEMA.SCHEMATA
		ORDER BY SCHEMA_NAME`)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []DatabaseInfo
	for rows.Next() {
		var d DatabaseInfo
		if err := rows.Scan(&d.Name, &d.Charset, &d.Collation); err != nil {
			return nil, fmt.Errorf("scan database: %w", err)
		}
		if mysqlSystemDBs[d.Name] {
			continue
		}
		result = append(result, d)
	}

	// Fetch table counts and sizes
	for i := range result {
		a.enrichDatabaseInfo(ctx, &result[i])
	}

	return result, rows.Err()
}

func (a *MySQLAdapter) enrichDatabaseInfo(ctx context.Context, d *DatabaseInfo) {
	row := a.db.QueryRowContext(ctx, `
		SELECT COUNT(*), IFNULL(SUM(DATA_LENGTH + INDEX_LENGTH), 0)
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA = ?`, d.Name)
	row.Scan(&d.TableCount, &d.SizeBytes) //nolint:errcheck
}

func (a *MySQLAdapter) ListTables(ctx context.Context, database string) ([]TableInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			TABLE_NAME,
			IFNULL(TABLE_ROWS, 0),
			IFNULL(DATA_LENGTH + INDEX_LENGTH, 0),
			IFNULL(TABLE_COMMENT, ''),
			IFNULL(ENGINE, '')
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
		ORDER BY TABLE_NAME`, database)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []TableInfo
	for rows.Next() {
		var t TableInfo
		if err := rows.Scan(&t.Name, &t.RowCount, &t.DataSize, &t.Comment, &t.Engine); err != nil {
			return nil, fmt.Errorf("scan table: %w", err)
		}
		result = append(result, t)
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) ListViews(ctx context.Context, database string) ([]ViewInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT TABLE_NAME, IFNULL(VIEW_DEFINITION, '')
		FROM INFORMATION_SCHEMA.VIEWS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME`, database)
	if err != nil {
		return nil, fmt.Errorf("list views: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []ViewInfo
	for rows.Next() {
		var v ViewInfo
		if err := rows.Scan(&v.Name, &v.Definition); err != nil {
			return nil, fmt.Errorf("scan view: %w", err)
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) ListColumns(ctx context.Context, database, table string) ([]ColumnInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			COLUMN_NAME,
			COLUMN_TYPE,
			IS_NULLABLE,
			COLUMN_DEFAULT,
			COLUMN_KEY,
			EXTRA,
			CHARACTER_MAXIMUM_LENGTH,
			IFNULL(COLUMN_COMMENT, ''),
			ORDINAL_POSITION
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION`, database, table)
	if err != nil {
		return nil, fmt.Errorf("list columns: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []ColumnInfo
	for rows.Next() {
		var c ColumnInfo
		var nullable, columnKey, extra string
		var maxLen sql.NullInt64
		var defaultVal sql.NullString
		if err := rows.Scan(&c.Name, &c.DataType, &nullable, &defaultVal, &columnKey, &extra, &maxLen, &c.Comment, &c.OrdinalPosition); err != nil {
			return nil, fmt.Errorf("scan column: %w", err)
		}
		c.Nullable = nullable == "YES"
		c.IsPrimaryKey = columnKey == "PRI"
		c.IsAutoIncrement = strings.Contains(extra, "auto_increment")
		if defaultVal.Valid {
			c.DefaultValue = &defaultVal.String
		}
		if maxLen.Valid {
			c.MaxLength = &maxLen.Int64
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) ListIndexes(ctx context.Context, database, table string) ([]IndexInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			INDEX_NAME,
			COLUMN_NAME,
			NON_UNIQUE,
			IFNULL(INDEX_TYPE, 'BTREE')
		FROM INFORMATION_SCHEMA.STATISTICS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX`, database, table)
	if err != nil {
		return nil, fmt.Errorf("list indexes: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	indexMap := make(map[string]*IndexInfo)
	var order []string

	for rows.Next() {
		var indexName, colName, indexType string
		var nonUnique int
		if err := rows.Scan(&indexName, &colName, &nonUnique, &indexType); err != nil {
			return nil, fmt.Errorf("scan index: %w", err)
		}
		if idx, ok := indexMap[indexName]; ok {
			idx.Columns = append(idx.Columns, colName)
		} else {
			indexMap[indexName] = &IndexInfo{
				Name:     indexName,
				Columns:  []string{colName},
				IsUnique: nonUnique == 0,
				Type:     indexType,
			}
			order = append(order, indexName)
		}
	}

	result := make([]IndexInfo, 0, len(order))
	for _, name := range order {
		result = append(result, *indexMap[name])
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) ListForeignKeys(ctx context.Context, database, table string) ([]ForeignKeyInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			kcu.CONSTRAINT_NAME,
			kcu.COLUMN_NAME,
			kcu.REFERENCED_TABLE_NAME,
			kcu.REFERENCED_COLUMN_NAME,
			rc.DELETE_RULE,
			rc.UPDATE_RULE
		FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE kcu
		JOIN INFORMATION_SCHEMA.REFERENTIAL_CONSTRAINTS rc
			ON kcu.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
			AND kcu.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA
		WHERE kcu.TABLE_SCHEMA = ? AND kcu.TABLE_NAME = ? AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY kcu.CONSTRAINT_NAME, kcu.ORDINAL_POSITION`, database, table)
	if err != nil {
		return nil, fmt.Errorf("list foreign keys: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	fkMap := make(map[string]*ForeignKeyInfo)
	var order []string

	for rows.Next() {
		var name, col, refTable, refCol, onDelete, onUpdate string
		if err := rows.Scan(&name, &col, &refTable, &refCol, &onDelete, &onUpdate); err != nil {
			return nil, fmt.Errorf("scan fk: %w", err)
		}
		if fk, ok := fkMap[name]; ok {
			fk.Columns = append(fk.Columns, col)
			fk.RefColumns = append(fk.RefColumns, refCol)
		} else {
			fkMap[name] = &ForeignKeyInfo{
				Name:       name,
				Columns:    []string{col},
				RefTable:   refTable,
				RefColumns: []string{refCol},
				OnDelete:   onDelete,
				OnUpdate:   onUpdate,
			}
			order = append(order, name)
		}
	}

	result := make([]ForeignKeyInfo, 0, len(order))
	for _, name := range order {
		result = append(result, *fkMap[name])
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) ListRoutines(ctx context.Context, database string) ([]RoutineInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT
			ROUTINE_NAME,
			ROUTINE_TYPE,
			IFNULL(ROUTINE_DEFINITION, '')
		FROM INFORMATION_SCHEMA.ROUTINES
		WHERE ROUTINE_SCHEMA = ?
		ORDER BY ROUTINE_TYPE, ROUTINE_NAME`, database)
	if err != nil {
		return nil, fmt.Errorf("list routines: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []RoutineInfo
	for rows.Next() {
		var r RoutineInfo
		if err := rows.Scan(&r.Name, &r.Type, &r.Definition); err != nil {
			return nil, fmt.Errorf("scan routine: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (a *MySQLAdapter) getPrimaryKeyColumns(ctx context.Context, database, table string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT COLUMN_NAME
		FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND CONSTRAINT_NAME = 'PRIMARY'
		ORDER BY ORDINAL_POSITION`, database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var cols []string
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return nil, err
		}
		cols = append(cols, col)
	}
	return cols, rows.Err()
}

func (a *MySQLAdapter) GetTableData(ctx context.Context, database, table string, opts TableDataOptions) (*TableDataResult, error) {
	if opts.Limit <= 0 {
		opts.Limit = 100
	}

	pkCols, err := a.getPrimaryKeyColumns(ctx, database, table)
	if err != nil {
		return nil, fmt.Errorf("get pk columns: %w", err)
	}

	total, err := a.countRowsFiltered(ctx, database, table, opts.Filters)
	if err != nil {
		return nil, fmt.Errorf("count rows: %w", err)
	}

	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("SELECT * FROM %s.%s", a.quoteIdent(database), a.quoteIdent(table))
	var params []any

	// WHERE filters
	whereClause, whereParams := a.buildFilterWhere(opts.Filters)
	if whereClause != "" {
		query += " WHERE " + whereClause
		params = append(params, whereParams...)
	}

	// ORDER BY
	if opts.SortBy != "" {
		query += fmt.Sprintf(" ORDER BY %s %s", a.quoteIdent(opts.SortBy), validSortDir(opts.SortDir))
	}

	// LIMIT / OFFSET
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", opts.Limit, opts.Offset)

	rows, err := a.db.QueryContext(ctx, query, params...)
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
		Columns:           columns,
		Rows:              rowData,
		TotalRows:         total,
		PrimaryKeyColumns: pkCols,
	}, nil
}

func (a *MySQLAdapter) countRowsFiltered(ctx context.Context, database, table string, filters []ColumnFilter) (int64, error) {
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s.%s", a.quoteIdent(database), a.quoteIdent(table))
	var params []any

	whereClause, whereParams := a.buildFilterWhere(filters)
	if whereClause != "" {
		query += " WHERE " + whereClause
		params = append(params, whereParams...)
	}

	var count int64
	if err := a.db.QueryRowContext(ctx, query, params...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func (a *MySQLAdapter) buildFilterWhere(filters []ColumnFilter) (string, []any) {
	if len(filters) == 0 {
		return "", nil
	}

	var clauses []string
	var params []any

	for _, f := range filters {
		if !validFilterOp(f.Operator) {
			continue
		}
		op := strings.ToUpper(f.Operator)
		switch op {
		case "IS NULL":
			clauses = append(clauses, a.quoteIdent(f.Column)+" IS NULL")
		case "IS NOT NULL":
			clauses = append(clauses, a.quoteIdent(f.Column)+" IS NOT NULL")
		default:
			clauses = append(clauses, a.quoteIdent(f.Column)+" "+op+" ?")
			params = append(params, f.Value)
		}
	}

	return strings.Join(clauses, " AND "), params
}

func (a *MySQLAdapter) UpdateRow(ctx context.Context, database, table string, primaryKey map[string]any, changes map[string]any) error {
	if len(primaryKey) == 0 {
		return fmt.Errorf("primary key required for update")
	}
	if len(changes) == 0 {
		return nil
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
	query := fmt.Sprintf("UPDATE %s.%s SET %s WHERE %s",
		a.quoteIdent(database), a.quoteIdent(table),
		strings.Join(setClauses, ", "), whereClause)

	_, err := a.db.ExecContext(ctx, query, params...)
	return err
}

func (a *MySQLAdapter) InsertRow(ctx context.Context, database, table string, values map[string]any) error {
	cols := make([]string, 0, len(values))
	placeholders := make([]string, 0, len(values))
	params := make([]any, 0, len(values))

	for col, val := range values {
		cols = append(cols, a.quoteIdent(col))
		placeholders = append(placeholders, "?")
		params = append(params, val)
	}

	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("INSERT INTO %s.%s (%s) VALUES (%s)",
		a.quoteIdent(database), a.quoteIdent(table),
		strings.Join(cols, ", "), strings.Join(placeholders, ", "))

	_, err := a.db.ExecContext(ctx, query, params...)
	return err
}

func (a *MySQLAdapter) DeleteRows(ctx context.Context, database, table string, primaryKeys []map[string]any) error {
	for _, pk := range primaryKeys {
		whereClause, params := buildWhereFromPK(pk, a.quoteIdent)
		// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
		query := fmt.Sprintf("DELETE FROM %s.%s WHERE %s",
			a.quoteIdent(database), a.quoteIdent(table), whereClause)
		if _, err := a.db.ExecContext(ctx, query, params...); err != nil {
			return fmt.Errorf("delete row: %w", err)
		}
	}
	return nil
}

// connIn returns one pooled connection with database selected. USE applies to
// a single connection, so the statement must run on the returned one. The
// caller closes it.
func (a *MySQLAdapter) connIn(ctx context.Context, database string) (*sql.Conn, error) {
	conn, err := a.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if database != "" {
		if _, err := conn.ExecContext(ctx, "USE "+a.quoteIdent(database)); err != nil {
			return nil, errors.Join(fmt.Errorf("use database: %w", err), conn.Close())
		}
	}
	return conn, nil
}

func (a *MySQLAdapter) ExecuteQuery(ctx context.Context, database, sqlStr string) (*QueryResult, error) {
	conn, err := a.connIn(ctx, database)
	if err != nil {
		return nil, err
	}
	defer conn.Close() //nolint:errcheck

	start := time.Now()

	if isSelectQuery(sqlStr) {
		rows, err := conn.QueryContext(ctx, sqlStr)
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
			Columns:       columns,
			Rows:          rowData,
			RowsAffected:  int64(len(rowData)),
			ExecutionTime: time.Since(start).Milliseconds(),
			IsSelect:      true,
		}, nil
	}

	result, err := conn.ExecContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}
	affected, _ := result.RowsAffected()

	return &QueryResult{
		Columns:       nil,
		Rows:          nil,
		RowsAffected:  affected,
		ExecutionTime: time.Since(start).Milliseconds(),
		IsSelect:      false,
	}, nil
}

func (a *MySQLAdapter) ListSlowQueries(ctx context.Context, database string, limit int) ([]SlowQueryInfo, error) {
	rows, err := a.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT
			COALESCE(DIGEST, ''),
			COALESCE(DIGEST_TEXT, ''),
			COUNT_STAR,
			ROUND(SUM_TIMER_WAIT / 1000000000, 3),
			ROUND(AVG_TIMER_WAIT / 1000000000, 3),
			ROUND(MAX_TIMER_WAIT / 1000000000, 3),
			SUM_ROWS_EXAMINED,
			SUM_ROWS_SENT,
			COALESCE(CAST(FIRST_SEEN AS CHAR), ''),
			COALESCE(CAST(LAST_SEEN AS CHAR), '')
		FROM performance_schema.events_statements_summary_by_digest
		WHERE SCHEMA_NAME = ? AND DIGEST_TEXT IS NOT NULL AND COUNT_STAR > 0
		ORDER BY AVG_TIMER_WAIT DESC, COUNT_STAR DESC
		LIMIT %d`, clampSlowQueryLimit(limit)), database)
	if err != nil {
		return nil, fmt.Errorf("list slow queries: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []SlowQueryInfo
	for rows.Next() {
		var item SlowQueryInfo
		if err := rows.Scan(
			&item.Digest,
			&item.Sample,
			&item.Count,
			&item.TotalTimeMS,
			&item.AvgTimeMS,
			&item.MaxTimeMS,
			&item.RowsExamined,
			&item.RowsSent,
			&item.FirstSeen,
			&item.LastSeen,
		); err != nil {
			return nil, fmt.Errorf("scan slow query: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (a *MySQLAdapter) CreateDatabase(ctx context.Context, name, charset, collation string) error {
	query := fmt.Sprintf("CREATE DATABASE %s", a.quoteIdent(name))
	if charset != "" {
		query += fmt.Sprintf(" CHARACTER SET %s", charset)
	}
	if collation != "" {
		query += fmt.Sprintf(" COLLATE %s", collation)
	}
	_, err := a.db.ExecContext(ctx, query)
	return err
}

func (a *MySQLAdapter) DropDatabase(ctx context.Context, name string) error {
	_, err := a.db.ExecContext(ctx, "DROP DATABASE "+a.quoteIdent(name))
	return err
}

func (a *MySQLAdapter) CreateTable(ctx context.Context, database string, def TableDefinition) error {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s.%s (\n", a.quoteIdent(database), a.quoteIdent(def.Name))

	// Columns
	for i, col := range def.Columns {
		b.WriteString("  " + a.quoteIdent(col.Name) + " " + col.DataType)
		if col.Length != nil && *col.Length > 0 {
			if col.Precision != nil {
				fmt.Fprintf(&b, "(%d,%d)", *col.Length, *col.Precision)
			} else {
				fmt.Fprintf(&b, "(%d)", *col.Length)
			}
		}
		if !col.Nullable {
			b.WriteString(" NOT NULL")
		}
		if col.AutoIncrement {
			b.WriteString(" AUTO_INCREMENT")
		}
		if col.DefaultValue != nil {
			b.WriteString(" DEFAULT " + *col.DefaultValue)
		}
		if col.Comment != "" {
			fmt.Fprintf(&b, " COMMENT '%s'", strings.ReplaceAll(col.Comment, "'", "''"))
		}
		if i < len(def.Columns)-1 || len(def.PrimaryKey) > 0 || len(def.Indexes) > 0 || len(def.ForeignKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	// Primary key
	if len(def.PrimaryKey) > 0 {
		quotedPK := make([]string, len(def.PrimaryKey))
		for i, c := range def.PrimaryKey {
			quotedPK[i] = a.quoteIdent(c)
		}
		fmt.Fprintf(&b, "  PRIMARY KEY (%s)", strings.Join(quotedPK, ", "))
		if len(def.Indexes) > 0 || len(def.ForeignKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	// Indexes
	for i, idx := range def.Indexes {
		quotedCols := make([]string, len(idx.Columns))
		for j, c := range idx.Columns {
			quotedCols[j] = a.quoteIdent(c)
		}
		if idx.IsUnique {
			fmt.Fprintf(&b, "  UNIQUE KEY %s (%s)", a.quoteIdent(idx.Name), strings.Join(quotedCols, ", "))
		} else if strings.ToUpper(idx.Type) == "FULLTEXT" {
			fmt.Fprintf(&b, "  FULLTEXT KEY %s (%s)", a.quoteIdent(idx.Name), strings.Join(quotedCols, ", "))
		} else {
			fmt.Fprintf(&b, "  KEY %s (%s)", a.quoteIdent(idx.Name), strings.Join(quotedCols, ", "))
		}
		if i < len(def.Indexes)-1 || len(def.ForeignKeys) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}

	// Foreign keys
	for i, fk := range def.ForeignKeys {
		quotedCols := make([]string, len(fk.Columns))
		for j, c := range fk.Columns {
			quotedCols[j] = a.quoteIdent(c)
		}
		quotedRefCols := make([]string, len(fk.RefColumns))
		for j, c := range fk.RefColumns {
			quotedRefCols[j] = a.quoteIdent(c)
		}
		fmt.Fprintf(&b, "  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			a.quoteIdent(fk.Name),
			strings.Join(quotedCols, ", "),
			a.quoteIdent(fk.RefTable),
			strings.Join(quotedRefCols, ", "))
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

	// Table options
	if def.Engine != "" {
		b.WriteString(" ENGINE=" + def.Engine)
	}
	if def.Charset != "" {
		b.WriteString(" DEFAULT CHARSET=" + def.Charset)
	}
	if def.Collation != "" {
		b.WriteString(" COLLATE=" + def.Collation)
	}
	if def.Comment != "" {
		fmt.Fprintf(&b, " COMMENT='%s'", strings.ReplaceAll(def.Comment, "'", "''"))
	}

	_, err := a.db.ExecContext(ctx, b.String())
	return err
}

func (a *MySQLAdapter) AlterTable(ctx context.Context, database, table string, changes []AlterChange) error {
	for _, change := range changes {
		var query string
		prefix := fmt.Sprintf("ALTER TABLE %s.%s", a.quoteIdent(database), a.quoteIdent(table))

		switch change.Type {
		case "add_column":
			if change.Column == nil {
				continue
			}
			colDef := a.buildColumnDef(*change.Column)
			query = prefix + " ADD COLUMN " + colDef

		case "modify_column":
			if change.Column == nil {
				continue
			}
			colDef := a.buildColumnDef(*change.Column)
			query = prefix + " MODIFY COLUMN " + colDef

		case "drop_column":
			if change.OldName == "" {
				continue
			}
			query = prefix + " DROP COLUMN " + a.quoteIdent(change.OldName)

		case "rename_column":
			if change.OldName == "" || change.NewName == "" || change.Column == nil {
				continue
			}
			colDef := a.buildColumnDef(*change.Column)
			query = prefix + fmt.Sprintf(" CHANGE %s %s", a.quoteIdent(change.OldName), colDef)

		case "add_index":
			if change.Index == nil {
				continue
			}
			quotedCols := make([]string, len(change.Index.Columns))
			for i, c := range change.Index.Columns {
				quotedCols[i] = a.quoteIdent(c)
			}
			idxType := "INDEX"
			if change.Index.IsUnique {
				idxType = "UNIQUE INDEX"
			}
			query = prefix + fmt.Sprintf(" ADD %s %s (%s)",
				idxType, a.quoteIdent(change.Index.Name), strings.Join(quotedCols, ", "))

		case "drop_index":
			if change.OldName == "" {
				continue
			}
			query = prefix + " DROP INDEX " + a.quoteIdent(change.OldName)

		case "add_fk":
			if change.ForeignKey == nil {
				continue
			}
			fk := change.ForeignKey
			quotedCols := make([]string, len(fk.Columns))
			for i, c := range fk.Columns {
				quotedCols[i] = a.quoteIdent(c)
			}
			quotedRefCols := make([]string, len(fk.RefColumns))
			for i, c := range fk.RefColumns {
				quotedRefCols[i] = a.quoteIdent(c)
			}
			query = prefix + fmt.Sprintf(" ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
				a.quoteIdent(fk.Name), strings.Join(quotedCols, ", "),
				a.quoteIdent(fk.RefTable), strings.Join(quotedRefCols, ", "))
			if fk.OnDelete != "" {
				query += " ON DELETE " + fk.OnDelete
			}
			if fk.OnUpdate != "" {
				query += " ON UPDATE " + fk.OnUpdate
			}

		case "drop_fk":
			if change.OldName == "" {
				continue
			}
			query = prefix + " DROP FOREIGN KEY " + a.quoteIdent(change.OldName)

		default:
			continue
		}

		if _, err := a.db.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("alter table (%s): %w", change.Type, err)
		}
	}
	return nil
}

func (a *MySQLAdapter) buildColumnDef(col ColumnDef) string {
	var b strings.Builder
	b.WriteString(a.quoteIdent(col.Name) + " " + col.DataType)
	if col.Length != nil && *col.Length > 0 {
		if col.Scale != nil {
			fmt.Fprintf(&b, "(%d,%d)", *col.Length, *col.Scale)
		} else {
			fmt.Fprintf(&b, "(%d)", *col.Length)
		}
	}
	if !col.Nullable {
		b.WriteString(" NOT NULL")
	}
	if col.AutoIncrement {
		b.WriteString(" AUTO_INCREMENT")
	}
	if col.DefaultValue != nil {
		b.WriteString(" DEFAULT " + *col.DefaultValue)
	}
	if col.Comment != "" {
		fmt.Fprintf(&b, " COMMENT '%s'", strings.ReplaceAll(col.Comment, "'", "''"))
	}
	return b.String()
}

func (a *MySQLAdapter) DropTable(ctx context.Context, database, table string) error {
	_, err := a.db.ExecContext(ctx, fmt.Sprintf("DROP TABLE %s.%s", a.quoteIdent(database), a.quoteIdent(table)))
	return err
}

func (a *MySQLAdapter) CreateIndex(ctx context.Context, database, table string, def IndexDefinition) error {
	quotedCols := make([]string, len(def.Columns))
	for i, c := range def.Columns {
		quotedCols[i] = a.quoteIdent(c)
	}

	idxType := ""
	if def.IsUnique {
		idxType = "UNIQUE "
	} else if strings.ToUpper(def.Type) == "FULLTEXT" {
		idxType = "FULLTEXT "
	}

	query := fmt.Sprintf("CREATE %sINDEX %s ON %s.%s (%s)",
		idxType, a.quoteIdent(def.Name),
		a.quoteIdent(database), a.quoteIdent(table),
		strings.Join(quotedCols, ", "))

	_, err := a.db.ExecContext(ctx, query)
	return err
}

func (a *MySQLAdapter) DropIndex(ctx context.Context, database, table, indexName string) error {
	query := fmt.Sprintf("DROP INDEX %s ON %s.%s",
		a.quoteIdent(indexName), a.quoteIdent(database), a.quoteIdent(table))
	_, err := a.db.ExecContext(ctx, query)
	return err
}

func (a *MySQLAdapter) ExportTableCSV(ctx context.Context, database, table string, w io.Writer) error {
	query := fmt.Sprintf("SELECT * FROM %s.%s", a.quoteIdent(database), a.quoteIdent(table))
	return exportCSV(ctx, a.db, query, w)
}

func (a *MySQLAdapter) ExportTableSQL(ctx context.Context, database, table string, w io.Writer) error {
	query := fmt.Sprintf("SELECT * FROM %s.%s", a.quoteIdent(database), a.quoteIdent(table))
	return exportInsertStatements(ctx, a.db, query, table, a.quoteIdent, mysqlLiteral, w)
}

// shortcut: a server running with NO_BACKSLASH_ESCAPES reads these escapes as
// text, so write a sql_mode header into the export if one must be supported.
var mysqlEscaper = strings.NewReplacer(
	`\`, `\\`, `'`, `''`, "\x00", `\0`, "\n", `\n`, "\r", `\r`, "\x1a", `\Z`,
)

// mysqlLiteral writes a value the way MySQL and MariaDB read it back. Both
// treat a backslash as an escape, and neither accepts arbitrary bytes in a
// quoted string.
func mysqlLiteral(v any, dbType string) string {
	switch val := v.(type) {
	case time.Time:
		switch {
		case val.IsZero() && dbType == "DATE":
			return "'0000-00-00'"
		case val.IsZero():
			return "'0000-00-00 00:00:00'"
		case dbType == "DATE":
			return val.Format("'2006-01-02'")
		default:
			return val.Format("'2006-01-02 15:04:05.999999'")
		}
	case []byte:
		switch dbType {
		case "BINARY", "VARBINARY", "TINYBLOB", "BLOB", "MEDIUMBLOB", "LONGBLOB", "BIT", "GEOMETRY", "VECTOR":
			if len(val) == 0 {
				return "''"
			}
			return fmt.Sprintf("0x%x", val)
		}
		return "'" + mysqlEscaper.Replace(string(val)) + "'"
	default:
		return quoteStringValue(v)
	}
}

func (a *MySQLAdapter) GetTableDDL(ctx context.Context, database, table string) (string, error) {
	conn, err := a.connIn(ctx, database)
	if err != nil {
		return "", err
	}
	defer conn.Close() //nolint:errcheck
	var tableName, ddl string
	err = conn.QueryRowContext(ctx, "SHOW CREATE TABLE "+a.quoteIdent(table)).Scan(&tableName, &ddl)
	if err != nil {
		return "", fmt.Errorf("show create table: %w", err)
	}
	return ddl, nil
}

func (a *MySQLAdapter) GetServerInfo(ctx context.Context) (*ServerInfo, error) {
	info := &ServerInfo{Engine: "mysql"}

	var version string
	if err := a.db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		return nil, fmt.Errorf("get version: %w", err)
	}
	info.Version = version
	if strings.Contains(strings.ToLower(version), "mariadb") {
		info.Engine = "mariadb"
	}

	a.db.QueryRowContext(ctx, "SELECT @@character_set_server").Scan(&info.Charset) //nolint:errcheck
	a.db.QueryRowContext(ctx, "SELECT @@collation_server").Scan(&info.Collation)   //nolint:errcheck

	var uptime int64
	a.db.QueryRowContext(ctx, "SELECT VARIABLE_VALUE FROM performance_schema.global_status WHERE VARIABLE_NAME = 'Uptime'").Scan(&uptime) //nolint:errcheck
	info.Uptime = uptime

	return info, nil
}

func (a *MySQLAdapter) SupportsExtensions() bool { return false }
func (a *MySQLAdapter) ListExtensions(_ context.Context, _ string) ([]ExtensionInfo, error) {
	return nil, nil
}
func (a *MySQLAdapter) EnableExtension(_ context.Context, _, _ string) error {
	return fmt.Errorf("extensions not supported")
}
func (a *MySQLAdapter) DisableExtension(_ context.Context, _, _ string) error {
	return fmt.Errorf("extensions not supported")
}
