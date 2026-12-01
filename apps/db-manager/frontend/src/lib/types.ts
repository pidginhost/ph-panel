// Connection represents a saved database connection (desktop mode).
export interface Connection {
  id: string;
  name: string;
  driver: "mysql" | "postgresql" | "sqlite";
  host: string;
  port: number;
  username: string;
  password: string;
  database: string;
  ssl_mode: string;
  file_path: string;
  last_used: string;
}

export interface DatabaseInfo {
  name: string;
  size_bytes: number;
  table_count: number;
  charset: string;
  collation: string;
}

export interface TableInfo {
  name: string;
  row_count: number;
  data_size: number;
  comment: string;
  engine: string;
}

export interface ViewInfo {
  name: string;
  definition: string;
}

export interface ColumnInfo {
  name: string;
  data_type: string;
  nullable: boolean;
  default_value: string | null;
  is_primary_key: boolean;
  is_auto_increment: boolean;
  max_length: number | null;
  comment: string;
  ordinal_position: number;
}

export interface IndexInfo {
  name: string;
  columns: string[];
  is_unique: boolean;
  type: string;
}

export interface ForeignKeyInfo {
  name: string;
  columns: string[];
  ref_table: string;
  ref_columns: string[];
  on_delete: string;
  on_update: string;
}

export interface RoutineInfo {
  name: string;
  type: string;
  definition: string;
}

export interface ColumnMeta {
  name: string;
  data_type: string;
}

export interface TableDataOptions {
  offset: number;
  limit: number;
  sort_by: string;
  sort_dir: "asc" | "desc";
  filters: ColumnFilter[];
}

export interface ColumnFilter {
  column: string;
  operator: string;
  value: string;
}

export interface TableDataResult {
  columns: ColumnMeta[];
  rows: Record<string, unknown>[];
  total_rows: number;
  primary_key_columns: string[];
}

export interface QueryResult {
  columns: ColumnMeta[] | null;
  rows: Record<string, unknown>[] | null;
  rows_affected: number;
  execution_time_ms: number;
  is_select: boolean;
}

export interface SlowQueryInfo {
  digest: string;
  sample: string;
  count: number;
  total_time_ms: number;
  avg_time_ms: number;
  max_time_ms: number;
  rows_examined: number;
  rows_sent: number;
  first_seen: string;
  last_seen: string;
}

export interface ServerInfo {
  version: string;
  engine: string;
  charset: string;
  collation: string;
  uptime: number;
}

export interface ExtensionInfo {
  name: string;
  installed_version: string;
  default_version: string;
  comment: string;
  installed: boolean;
}

export interface Preferences {
  editor_font_size: number;
  editor_word_wrap: boolean;
  editor_theme: string;
  default_page_size: number;
  confirm_before_delete: boolean;
  auto_complete_enabled: boolean;
  execute_on_ctrl_enter: boolean;
  show_system_dbs: boolean;
}

export interface TableDefinition {
  name: string;
  columns: ColumnDef[];
  primary_key: string[];
  indexes: IndexDefinition[];
  foreign_keys: ForeignKeyDefinition[];
  engine: string;
  charset: string;
  collation: string;
  comment: string;
}

export interface ColumnDef {
  name: string;
  data_type: string;
  length?: number;
  precision?: number;
  scale?: number;
  nullable: boolean;
  default_value?: string;
  auto_increment: boolean;
  comment?: string;
}

export interface IndexDefinition {
  name: string;
  columns: string[];
  is_unique: boolean;
  type: string;
}

export interface ForeignKeyDefinition {
  name: string;
  columns: string[];
  ref_table: string;
  ref_columns: string[];
  on_delete: string;
  on_update: string;
}

export interface AlterChange {
  type: string;
  column?: ColumnDef;
  old_name?: string;
  new_name?: string;
  index?: IndexDefinition;
  foreign_key?: ForeignKeyDefinition;
}

// Query tab state for the SQL editor.
export interface QueryTab {
  id: string;
  title: string;
  content: string;
  database: string;
  result: QueryResult | null;
  error: string | null;
  isExecuting: boolean;
}
