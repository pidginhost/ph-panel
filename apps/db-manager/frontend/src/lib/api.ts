import type {
  DatabaseInfo,
  TableInfo,
  ViewInfo,
  ColumnInfo,
  IndexInfo,
  ForeignKeyInfo,
  RoutineInfo,
  TableDataOptions,
  TableDataResult,
  QueryResult,
  SlowQueryInfo,
  ServerInfo,
  Preferences,
  Connection,
  TableDefinition,
  IndexDefinition,
  AlterChange,
  ExtensionInfo,
} from "./types";

export interface DatabaseManagerAPI {
  isConnected(): Promise<boolean>;
  driverName(): Promise<string>;
  connectMySQL(host: string, port: number, username: string, password: string): Promise<void>;
  connectPostgreSQL(host: string, port: number, username: string, password: string, sslMode: string): Promise<void>;
  connectSQLite(filePath: string): Promise<void>;
  disconnect(): Promise<void>;

  listDatabases(): Promise<DatabaseInfo[]>;
  listTables(database: string): Promise<TableInfo[]>;
  listViews(database: string): Promise<ViewInfo[]>;
  listColumns(database: string, table: string): Promise<ColumnInfo[]>;
  listIndexes(database: string, table: string): Promise<IndexInfo[]>;
  listForeignKeys(database: string, table: string): Promise<ForeignKeyInfo[]>;
  listRoutines(database: string): Promise<RoutineInfo[]>;

  getTableData(database: string, table: string, opts: TableDataOptions): Promise<TableDataResult>;
  updateRow(database: string, table: string, pk: Record<string, unknown>, changes: Record<string, unknown>): Promise<void>;
  insertRow(database: string, table: string, values: Record<string, unknown>): Promise<void>;
  deleteRows(database: string, table: string, pks: Record<string, unknown>[]): Promise<void>;

  executeQuery(database: string, sql: string): Promise<QueryResult>;
  listSlowQueries(database: string, limit?: number): Promise<SlowQueryInfo[]>;

  createDatabase(name: string, charset: string, collation: string): Promise<void>;
  dropDatabase(name: string): Promise<void>;
  createTable(database: string, def: TableDefinition): Promise<void>;
  alterTable(database: string, table: string, changes: AlterChange[]): Promise<void>;
  dropTable(database: string, table: string): Promise<void>;
  createIndex(database: string, table: string, def: IndexDefinition): Promise<void>;
  dropIndex(database: string, table: string, indexName: string): Promise<void>;

  exportTableCSV(database: string, table: string): Promise<string>;
  exportTableSQL(database: string, table: string): Promise<string>;
  getTableDDL(database: string, table: string): Promise<string>;
  getServerInfo(): Promise<ServerInfo>;

  exportDatabase(database: string): Promise<string>;
  importDatabase(database: string, dropFirst: boolean): Promise<number>;

  supportsExtensions(): Promise<boolean>;
  listExtensions(database: string): Promise<ExtensionInfo[]>;
  enableExtension(database: string, name: string): Promise<void>;
  disableExtension(database: string, name: string): Promise<void>;
}

export interface PreferencesAPI {
  getPreferences(): Promise<Preferences>;
  setPreferences(prefs: Preferences): Promise<void>;
}

export interface ConnectionsAPI {
  listConnections(): Promise<Connection[]>;
  getConnection(id: string): Promise<Connection>;
  saveConnection(conn: Connection): Promise<Connection>;
  deleteConnection(id: string): Promise<void>;
  testConnection(conn: Connection): Promise<void>;
}
