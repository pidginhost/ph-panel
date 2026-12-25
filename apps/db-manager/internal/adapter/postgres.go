package adapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// PostgresAdapter implements DatabaseAdapter for PostgreSQL.
type PostgresAdapter struct {
	baseAdapter
	cfg    PostgresConfig
	mu     sync.Mutex
	conns  map[string]*sql.DB // per-database connections, guarded by mu
	closed bool
}

// PostgresConfig holds connection parameters for PostgreSQL.
type PostgresConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	Database string // default database to connect to (defaults to "postgres")
	SSLMode  string // disable, require, verify-full
}

// NewPostgresAdapter creates a new PostgreSQL adapter and verifies the connection.
func NewPostgresAdapter(cfg PostgresConfig) (*PostgresAdapter, error) {
	if cfg.Port == 0 {
		cfg.Port = 5432
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = "disable"
	}
	if cfg.Database == "" {
		cfg.Database = "postgres"
	}
	dsn := postgresDSN(cfg, cfg.Database)

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	if err := db.Ping(); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	return &PostgresAdapter{
		baseAdapter: baseAdapter{db: db},
		cfg:         cfg,
		conns:       map[string]*sql.DB{cfg.Database: db},
	}, nil
}

func (a *PostgresAdapter) Ping(ctx context.Context) error {
	return a.db.PingContext(ctx)
}

func (a *PostgresAdapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	var errs []error
	for _, db := range a.conns {
		if err := db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func postgresDSN(cfg PostgresConfig, database string) string {
	// libpq keyword values use backslashes as escapes. Quote every value so
	// credentials and database names cannot become connection parameters.
	quote := func(value string) string {
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
	}
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		quote(cfg.Host), cfg.Port, quote(cfg.Username), quote(cfg.Password), quote(database), quote(cfg.SSLMode))
}

// connFor returns a *sql.DB connected to the given database, creating one if needed.
func (a *PostgresAdapter) connFor(database string) (*sql.DB, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, sql.ErrConnDone
	}
	if database == "" || database == a.cfg.Database {
		return a.db, nil
	}
	if db, ok := a.conns[database]; ok {
		return db, nil
	}
	dsn := postgresDSN(a.cfg, database)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres db %s: %w", database, err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		db.Close() //nolint:errcheck
		return nil, fmt.Errorf("connect to %s: %w", database, err)
	}
	a.conns[database] = db
	return db, nil
}

func (a *PostgresAdapter) DriverName() string {
	return "postgresql"
}

func (a *PostgresAdapter) quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (a *PostgresAdapter) ListDatabases(ctx context.Context) ([]DatabaseInfo, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT datname
		FROM pg_database
		WHERE datistemplate = false AND datname NOT IN ('postgres')
		ORDER BY datname`)
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []DatabaseInfo
	for rows.Next() {
		var d DatabaseInfo
		if err := rows.Scan(&d.Name); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (a *PostgresAdapter) ListTables(ctx context.Context, database string) ([]TableInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT tablename
		FROM pg_tables
		WHERE schemaname = 'public'
		ORDER BY tablename`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []TableInfo
	for rows.Next() {
		var t TableInfo
		if err := rows.Scan(&t.Name); err != nil {
			return nil, err
		}
		result = append(result, t)
	}

	// Enrich with row estimates
	for i := range result {
		var est int64
		db.QueryRowContext(ctx, `SELECT reltuples::bigint FROM pg_class WHERE relname = $1`, result[i].Name).Scan(&est) //nolint:errcheck
		if est < 0 {
			est = 0
		}
		result[i].RowCount = est
	}

	return result, rows.Err()
}

