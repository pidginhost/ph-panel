import type { DatabaseManagerAPI, PreferencesAPI } from "./api";
import type {
  TableDataOptions,
  TableDefinition,
  IndexDefinition,
  AlterChange,
  Preferences,
} from "./types";
import { sessionRequest } from "./csrf";
import { redirectToPanel } from "./web-session";
import { apiPath } from "./api-path";

function createApiClient() {
  const base = apiPath("/api");

  function rejectExpiredSession(res: Response): void {
    if (res.status === 401) {
      redirectToPanel();
      throw new Error("Session expired");
    }
  }

  async function getResponse(path: string): Promise<Response> {
    const res = await fetch(`${base}${path}`, sessionRequest("GET"));
    rejectExpiredSession(res);
    if (!res.ok) {
      const body = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(body.error || res.statusText);
    }
    return res;
  }

  async function get<T>(path: string): Promise<T> {
    return (await getResponse(path)).json();
  }

  async function getText(path: string): Promise<string> {
    return (await getResponse(path)).text();
  }

  async function post<T>(path: string, body?: unknown): Promise<T> {
    const res = await fetch(`${base}${path}`, sessionRequest("POST", {
      headers: { "Content-Type": "application/json" },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    }));
    rejectExpiredSession(res);
    if (!res.ok) {
      const b = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(b.error || res.statusText);
    }
    const text = await res.text();
    return text ? JSON.parse(text) : ({} as T);
  }

  async function del<T>(path: string, body?: unknown): Promise<T> {
    const res = await fetch(`${base}${path}`, sessionRequest("DELETE", {
      headers: { "Content-Type": "application/json" },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    }));
    rejectExpiredSession(res);
    if (!res.ok) {
      const b = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(b.error || res.statusText);
    }
    const text = await res.text();
    return text ? JSON.parse(text) : ({} as T);
  }

  async function put<T>(path: string, body?: unknown): Promise<T> {
    const res = await fetch(`${base}${path}`, sessionRequest("PUT", {
      headers: { "Content-Type": "application/json" },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    }));
    rejectExpiredSession(res);
    if (!res.ok) {
      const b = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(b.error || res.statusText);
    }
    const text = await res.text();
    return text ? JSON.parse(text) : ({} as T);
  }

  return { get, getText, post, del, put };
}

export function createWebDatabaseAPI(): DatabaseManagerAPI {
  const api = createApiClient();

  return {
    isConnected: async () => true,
    driverName: async () => {
      const info = await api.get<{ engine: string }>("/server-info");
      return info.engine;
    },
    connectMySQL: async () => { /* handled by bootstrap */ },
    connectPostgreSQL: async () => { /* handled by bootstrap */ },
    connectSQLite: async () => { throw new Error("SQLite not supported in web mode"); },
    disconnect: async () => {
      await api.post("/session/logout");
      redirectToPanel();
    },

    listDatabases: () => api.get("/databases"),
    listTables: (db) => api.get(`/databases/${encodeURIComponent(db)}/tables`),
    listViews: (db) => api.get(`/databases/${encodeURIComponent(db)}/views`),
    listColumns: (db, table) => api.get(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/columns`),
    listIndexes: (db, table) => api.get(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/indexes`),
    listForeignKeys: (db, table) => api.get(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/fk`),
    listRoutines: (db) => api.get(`/databases/${encodeURIComponent(db)}/routines`),

    getTableData: (db, table, opts: TableDataOptions) =>
      api.post(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/data`, opts),
    updateRow: (db, table, pk, changes) =>
      api.put(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/rows`, { primary_key: pk, changes }),
    insertRow: (db, table, values) =>
      api.post(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/rows`, values),
    deleteRows: (db, table, pks) =>
      api.del(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/rows`, { primary_keys: pks }),

    executeQuery: (db, sql) => api.post(`/query/${encodeURIComponent(db)}`, { sql }),
    listSlowQueries: (db, limit = 20) => api.get(`/databases/${encodeURIComponent(db)}/slow-queries?limit=${limit}`),

    createDatabase: (name, charset, collation) => api.post("/databases", { name, charset, collation }),
    dropDatabase: (name) => api.del(`/databases/${encodeURIComponent(name)}`),
    createTable: (db, def: TableDefinition) => api.post(`/databases/${encodeURIComponent(db)}/tables`, def),
    alterTable: (db, table, changes: AlterChange[]) =>
      api.put(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}`, { changes }),
    dropTable: (db, table) => api.del(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}`),
    createIndex: (db, table, def: IndexDefinition) =>
      api.post(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/indexes`, def),
    dropIndex: (db, table, indexName) =>
      api.del(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/indexes/${encodeURIComponent(indexName)}`),

    exportTableCSV: (db, table) => api.getText(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/export/csv`),
    exportTableSQL: (db, table) => api.getText(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/export/sql`),
    getTableDDL: (db, table) => api.get(`/databases/${encodeURIComponent(db)}/tables/${encodeURIComponent(table)}/ddl`),
    getServerInfo: () => api.get("/server-info"),

    exportDatabase: () => Promise.reject(new Error("Not available in web mode")),
    importDatabase: () => Promise.reject(new Error("Not available in web mode")),

    supportsExtensions: () => api.get("/extensions/supported"),
    listExtensions: (db) => api.get(`/databases/${encodeURIComponent(db)}/extensions`),
    enableExtension: (db, name) => api.post(`/databases/${encodeURIComponent(db)}/extensions/${encodeURIComponent(name)}`),
    disableExtension: (db, name) => api.del(`/databases/${encodeURIComponent(db)}/extensions/${encodeURIComponent(name)}`),
  };
}

export function createWebPreferencesAPI(): PreferencesAPI {
  const api = createApiClient();
  return {
    getPreferences: () => api.get("/preferences"),
    setPreferences: (prefs: Preferences) => api.put("/preferences", prefs),
  };
}
