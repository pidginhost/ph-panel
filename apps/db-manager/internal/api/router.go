package api

import (
	"fmt"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

var Version = "dev"

// NewRouter creates the full router for web mode with session-based access.
func NewRouter(cfg appsdk.AppConfig) *chi.Mux {
	store := appsdk.NewStore[adapter.DatabaseAdapter]()
	return appsdk.NewRouter(cfg, store, adapterFromCredentials, mountRoutes)
}

// mountRoutes registers the database API on the session-scoped router.
func mountRoutes(r chi.Router) {
	// Database browsing
	r.Get("/databases", HandleListDatabases)
	r.Post("/databases", HandleCreateDatabase)
	r.Delete("/databases/{db}", HandleDropDatabase)
	r.Get("/databases/{db}/tables", HandleListTables)
	r.Get("/databases/{db}/views", HandleListViews)
	r.Get("/databases/{db}/routines", HandleListRoutines)
	r.Get("/databases/{db}/slow-queries", HandleListSlowQueries)

	// Table operations
	r.Post("/databases/{db}/tables", HandleCreateTable)
	r.Put("/databases/{db}/tables/{table}", HandleAlterTable)
	r.Delete("/databases/{db}/tables/{table}", HandleDropTable)
	r.Get("/databases/{db}/tables/{table}/columns", HandleListColumns)
	r.Get("/databases/{db}/tables/{table}/indexes", HandleListIndexes)
	r.Get("/databases/{db}/tables/{table}/fk", HandleListForeignKeys)
	r.Get("/databases/{db}/tables/{table}/ddl", HandleGetTableDDL)

	// Data operations
	r.Post("/databases/{db}/tables/{table}/data", HandleGetTableData)
	r.Put("/databases/{db}/tables/{table}/rows", HandleUpdateRow)
	r.Post("/databases/{db}/tables/{table}/rows", HandleInsertRow)
	r.Delete("/databases/{db}/tables/{table}/rows", HandleDeleteRows)

	// Export
	r.Get("/databases/{db}/tables/{table}/export/csv", HandleExportCSV)
	r.Get("/databases/{db}/tables/{table}/export/sql", HandleExportSQL)

	// SQL execution
	r.Post("/query/{db}", HandleExecuteQuery)

	// Server info
	r.Get("/server-info", HandleGetServerInfo)
}

// adapterFromCredentials builds a DatabaseAdapter from JWT credential claims.
// The panel issues bootstrap credentials in two shapes:
//   - "driver" / "host" / "port" / ... — a stored connection, with a
//     per-engine direct adapter on the wire.
//   - "protocol":"agent" / "panel_url" / "api_token" — the
//     newer pass-through shape that proxies SQL via the panel to
//     the tenant's agent FileService cousin (DatabaseService). No
//     direct DB connection from this process; tenant credentials
//     stay on the agent.
func adapterFromCredentials(creds map[string]any) (adapter.DatabaseAdapter, error) {
	if proto, _ := creds["protocol"].(string); proto == "agent" {
		panelURL, _ := creds["panel_url"].(string)
		token, _ := creds["api_token"].(string)
		database, _ := creds["database"].(string)
		return adapter.NewAgentAdapter(panelURL, token, database)
	}

	driver, _ := creds["driver"].(string)
	host, _ := creds["host"].(string)
	username, _ := creds["username"].(string)
	password, _ := creds["password"].(string)

	port := 0
	if p, ok := creds["port"].(float64); ok {
		port = int(p)
	}

	switch driver {
	case "mysql":
		return adapter.NewMySQLAdapter(adapter.MySQLConfig{
			Host: host, Port: port, Username: username, Password: password,
		})
	case "postgresql":
		sslMode, _ := creds["ssl_mode"].(string)
		return adapter.NewPostgresAdapter(adapter.PostgresConfig{
			Host: host, Port: port, Username: username, Password: password, SSLMode: sslMode,
		})
	default:
		return nil, fmt.Errorf("unsupported driver: %q", driver)
	}
}
