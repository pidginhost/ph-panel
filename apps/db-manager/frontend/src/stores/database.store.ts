import { create } from "zustand";
import type { DatabaseInfo, TableInfo, ViewInfo, ColumnInfo, RoutineInfo } from "../lib/types";
import { getDatabaseAPI } from "../lib/client";

interface DatabaseState {
  databases: DatabaseInfo[];
  selectedDatabase: string;
  tables: TableInfo[];
  views: ViewInfo[];
  routines: RoutineInfo[];
  expandedNodes: Set<string>;
  columnCache: Record<string, ColumnInfo[]>;
  isLoading: boolean;
  isLoadingTables: boolean;

  fetchDatabases: () => Promise<void>;
  fetchTables: (db: string) => Promise<void>;
  fetchViews: (db: string) => Promise<void>;
  fetchRoutines: (db: string) => Promise<void>;
  fetchColumns: (db: string, table: string) => Promise<ColumnInfo[]>;
  selectDatabase: (db: string) => Promise<void>;
  toggleNode: (nodeId: string) => void;
  reset: () => void;
}

export const useDatabaseStore = create<DatabaseState>((set, get) => ({
  databases: [],
  selectedDatabase: "",
  tables: [],
  views: [],
  routines: [],
  expandedNodes: new Set<string>(),
  columnCache: {},
  isLoading: false,
  isLoadingTables: false,

  fetchDatabases: async () => {
    set({ isLoading: true });
    try {
      const dbs = await getDatabaseAPI().listDatabases();
      set({ databases: dbs || [] });
    } catch {
      set({ databases: [] });
    } finally {
      set({ isLoading: false });
    }
  },

  fetchTables: async (db) => {
    try {
      const tables = await getDatabaseAPI().listTables(db);
      set({ tables: tables || [] });
    } catch {
      set({ tables: [] });
    }
  },

  fetchViews: async (db) => {
    try {
      const views = await getDatabaseAPI().listViews(db);
      set({ views: views || [] });
    } catch {
      set({ views: [] });
    }
  },

  fetchRoutines: async (db) => {
    try {
      const routines = await getDatabaseAPI().listRoutines(db);
      set({ routines: routines || [] });
    } catch {
      set({ routines: [] });
    }
  },

  fetchColumns: async (db, table) => {
    const key = `${db}.${table}`;
    const cached = get().columnCache[key];
    if (cached) return cached;

    try {
      const cols = await getDatabaseAPI().listColumns(db, table);
      set((state) => ({
        columnCache: { ...state.columnCache, [key]: cols || [] },
      }));
      return cols || [];
    } catch {
      return [];
    }
  },

  selectDatabase: async (db) => {
    set({ selectedDatabase: db, tables: [], views: [], routines: [], isLoadingTables: true });
    try {
      const api = getDatabaseAPI();
      const [tables, views, routines] = await Promise.all([
        api.listTables(db).catch(() => []),
        api.listViews(db).catch(() => []),
        api.listRoutines(db).catch(() => []),
      ]);
      set({ tables: tables || [], views: views || [], routines: routines || [] });
    } finally {
      set({ isLoadingTables: false });
    }
  },

  toggleNode: (nodeId) => {
    set((state) => {
      const expanded = new Set(state.expandedNodes);
      if (expanded.has(nodeId)) {
        expanded.delete(nodeId);
      } else {
        expanded.add(nodeId);
      }
      return { expandedNodes: expanded };
    });
  },

  reset: () => {
    set({
      databases: [],
      selectedDatabase: "",
      tables: [],
      views: [],
      routines: [],
      expandedNodes: new Set(),
      columnCache: {},
    });
  },
}));