func (a *PostgresAdapter) ListViews(ctx context.Context, database string) ([]ViewInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT viewname, COALESCE(definition, '')
		FROM pg_views
		WHERE schemaname = 'public'
		ORDER BY viewname`)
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

func (a *PostgresAdapter) ListColumns(ctx context.Context, database, table string) ([]ColumnInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT
			c.column_name,
			format_type(a.atttypid, a.atttypmod) AS data_type,
			c.is_nullable,
			c.column_default,
			c.character_maximum_length,
			c.ordinal_position,
			COALESCE(pgd.description, '')
		FROM information_schema.columns c
		JOIN pg_catalog.pg_attribute a ON a.attname = c.column_name
		JOIN pg_catalog.pg_class cls ON cls.relname = c.table_name AND a.attrelid = cls.oid
		JOIN pg_catalog.pg_namespace ns ON ns.oid = cls.relnamespace AND ns.nspname = c.table_schema
		LEFT JOIN pg_catalog.pg_statio_all_tables st ON st.relname = c.table_name AND st.schemaname = c.table_schema
		LEFT JOIN pg_catalog.pg_description pgd ON pgd.objoid = st.relid AND pgd.objsubid = c.ordinal_position
		WHERE c.table_schema = 'public' AND c.table_name = $1
		ORDER BY c.ordinal_position`, table)
	if err != nil {
		return nil, fmt.Errorf("list columns: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	// Get PK columns
	pkCols := make(map[string]bool)
	pkRows, err := db.QueryContext(ctx, `
		SELECT a.attname
		FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = $1::regclass AND i.indisprimary`, table)
	if err == nil {
		defer pkRows.Close() //nolint:errcheck
		for pkRows.Next() {
			var col string
			pkRows.Scan(&col) //nolint:errcheck
			pkCols[col] = true
		}
	}

	// Get auto-increment (serial/identity) columns
	autoIncCols := make(map[string]bool)
	aiRows, err := db.QueryContext(ctx, `
		SELECT column_name
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1
		AND (column_default LIKE 'nextval(%' OR is_identity = 'YES')`, table)
	if err == nil {
		defer aiRows.Close() //nolint:errcheck
		for aiRows.Next() {
			var col string
			aiRows.Scan(&col) //nolint:errcheck
			autoIncCols[col] = true
		}
	}

	var result []ColumnInfo
	for rows.Next() {
		var c ColumnInfo
		var nullable string
		var defaultVal sql.NullString
		var maxLen sql.NullInt64
		if err := rows.Scan(&c.Name, &c.DataType, &nullable, &defaultVal, &maxLen, &c.OrdinalPosition, &c.Comment); err != nil {
			return nil, err
		}
		c.Nullable = nullable == "YES"
		c.IsPrimaryKey = pkCols[c.Name]
		c.IsAutoIncrement = autoIncCols[c.Name]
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

func (a *PostgresAdapter) ListIndexes(ctx context.Context, database, table string) ([]IndexInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT
			i.relname AS index_name,
			array_agg(a.attname ORDER BY k.n) AS columns,
			ix.indisunique,
			am.amname
		FROM pg_index ix
		JOIN pg_class i ON i.oid = ix.indexrelid
		JOIN pg_class t ON t.oid = ix.indrelid
		JOIN pg_am am ON am.oid = i.relam
		JOIN LATERAL unnest(ix.indkey) WITH ORDINALITY AS k(attnum, n) ON true
		JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
		WHERE t.relname = $1
		GROUP BY i.relname, ix.indisunique, am.amname
		ORDER BY i.relname`, table)
	if err != nil {
		return nil, fmt.Errorf("list indexes: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []IndexInfo
	for rows.Next() {
		var idx IndexInfo
		var cols string
		if err := rows.Scan(&idx.Name, &cols, &idx.IsUnique, &idx.Type); err != nil {
			return nil, err
		}
		// Parse PostgreSQL array format: {col1,col2}
		cols = strings.Trim(cols, "{}")
		if cols != "" {
			idx.Columns = strings.Split(cols, ",")
		}
		result = append(result, idx)
	}
	return result, rows.Err()
}

func (a *PostgresAdapter) ListForeignKeys(ctx context.Context, database, table string) ([]ForeignKeyInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT
			tc.constraint_name,
			kcu.column_name,
			ccu.table_name AS ref_table,
			ccu.column_name AS ref_column,
			rc.delete_rule,
			rc.update_rule
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
			ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema
		JOIN information_schema.constraint_column_usage ccu
			ON ccu.constraint_name = tc.constraint_name AND ccu.table_schema = tc.table_schema
		JOIN information_schema.referential_constraints rc
			ON rc.constraint_name = tc.constraint_name AND rc.constraint_schema = tc.table_schema
		WHERE tc.constraint_type = 'FOREIGN KEY' AND tc.table_name = $1 AND tc.table_schema = 'public'
		ORDER BY tc.constraint_name, kcu.ordinal_position`, table)
	if err != nil {
		return nil, fmt.Errorf("list foreign keys: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	fkMap := make(map[string]*ForeignKeyInfo)
	var order []string
	for rows.Next() {
		var name, col, refTable, refCol, onDelete, onUpdate string
		if err := rows.Scan(&name, &col, &refTable, &refCol, &onDelete, &onUpdate); err != nil {
			return nil, err
		}
		if fk, ok := fkMap[name]; ok {
			fk.Columns = append(fk.Columns, col)
			fk.RefColumns = append(fk.RefColumns, refCol)
		} else {
			fkMap[name] = &ForeignKeyInfo{
				Name: name, Columns: []string{col},
				RefTable: refTable, RefColumns: []string{refCol},
				OnDelete: onDelete, OnUpdate: onUpdate,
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

func (a *PostgresAdapter) ListRoutines(ctx context.Context, database string) ([]RoutineInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT routine_name, routine_type, COALESCE(routine_definition, '')
		FROM information_schema.routines
		WHERE routine_schema = 'public'
		ORDER BY routine_type, routine_name`)
	if err != nil {
		return nil, fmt.Errorf("list routines: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []RoutineInfo
	for rows.Next() {
		var r RoutineInfo
		if err := rows.Scan(&r.Name, &r.Type, &r.Definition); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (a *PostgresAdapter) getPrimaryKeyColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.attname
		FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = $1::regclass AND i.indisprimary
		ORDER BY array_position(i.indkey, a.attnum)`, table)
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

func (a *PostgresAdapter) GetTableData(ctx context.Context, database, table string, opts TableDataOptions) (*TableDataResult, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	if opts.Limit <= 0 {
		opts.Limit = 100
	}

	pkCols, err := a.getPrimaryKeyColumns(ctx, db, table)
	if err != nil {
		return nil, fmt.Errorf("get pk columns: %w", err)
	}

	// Count
	// #nosec G201 -- the identifier is escaped by quoteIdent and every value is a bound parameter
	countQ := fmt.Sprintf("SELECT COUNT(*) FROM %s", a.quoteIdent(table))
	var params []any
	whereClause, whereParams := a.buildFilterWhere(opts.Filters)
	if whereClause != "" {
		countQ += " WHERE " + whereClause
		params = append(params, whereParams...)
	}
	var total int64
	if err := db.QueryRowContext(ctx, countQ, params...).Scan(&total); err != nil {
		return nil, fmt.Errorf("count rows: %w", err)
	}

	// Data query
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("SELECT * FROM %s", a.quoteIdent(table))
	params = nil
	paramIdx := 1
	if whereClause != "" {
		query += " WHERE " + whereClause
		params = append(params, whereParams...)
		paramIdx = len(whereParams) + 1
	}
	if opts.SortBy != "" {
		query += fmt.Sprintf(" ORDER BY %s %s", a.quoteIdent(opts.SortBy), validSortDir(opts.SortDir))
	}
	query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", paramIdx, paramIdx+1)
	params = append(params, opts.Limit, opts.Offset)

	rows, err := db.QueryContext(ctx, query, params...)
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

func (a *PostgresAdapter) buildFilterWhere(filters []ColumnFilter) (string, []any) {
	if len(filters) == 0 {
		return "", nil
	}
	var clauses []string
	var params []any
	idx := 1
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
			clauses = append(clauses, fmt.Sprintf("%s %s $%d", a.quoteIdent(f.Column), op, idx))
			params = append(params, f.Value)
			idx++
		}
	}
	return strings.Join(clauses, " AND "), params
}

func (a *PostgresAdapter) UpdateRow(ctx context.Context, database, table string, primaryKey map[string]any, changes map[string]any) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	if len(primaryKey) == 0 {
		return fmt.Errorf("primary key required for update")
	}
	setClauses := make([]string, 0, len(changes))
	params := make([]any, 0, len(changes)+len(primaryKey))
	idx := 1
	for col, val := range changes {
		setClauses = append(setClauses, fmt.Sprintf("%s = $%d", a.quoteIdent(col), idx))
		params = append(params, val)
		idx++
	}
	whereClauses := make([]string, 0, len(primaryKey))
	for col, val := range primaryKey {
		whereClauses = append(whereClauses, fmt.Sprintf("%s = $%d", a.quoteIdent(col), idx))
		params = append(params, val)
		idx++
	}
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s",
		a.quoteIdent(table), strings.Join(setClauses, ", "), strings.Join(whereClauses, " AND "))
	_, err = db.ExecContext(ctx, query, params...)
	return err
}

func (a *PostgresAdapter) InsertRow(ctx context.Context, database, table string, values map[string]any) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	cols := make([]string, 0, len(values))
	placeholders := make([]string, 0, len(values))
	params := make([]any, 0, len(values))
	idx := 1
	for col, val := range values {
		cols = append(cols, a.quoteIdent(col))
		placeholders = append(placeholders, fmt.Sprintf("$%d", idx))
		params = append(params, val)
		idx++
	}
	// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		a.quoteIdent(table), strings.Join(cols, ", "), strings.Join(placeholders, ", "))
	_, err = db.ExecContext(ctx, query, params...)
	return err
}

func (a *PostgresAdapter) DeleteRows(ctx context.Context, database, table string, primaryKeys []map[string]any) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	for _, pk := range primaryKeys {
		whereClauses := make([]string, 0, len(pk))
		params := make([]any, 0, len(pk))
		idx := 1
		for col, val := range pk {
			whereClauses = append(whereClauses, fmt.Sprintf("%s = $%d", a.quoteIdent(col), idx))
			params = append(params, val)
			idx++
		}
		// #nosec G201 -- identifiers are escaped by quoteIdent and every value is a bound parameter
		query := fmt.Sprintf("DELETE FROM %s WHERE %s",
			a.quoteIdent(table), strings.Join(whereClauses, " AND "))
		if _, err := db.ExecContext(ctx, query, params...); err != nil {
			return fmt.Errorf("delete row: %w", err)
		}
	}
	return nil
}

func (a *PostgresAdapter) ExecuteQuery(ctx context.Context, database, sqlStr string) (*QueryResult, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	if isSelectQuery(sqlStr) {
		rows, err := db.QueryContext(ctx, sqlStr)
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
	result, err := db.ExecContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}
	affected, _ := result.RowsAffected()
	return &QueryResult{
		RowsAffected: affected, ExecutionTime: time.Since(start).Milliseconds(), IsSelect: false,
	}, nil
}

func (a *PostgresAdapter) ListSlowQueries(ctx context.Context, database string, limit int) ([]SlowQueryInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`
		SELECT
			queryid::text,
			query,
			calls,
			ROUND(total_exec_time::numeric, 3),
			ROUND(mean_exec_time::numeric, 3),
			ROUND(max_exec_time::numeric, 3),
			rows,
			rows,
			'',
			''
		FROM pg_stat_statements
		WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		ORDER BY mean_exec_time DESC, calls DESC
		LIMIT %d`, clampSlowQueryLimit(limit)))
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

func (a *PostgresAdapter) CreateDatabase(ctx context.Context, name, charset, collation string) error {
	query := fmt.Sprintf("CREATE DATABASE %s", a.quoteIdent(name))
	if charset != "" {
		query += fmt.Sprintf(" ENCODING '%s'", charset)
	}
	if collation != "" {
		query += fmt.Sprintf(" LC_COLLATE '%s'", collation)
	}
	_, err := a.db.ExecContext(ctx, query)
	return err
}

func (a *PostgresAdapter) DropDatabase(ctx context.Context, name string) error {
	// Force disconnect other clients
	//nolint:errcheck // best-effort disconnect of other clients
	a.db.ExecContext(ctx, fmt.Sprintf(`
		SELECT pg_terminate_backend(pid)
		FROM pg_stat_activity
		WHERE datname = '%s' AND pid <> pg_backend_pid()`, strings.ReplaceAll(name, "'", "''")))

	_, err := a.db.ExecContext(ctx, "DROP DATABASE "+a.quoteIdent(name))
	return err
}

func (a *PostgresAdapter) CreateTable(ctx context.Context, database string, def TableDefinition) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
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
		if i < len(def.Columns)-1 || len(def.PrimaryKey) > 0 || len(def.Indexes) > 0 || len(def.ForeignKeys) > 0 {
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
		fmt.Fprintf(&b, "  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			a.quoteIdent(fk.Name), strings.Join(quotedCols, ", "),
			a.quoteIdent(fk.RefTable), strings.Join(quotedRefCols, ", "))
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

	if _, err := db.ExecContext(ctx, b.String()); err != nil {
		return err
	}

	// Create indexes separately (PostgreSQL indexes are outside CREATE TABLE)
	for _, idx := range def.Indexes {
		if err := a.CreateIndex(ctx, database, def.Name, idx); err != nil {
			return fmt.Errorf("create index %s: %w", idx.Name, err)
		}
	}

	// Add comment if provided
	if def.Comment != "" {
		db.ExecContext(ctx, fmt.Sprintf("COMMENT ON TABLE %s IS '%s'", //nolint:errcheck
			a.quoteIdent(def.Name), strings.ReplaceAll(def.Comment, "'", "''")))
	}

	return nil
}

func (a *PostgresAdapter) AlterTable(ctx context.Context, database, table string, changes []AlterChange) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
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
		case "modify_column":
			if change.Column == nil {
				continue
			}
			query = prefix + fmt.Sprintf(" ALTER COLUMN %s TYPE %s", a.quoteIdent(change.Column.Name), change.Column.DataType)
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
		case "add_index":
			if change.Index == nil {
				continue
			}
			if err := a.CreateIndex(ctx, database, table, *change.Index); err != nil {
				return err
			}
			continue
		case "drop_index":
			if change.OldName == "" {
				continue
			}
			query = "DROP INDEX " + a.quoteIdent(change.OldName)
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
			query = prefix + " DROP CONSTRAINT " + a.quoteIdent(change.OldName)
		default:
			continue
		}
		if _, err := db.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("alter table (%s): %w", change.Type, err)
		}
	}
	return nil
}

