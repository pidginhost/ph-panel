package adapter

import (
	"context"
	"io"
)

// DatabaseInfo represents metadata about a database.
type DatabaseInfo struct {
	Name       string `json:"name"`
	SizeBytes  int64  `json:"size_bytes"`
	TableCount int    `json:"table_count"`
	Charset    string `json:"charset"`
	Collation  string `json:"collation"`
}

// TableInfo represents metadata about a table.
type TableInfo struct {
	Name     string `json:"name"`
	RowCount int64  `json:"row_count"`
	DataSize int64  `json:"data_size"`
	Comment  string `json:"comment"`
	Engine   string `json:"engine"`
}

// ViewInfo represents metadata about a view.
type ViewInfo struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

// ColumnInfo represents metadata about a table column.
type ColumnInfo struct {
	Name            string  `json:"name"`
	DataType        string  `json:"data_type"`
	Nullable        bool    `json:"nullable"`
	DefaultValue    *string `json:"default_value"`
	IsPrimaryKey    bool    `json:"is_primary_key"`
	IsAutoIncrement bool    `json:"is_auto_increment"`
	MaxLength       *int64  `json:"max_length"`
	Comment         string  `json:"comment"`
	OrdinalPosition int     `json:"ordinal_position"`
}

// IndexInfo represents metadata about a table index.
type IndexInfo struct {
	Name     string   `json:"name"`
	Columns  []string `json:"columns"`
	IsUnique bool     `json:"is_unique"`
	Type     string   `json:"type"` // BTREE, HASH, FULLTEXT, etc.
}

// ForeignKeyInfo represents a foreign key constraint.
type ForeignKeyInfo struct {
	Name        string   `json:"name"`
	Columns     []string `json:"columns"`
	RefTable    string   `json:"ref_table"`
	RefColumns  []string `json:"ref_columns"`
	OnDelete    string   `json:"on_delete"`
	OnUpdate    string   `json:"on_update"`
	RefDatabase string   `json:"ref_database,omitempty"`
}

// RoutineInfo represents a stored procedure or function.
type RoutineInfo struct {
	Name       string `json:"name"`
	Type       string `json:"type"` // "PROCEDURE" or "FUNCTION"
	Definition string `json:"definition"`
}

// ColumnMeta is lightweight column metadata returned with query results.
type ColumnMeta struct {
	Name     string `json:"name"`
	DataType string `json:"data_type"`
}

// TableDataOptions controls table data retrieval.
type TableDataOptions struct {
	Offset  int            `json:"offset"`
	Limit   int            `json:"limit"`
	SortBy  string         `json:"sort_by"`
	SortDir string         `json:"sort_dir"` // "asc" or "desc"
	Filters []ColumnFilter `json:"filters"`
}

// ColumnFilter defines a single column filter condition.
type ColumnFilter struct {
	Column   string `json:"column"`
	Operator string `json:"operator"` // "=", "!=", "LIKE", ">", "<", ">=", "<=", "IS NULL", "IS NOT NULL"
	Value    string `json:"value"`
}

// TableDataResult is the response from GetTableData.
type TableDataResult struct {
	Columns           []ColumnMeta     `json:"columns"`
	Rows              []map[string]any `json:"rows"`
	TotalRows         int64            `json:"total_rows"`
	PrimaryKeyColumns []string         `json:"primary_key_columns"`
}

// QueryResult is the response from ExecuteQuery.
type QueryResult struct {
	Columns       []ColumnMeta     `json:"columns"`
	Rows          []map[string]any `json:"rows"`
	RowsAffected  int64            `json:"rows_affected"`
	ExecutionTime int64            `json:"execution_time_ms"`
	IsSelect      bool             `json:"is_select"`
}

// SlowQueryInfo is a normalized slow-query/statements summary row.
type SlowQueryInfo struct {
	Digest       string  `json:"digest"`
	Sample       string  `json:"sample"`
	Count        int64   `json:"count"`
	TotalTimeMS  float64 `json:"total_time_ms"`
	AvgTimeMS    float64 `json:"avg_time_ms"`
	MaxTimeMS    float64 `json:"max_time_ms"`
	RowsExamined int64   `json:"rows_examined"`
	RowsSent     int64   `json:"rows_sent"`
	FirstSeen    string  `json:"first_seen"`
	LastSeen     string  `json:"last_seen"`
}

// ServerInfo holds metadata about the database server.
type ServerInfo struct {
	Version   string `json:"version"`
	Engine    string `json:"engine"` // "mysql", "mariadb", "postgresql", "sqlite"
	Charset   string `json:"charset"`
	Collation string `json:"collation"`
	Uptime    int64  `json:"uptime"`
}

// ExtensionInfo holds metadata about a database extension.
type ExtensionInfo struct {
	Name             string `json:"name"`
	InstalledVersion string `json:"installed_version"` // empty if not installed
	DefaultVersion   string `json:"default_version"`
	Comment          string `json:"comment"`
	Installed        bool   `json:"installed"`
}

// ColumnDef defines a column for table creation.
type ColumnDef struct {
	Name          string  `json:"name"`
	DataType      string  `json:"data_type"`
	Length        *int64  `json:"length,omitempty"`
	Precision     *int    `json:"precision,omitempty"`
	Scale         *int    `json:"scale,omitempty"`
	Nullable      bool    `json:"nullable"`
	DefaultValue  *string `json:"default_value,omitempty"`
	AutoIncrement bool    `json:"auto_increment"`
	Comment       string  `json:"comment,omitempty"`
}

