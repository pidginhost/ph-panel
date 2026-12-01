import type { DatabaseManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";
import { callService } from "./runtime";
import type {
  TableDataOptions,
  TableDefinition,
  IndexDefinition,
  AlterChange,
  Connection,
  Preferences,
} from "./types";

export const desktopDatabaseAPI: DatabaseManagerAPI = {
  isConnected: () => callService("DBService.IsConnected"),
  driverName: () => callService("DBService.DriverName"),
  connectMySQL: (host: string, port: number, username: string, password: string) =>
    callService("DBService.ConnectMySQL", host, port, username, password),
  connectPostgreSQL: (host: string, port: number, username: string, password: string, sslMode: string) =>
    callService("DBService.ConnectPostgreSQL", host, port, username, password, sslMode),
  connectSQLite: (filePath: string) =>
    callService("DBService.ConnectSQLite", filePath),
  disconnect: () => callService("DBService.Disconnect"),

  listDatabases: () => callService("DBService.ListDatabases"),
  listTables: (database: string) => callService("DBService.ListTables", database),
  listViews: (database: string) => callService("DBService.ListViews", database),
  listColumns: (database: string, table: string) => callService("DBService.ListColumns", database, table),
  listIndexes: (database: string, table: string) => callService("DBService.ListIndexes", database, table),
  listForeignKeys: (database: string, table: string) => callService("DBService.ListForeignKeys", database, table),
  listRoutines: (database: string) => callService("DBService.ListRoutines", database),

  getTableData: (database: string, table: string, opts: TableDataOptions) =>
    callService("DBService.GetTableData", database, table, opts),
  updateRow: (database: string, table: string, pk: Record<string, unknown>, changes: Record<string, unknown>) =>
    callService("DBService.UpdateRow", database, table, pk, changes),
  insertRow: (database: string, table: string, values: Record<string, unknown>) =>
    callService("DBService.InsertRow", database, table, values),
  deleteRows: (database: string, table: string, pks: Record<string, unknown>[]) =>
    callService("DBService.DeleteRows", database, table, pks),

  executeQuery: (database: string, sql: string) =>
    callService("DBService.ExecuteQuery", database, sql),
  listSlowQueries: (database: string, limit = 20) =>
    callService("DBService.ListSlowQueries", database, limit),

  createDatabase: (name: string, charset: string, collation: string) =>
    callService("DBService.CreateDatabase", name, charset, collation),
  dropDatabase: (name: string) => callService("DBService.DropDatabase", name),
  createTable: (database: string, def: TableDefinition) =>
    callService("DBService.CreateTable", database, def),
  alterTable: (database: string, table: string, changes: AlterChange[]) =>
    callService("DBService.AlterTable", database, table, changes),
  dropTable: (database: string, table: string) =>
    callService("DBService.DropTable", database, table),
  createIndex: (database: string, table: string, def: IndexDefinition) =>
    callService("DBService.CreateIndex", database, table, def),
  dropIndex: (database: string, table: string, indexName: string) =>
    callService("DBService.DropIndex", database, table, indexName),

  exportTableCSV: (database: string, table: string) =>
    callService("DBService.ExportTableCSV", database, table),
  exportTableSQL: (database: string, table: string) =>
    callService("DBService.ExportTableSQL", database, table),
  getTableDDL: (database: string, table: string) =>
    callService("DBService.GetTableDDL", database, table),
  getServerInfo: () => callService("DBService.GetServerInfo"),

  exportDatabase: (database: string) =>
    callService("DBService.ExportDatabase", database),
  importDatabase: (database: string, dropFirst: boolean) =>
    callService("DBService.ImportDatabase", database, dropFirst),

  supportsExtensions: () => callService("DBService.SupportsExtensions"),
  listExtensions: (database: string) =>
    callService("DBService.ListExtensions", database),
  enableExtension: (database: string, name: string) =>
    callService("DBService.EnableExtension", database, name),
  disableExtension: (database: string, name: string) =>
    callService("DBService.DisableExtension", database, name),
};

export const desktopPreferencesAPI: PreferencesAPI = {
  getPreferences: () => callService("PreferenceService.GetPreferences"),
  setPreferences: (prefs: Preferences) => callService("PreferenceService.SetPreferences", prefs),
};

export const desktopConnectionsAPI: ConnectionsAPI = {
  listConnections: () => callService("ConnectionService.ListConnections"),
  getConnection: (id: string) => callService("ConnectionService.GetConnection", id),
  saveConnection: (conn: Connection) => callService("ConnectionService.SaveConnection", conn),
  deleteConnection: (id: string) => callService("ConnectionService.DeleteConnection", id),
  testConnection: (conn: Connection) => callService("ConnectionService.TestConnection", conn),
};