func (a *PostgresAdapter) DropTable(ctx context.Context, database, table string) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "DROP TABLE "+a.quoteIdent(table))
	return err
}

func (a *PostgresAdapter) CreateIndex(ctx context.Context, database, table string, def IndexDefinition) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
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
	_, err = db.ExecContext(ctx, query)
	return err
}

func (a *PostgresAdapter) DropIndex(ctx context.Context, database, table, indexName string) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "DROP INDEX "+a.quoteIdent(indexName))
	return err
}

func (a *PostgresAdapter) ExportTableCSV(ctx context.Context, database, table string, w io.Writer) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	query := fmt.Sprintf("SELECT * FROM %s", a.quoteIdent(table))
	return exportCSV(ctx, db, query, w)
}

func (a *PostgresAdapter) ExportTableSQL(ctx context.Context, database, table string, w io.Writer) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	query := fmt.Sprintf("SELECT * FROM %s", a.quoteIdent(table))
	return exportInsertStatements(ctx, db, query, table, a.quoteIdent, postgresLiteral, w)
}

func postgresLiteral(v any, dbType string) string {
	switch val := v.(type) {
	case time.Time:
		return val.Format("'" + time.RFC3339Nano + "'")
	case []byte:
		if dbType == "BYTEA" {
			return fmt.Sprintf(`'\x%x'`, val)
		}
		return quoteStringValue(string(val))
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return quoteStringValue(fmt.Sprint(val))
		}
	}
	return quoteStringValue(v)
}

