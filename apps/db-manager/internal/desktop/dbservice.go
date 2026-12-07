package desktop

import (
	"bytes"
	"context"
	"errors"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
)

var errNotConnected = errors.New("no active connection")

// Version is set at build time via ldflags.
var Version = "dev"

// DBService exposes database operations to the Wails frontend.
type DBService struct {
	ctx        context.Context
	adapter    adapter.DatabaseAdapter
	logService *LogService
}

// GetVersion returns the application version.
func (s *DBService) GetVersion() string {
	return Version
}

func NewDBService() *DBService {
	return &DBService{}
}

func (s *DBService) SetLogService(ls *LogService) {
	s.logService = ls
}

// ServiceStartup keeps the application context for adapter calls.
func (s *DBService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.ctx = ctx
	return nil
}

func (s *DBService) IsConnected() bool {
	return s.adapter != nil
}

func (s *DBService) DriverName() string {
	if s.adapter == nil {
		return ""
	}
	return s.adapter.DriverName()
}

// ConnectMySQL creates a MySQL adapter.
func (s *DBService) ConnectMySQL(host string, port int, username, password string) error {
	a, err := adapter.NewMySQLAdapter(adapter.MySQLConfig{
		Host: host, Port: port, Username: username, Password: password,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectPostgreSQL creates a PostgreSQL adapter.
func (s *DBService) ConnectPostgreSQL(host string, port int, username, password, sslMode string) error {
	a, err := adapter.NewPostgresAdapter(adapter.PostgresConfig{
		Host: host, Port: port, Username: username, Password: password, SSLMode: sslMode,
	})
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

// ConnectSQLite creates a SQLite adapter.
func (s *DBService) ConnectSQLite(filePath string) error {
	a, err := adapter.NewSQLiteAdapter(filePath)
	if err != nil {
		return err
	}
	s.setAdapter(a)
	return nil
}

func (s *DBService) Disconnect() {
	if s.adapter != nil {
		s.adapter.Close() //nolint:errcheck
		s.adapter = nil
	}
}

func (s *DBService) setAdapter(a adapter.DatabaseAdapter) {
	if s.adapter != nil {
		s.adapter.Close() //nolint:errcheck
	}
	s.adapter = a
}

func (s *DBService) ensureConnected() error {
	if s.adapter == nil {
		return errNotConnected
	}
	return nil
}

// --- Database browsing ---

func (s *DBService) ListDatabases() ([]adapter.DatabaseInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListDatabases(s.ctx)
}

func (s *DBService) ListTables(database string) ([]adapter.TableInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListTables(s.ctx, database)
}

func (s *DBService) ListViews(database string) ([]adapter.ViewInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListViews(s.ctx, database)
}

func (s *DBService) ListColumns(database, table string) ([]adapter.ColumnInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListColumns(s.ctx, database, table)
}

func (s *DBService) ListIndexes(database, table string) ([]adapter.IndexInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListIndexes(s.ctx, database, table)
}

func (s *DBService) ListForeignKeys(database, table string) ([]adapter.ForeignKeyInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListForeignKeys(s.ctx, database, table)
}

func (s *DBService) ListRoutines(database string) ([]adapter.RoutineInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListRoutines(s.ctx, database)
}

// --- Data operations ---

func (s *DBService) GetTableData(database, table string, opts adapter.TableDataOptions) (*adapter.TableDataResult, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.GetTableData(s.ctx, database, table, opts)
}

func (s *DBService) UpdateRow(database, table string, primaryKey map[string]any, changes map[string]any) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.UpdateRow(s.ctx, database, table, primaryKey, changes)
}

func (s *DBService) InsertRow(database, table string, values map[string]any) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.InsertRow(s.ctx, database, table, values)
}

func (s *DBService) DeleteRows(database, table string, primaryKeys []map[string]any) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DeleteRows(s.ctx, database, table, primaryKeys)
}

// --- SQL execution ---

func (s *DBService) ExecuteQuery(database, sql string) (*adapter.QueryResult, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ExecuteQuery(s.ctx, database, sql)
}

func (s *DBService) ListSlowQueries(database string, limit int) ([]adapter.SlowQueryInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListSlowQueries(s.ctx, database, limit)
}

// --- DDL ---

func (s *DBService) CreateDatabase(name, charset, collation string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.CreateDatabase(s.ctx, name, charset, collation)
}

func (s *DBService) DropDatabase(name string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DropDatabase(s.ctx, name)
}

func (s *DBService) CreateTable(database string, def adapter.TableDefinition) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.CreateTable(s.ctx, database, def)
}

func (s *DBService) AlterTable(database, table string, changes []adapter.AlterChange) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.AlterTable(s.ctx, database, table, changes)
}

func (s *DBService) DropTable(database, table string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DropTable(s.ctx, database, table)
}

func (s *DBService) CreateIndex(database, table string, def adapter.IndexDefinition) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.CreateIndex(s.ctx, database, table, def)
}

func (s *DBService) DropIndex(database, table, indexName string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DropIndex(s.ctx, database, table, indexName)
}

// --- Export ---

func (s *DBService) ExportTableCSV(database, table string) (string, error) {
	if err := s.ensureConnected(); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := s.adapter.ExportTableCSV(s.ctx, database, table, &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (s *DBService) ExportTableSQL(database, table string) (string, error) {
	if err := s.ensureConnected(); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := s.adapter.ExportTableSQL(s.ctx, database, table, &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// --- Metadata ---

func (s *DBService) GetTableDDL(database, table string) (string, error) {
	if err := s.ensureConnected(); err != nil {
		return "", err
	}
	return s.adapter.GetTableDDL(s.ctx, database, table)
}

func (s *DBService) GetServerInfo() (*adapter.ServerInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.GetServerInfo(s.ctx)
}

func (s *DBService) SupportsExtensions() bool {
	if s.adapter == nil {
		return false
	}
	return s.adapter.SupportsExtensions()
}

func (s *DBService) ListExtensions(database string) ([]adapter.ExtensionInfo, error) {
	if err := s.ensureConnected(); err != nil {
		return nil, err
	}
	return s.adapter.ListExtensions(s.ctx, database)
}

func (s *DBService) EnableExtension(database, name string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.EnableExtension(s.ctx, database, name)
}

func (s *DBService) DisableExtension(database, name string) error {
	if err := s.ensureConnected(); err != nil {
		return err
	}
	return s.adapter.DisableExtension(s.ctx, database, name)
}