// IndexDefinition defines an index for table creation.
type IndexDefinition struct {
	Name     string   `json:"name"`
	Columns  []string `json:"columns"`
	IsUnique bool     `json:"is_unique"`
	Type     string   `json:"type,omitempty"` // BTREE, HASH, FULLTEXT
}

// ForeignKeyDefinition defines a foreign key for table creation.
type ForeignKeyDefinition struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
	OnDelete   string   `json:"on_delete"` // CASCADE, SET NULL, RESTRICT, NO ACTION
	OnUpdate   string   `json:"on_update"`
}

// TableDefinition defines a complete table for creation.
type TableDefinition struct {
	Name        string                 `json:"name"`
	Columns     []ColumnDef            `json:"columns"`
	PrimaryKey  []string               `json:"primary_key"`
	Indexes     []IndexDefinition      `json:"indexes"`
	ForeignKeys []ForeignKeyDefinition `json:"foreign_keys"`
	Engine      string                 `json:"engine,omitempty"` // MySQL: InnoDB, MyISAM
	Charset     string                 `json:"charset,omitempty"`
	Collation   string                 `json:"collation,omitempty"`
	Comment     string                 `json:"comment,omitempty"`
}

// AlterChange represents a single change in an ALTER TABLE operation.
type AlterChange struct {
	Type       string                `json:"type"` // "add_column", "modify_column", "drop_column", "rename_column", "add_index", "drop_index", "add_fk", "drop_fk"
	Column     *ColumnDef            `json:"column,omitempty"`
	OldName    string                `json:"old_name,omitempty"`
	NewName    string                `json:"new_name,omitempty"`
	Index      *IndexDefinition      `json:"index,omitempty"`
	ForeignKey *ForeignKeyDefinition `json:"foreign_key,omitempty"`
}

// DatabaseAdapter defines the interface for all database operations.
// Implementations include MySQL/MariaDB, PostgreSQL, and SQLite.
type DatabaseAdapter interface {
	// Ping checks the database connection is alive.
	Ping(ctx context.Context) error

	// Close closes the database connection.
	Close() error

	// DriverName returns the adapter's driver identifier.
	DriverName() string // "mysql", "postgresql", "sqlite"

	// ListDatabases returns all accessible databases.
	ListDatabases(ctx context.Context) ([]DatabaseInfo, error)

	// ListTables returns all tables in the given database.
	ListTables(ctx context.Context, database string) ([]TableInfo, error)

	// ListViews returns all views in the given database.
	ListViews(ctx context.Context, database string) ([]ViewInfo, error)

	// ListColumns returns all columns for a table.
	ListColumns(ctx context.Context, database, table string) ([]ColumnInfo, error)

	// ListIndexes returns all indexes for a table.
	ListIndexes(ctx context.Context, database, table string) ([]IndexInfo, error)

	// ListForeignKeys returns all foreign key constraints for a table.
	ListForeignKeys(ctx context.Context, database, table string) ([]ForeignKeyInfo, error)

	// ListRoutines returns stored procedures and functions.
	ListRoutines(ctx context.Context, database string) ([]RoutineInfo, error)

	// GetTableData returns paginated, sortable, filterable table data.
	GetTableData(ctx context.Context, database, table string, opts TableDataOptions) (*TableDataResult, error)

	// UpdateRow updates a single row identified by its primary key values.
	UpdateRow(ctx context.Context, database, table string, primaryKey map[string]any, changes map[string]any) error

	// InsertRow inserts a new row into the table.
	InsertRow(ctx context.Context, database, table string, values map[string]any) error

	// DeleteRows deletes rows identified by their primary key values.
	DeleteRows(ctx context.Context, database, table string, primaryKeys []map[string]any) error

	// ExecuteQuery executes arbitrary SQL and returns the result.
	ExecuteQuery(ctx context.Context, database, sql string) (*QueryResult, error)

	// ListSlowQueries returns normalized slow statement summaries for a database.
	ListSlowQueries(ctx context.Context, database string, limit int) ([]SlowQueryInfo, error)

	// CreateDatabase creates a new database.
	CreateDatabase(ctx context.Context, name, charset, collation string) error

	// DropDatabase drops a database.
	DropDatabase(ctx context.Context, name string) error

	// CreateTable creates a new table from a definition.
	CreateTable(ctx context.Context, database string, def TableDefinition) error

	// AlterTable applies changes to an existing table.
	AlterTable(ctx context.Context, database, table string, changes []AlterChange) error

	// DropTable drops a table.
	DropTable(ctx context.Context, database, table string) error

	// CreateIndex creates an index on a table.
	CreateIndex(ctx context.Context, database, table string, def IndexDefinition) error

	// DropIndex drops an index from a table.
	DropIndex(ctx context.Context, database, table, indexName string) error

	// ExportTableCSV writes table data as CSV to the writer.
	ExportTableCSV(ctx context.Context, database, table string, w io.Writer) error

	// ExportTableSQL writes table data as INSERT statements to the writer.
	ExportTableSQL(ctx context.Context, database, table string, w io.Writer) error

	// GetTableDDL returns the CREATE TABLE statement for a table.
	GetTableDDL(ctx context.Context, database, table string) (string, error)

	// GetServerInfo returns metadata about the database server.
	GetServerInfo(ctx context.Context) (*ServerInfo, error)

	// SupportsExtensions returns true if this engine supports database extensions.
	SupportsExtensions() bool

	// ListExtensions returns available and installed extensions for a database.
	ListExtensions(ctx context.Context, database string) ([]ExtensionInfo, error)

	// EnableExtension installs/enables an extension in the given database.
	EnableExtension(ctx context.Context, database, name string) error

	// DisableExtension uninstalls/disables an extension from the given database.
	DisableExtension(ctx context.Context, database, name string) error
}