func (a *PostgresAdapter) GetTableDDL(ctx context.Context, database, table string) (string, error) {
	db, err := a.connFor(database)
	if err != nil {
		return "", err
	}

	// PostgreSQL doesn't have SHOW CREATE TABLE — reconstruct from catalog
	cols, err := a.ListColumns(ctx, database, table)
	if err != nil {
		return "", err
	}

	// Get primary key columns
	pkCols, _ := a.getPrimaryKeyColumns(ctx, db, table)
	pkSet := make(map[string]bool, len(pkCols))
	for _, c := range pkCols {
		pkSet[c] = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (\n", a.quoteIdent(table))
	for i, col := range cols {
		colType, colDefault := pgResolveSerialType(col)
		b.WriteString("  " + a.quoteIdent(col.Name) + " " + colType)
		if !col.Nullable {
			b.WriteString(" NOT NULL")
		}
		if colDefault != "" {
			b.WriteString(" DEFAULT " + colDefault)
		}
		if i < len(cols)-1 || len(pkCols) > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	if len(pkCols) > 0 {
		quoted := make([]string, len(pkCols))
		for i, c := range pkCols {
			quoted[i] = a.quoteIdent(c)
		}
		fmt.Fprintf(&b, "  PRIMARY KEY (%s)\n", strings.Join(quoted, ", "))
	}
	b.WriteString(");")
	return b.String(), nil
}

func (a *PostgresAdapter) SupportsExtensions() bool { return true }

func (a *PostgresAdapter) ListExtensions(ctx context.Context, database string) ([]ExtensionInfo, error) {
	db, err := a.connFor(database)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT
			ae.name,
			COALESCE(ae.default_version, '') AS default_version,
			COALESCE(ae.installed_version, '') AS installed_version,
			COALESCE(ae.comment, '') AS comment
		FROM pg_available_extensions ae
		ORDER BY ae.name`)
	if err != nil {
		return nil, fmt.Errorf("list extensions: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var result []ExtensionInfo
	for rows.Next() {
		var e ExtensionInfo
		if err := rows.Scan(&e.Name, &e.DefaultVersion, &e.InstalledVersion, &e.Comment); err != nil {
			return nil, err
		}
		e.Installed = e.InstalledVersion != ""
		result = append(result, e)
	}
	return result, rows.Err()
}

func (a *PostgresAdapter) EnableExtension(ctx context.Context, database, name string) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "CREATE EXTENSION IF NOT EXISTS "+a.quoteIdent(name))
	return err
}

func (a *PostgresAdapter) DisableExtension(ctx context.Context, database, name string) error {
	db, err := a.connFor(database)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "DROP EXTENSION IF EXISTS "+a.quoteIdent(name)+" CASCADE")
	return err
}

// pgResolveSerialType detects serial-like columns (nextval default) and
// returns the appropriate SERIAL type so sequences are auto-created on import.
func pgResolveSerialType(col ColumnInfo) (dataType string, defaultVal string) {
	if col.DefaultValue != nil && strings.HasPrefix(*col.DefaultValue, "nextval(") {
		switch col.DataType {
		case "bigint":
			return "BIGSERIAL", ""
		case "smallint":
			return "SMALLSERIAL", ""
		default:
			return "SERIAL", ""
		}
	}
	// Identity columns
	if col.IsAutoIncrement {
		switch col.DataType {
		case "bigint":
			return "BIGSERIAL", ""
		case "smallint":
			return "SMALLSERIAL", ""
		default:
			return "SERIAL", ""
		}
	}
	def := ""
	if col.DefaultValue != nil {
		def = *col.DefaultValue
	}
	return col.DataType, def
}

func (a *PostgresAdapter) GetServerInfo(ctx context.Context) (*ServerInfo, error) {
	info := &ServerInfo{Engine: "postgresql"}
	a.db.QueryRowContext(ctx, "SELECT version()").Scan(&info.Version)     //nolint:errcheck
	a.db.QueryRowContext(ctx, "SHOW server_encoding").Scan(&info.Charset) //nolint:errcheck
	a.db.QueryRowContext(ctx, "SHOW lc_collate").Scan(&info.Collation)    //nolint:errcheck
	return info, nil
}
