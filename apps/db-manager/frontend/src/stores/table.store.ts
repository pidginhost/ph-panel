import { create } from "zustand";
import type { ColumnMeta, TableDataOptions, ColumnFilter } from "../lib/types";
import { getDatabaseAPI } from "../lib/client";

interface TableState {
  activeDatabase: string;
  activeTable: string;
  columns: ColumnMeta[];
  rows: Record<string, unknown>[];
  totalRows: number;
  primaryKeyColumns: string[];
  pageSize: number;
  currentOffset: number;
  sortBy: string;
  sortDir: "asc" | "desc";
  filters: ColumnFilter[];
  isLoading: boolean;
  error: string | null;

  // Inline editing
  pendingEdits: Record<string, PendingEdit>; // by rowKey, so edits follow their row
  selectedRows: Set<number>;

  // Inline new row
  isAddingRow: boolean;
  newRowValues: Record<string, string>;

  // Actions
  openTable: (database: string, table: string) => Promise<void>;
  fetchPage: (offset: number) => Promise<void>;
  applySort: (column: string) => Promise<void>;
  setFilters: (filters: ColumnFilter[]) => Promise<void>;
  refresh: () => Promise<void>;
  setEdit: (rowIndex: number, column: string, value: unknown) => void;
  cancelEdits: () => void;
  commitEdits: () => Promise<void>;
  toggleRowSelection: (rowIndex: number) => void;
  selectAllRows: () => void;
  clearSelection: () => void;
  startAddRow: () => void;
  setNewRowValue: (column: string, value: string) => void;
  cancelAddRow: () => void;
  commitNewRow: () => Promise<void>;
  insertNewRow: (values: Record<string, unknown>) => Promise<void>;
  deleteSelectedRows: (selection?: Set<number>) => Promise<void>;
  reset: () => void;
}

interface PendingEdit {
  primaryKey: Record<string, unknown>;
  changes: Record<string, unknown>;
}

function primaryKeyOf(row: Record<string, unknown>, primaryKeyColumns: string[]) {
  return Object.fromEntries(primaryKeyColumns.map((col) => [col, row[col]]));
}

export function rowKey(row: Record<string, unknown>, primaryKeyColumns: string[]): string {
  return JSON.stringify(primaryKeyColumns.map((col) => row[col]));
}

// Only the newest request may fill the grid. An answer that arrives late
// belongs to another table, page or sort order.
let latestRequest = 0;
// Writes survive paging, but must never update a newly opened grid, even
// when the user has reopened the same table.
let tableVersion = 0;

export const useTableStore = create<TableState>((set, get) => ({
  activeDatabase: "",
  activeTable: "",
  columns: [],
  rows: [],
  totalRows: 0,
  primaryKeyColumns: [],
  pageSize: 100,
  currentOffset: 0,
  sortBy: "",
  sortDir: "asc",
  filters: [],
  isLoading: false,
  error: null,
  pendingEdits: {},
  selectedRows: new Set<number>(),
  isAddingRow: false,
  newRowValues: {},

  openTable: async (database, table) => {
    tableVersion++;
    set({
      activeDatabase: database,
      activeTable: table,
      currentOffset: 0,
      sortBy: "",
      sortDir: "asc",
      filters: [],
      pendingEdits: {},
      selectedRows: new Set(),
      isAddingRow: false,
      newRowValues: {},
      columns: [],
      rows: [],
      totalRows: 0,
      primaryKeyColumns: [],
      error: null,
    });
    await get().fetchPage(0);
  },

  fetchPage: async (offset) => {
    const { activeDatabase, activeTable, pageSize, sortBy, sortDir, filters } = get();
    if (!activeTable) return;

    const request = ++latestRequest;
    set({ isLoading: true });
    try {
      const opts: TableDataOptions = {
        offset,
        limit: pageSize,
        sort_by: sortBy,
        sort_dir: sortDir,
        filters,
      };
      const result = await getDatabaseAPI().getTableData(activeDatabase, activeTable, opts);
      if (request !== latestRequest) return;
      set({
        columns: result.columns,
        rows: result.rows,
        totalRows: result.total_rows,
        primaryKeyColumns: result.primary_key_columns || [],
        error: null,
        currentOffset: offset,
        selectedRows: new Set(),
        isLoading: false,
      });
    } catch (err) {
      if (request !== latestRequest) return;
      set({ error: err instanceof Error ? err.message : String(err), isLoading: false });
    }
  },

  applySort: async (column) => {
    const { sortBy, sortDir } = get();
    const newDir = sortBy === column && sortDir === "asc" ? "desc" : "asc";
    set({ sortBy: column, sortDir: newDir, currentOffset: 0 });
    await get().fetchPage(0);
  },

  setFilters: async (filters) => {
    set({ filters, currentOffset: 0 });
    await get().fetchPage(0);
  },

  refresh: async () => {
    const { currentOffset } = get();
    await get().fetchPage(currentOffset);
  },

  setEdit: (rowIndex, column, value) => {
    set((state) => {
      const row = state.rows[rowIndex];
      if (!row) return {};
      const key = rowKey(row, state.primaryKeyColumns);
      return {
        pendingEdits: {
          ...state.pendingEdits,
          [key]: {
            primaryKey: primaryKeyOf(row, state.primaryKeyColumns),
            changes: { ...state.pendingEdits[key]?.changes, [column]: value },
          },
        },
      };
    });
  },

  cancelEdits: () => set({ pendingEdits: {} }),

  commitEdits: async () => {
    const { activeDatabase, activeTable, primaryKeyColumns, pendingEdits } = get();
    if (primaryKeyColumns.length === 0) {
      set({ error: "Cannot edit: table has no primary key" });
      return;
    }

    const api = getDatabaseAPI();
    const version = tableVersion;
    for (const [key, edit] of Object.entries(pendingEdits)) {
      if (version !== tableVersion) throw new Error("Table changed before all rows could be saved");
      await api.updateRow(activeDatabase, activeTable, edit.primaryKey, edit.changes);
      if (version === tableVersion && get().pendingEdits[key] === edit) {
        const remaining = { ...get().pendingEdits };
        delete remaining[key];
        set({ pendingEdits: remaining });
      }
    }
    if (version === tableVersion) await get().refresh();
  },

  toggleRowSelection: (rowIndex) => {
    set((state) => {
      const selected = new Set(state.selectedRows);
      if (selected.has(rowIndex)) {
        selected.delete(rowIndex);
      } else {
        selected.add(rowIndex);
      }
      return { selectedRows: selected };
    });
  },

  selectAllRows: () => {
    set((state) => {
      const selected = new Set<number>();
      for (let i = 0; i < state.rows.length; i++) {
        selected.add(i);
      }
      return { selectedRows: selected };
    });
  },

  clearSelection: () => set({ selectedRows: new Set() }),

  startAddRow: () => set({ isAddingRow: true, newRowValues: {} }),

  setNewRowValue: (column, value) => {
    set((state) => ({
      newRowValues: { ...state.newRowValues, [column]: value },
    }));
  },

  cancelAddRow: () => set({ isAddingRow: false, newRowValues: {} }),

  commitNewRow: async () => {
    const { activeDatabase, activeTable, newRowValues, columns } = get();
    const row: Record<string, unknown> = {};
    for (const col of columns) {
      const val = newRowValues[col.name];
      if (val !== undefined && val !== "") {
        row[col.name] = val;
      }
    }
    const version = tableVersion;
    await getDatabaseAPI().insertRow(activeDatabase, activeTable, row);
    if (version !== tableVersion) return;
    if (get().newRowValues === newRowValues) {
      set({ isAddingRow: false, newRowValues: {} });
    }
    await get().refresh();
  },

  insertNewRow: async (values) => {
    const { activeDatabase, activeTable } = get();
    const version = tableVersion;
    await getDatabaseAPI().insertRow(activeDatabase, activeTable, values);
    if (version === tableVersion) await get().refresh();
  },

  deleteSelectedRows: async (selectedRows = get().selectedRows) => {
    const { activeDatabase, activeTable, rows, primaryKeyColumns } = get();
    if (selectedRows.size === 0) return;
    if (primaryKeyColumns.length === 0) {
      set({ error: "Cannot delete: table has no primary key" });
      return;
    }

    const selected = rows.filter((_, index) => selectedRows.has(index));
    const version = tableVersion;
    await getDatabaseAPI().deleteRows(activeDatabase, activeTable, selected.map((row) => primaryKeyOf(row, primaryKeyColumns)));
    if (version !== tableVersion) return;
    const pendingEdits = { ...get().pendingEdits };
    for (const row of selected) delete pendingEdits[rowKey(row, primaryKeyColumns)];
    set({ selectedRows: new Set(), pendingEdits });
    await get().refresh();
  },

  reset: () => {
    tableVersion++;
    latestRequest++;
    set({
      activeDatabase: "",
      activeTable: "",
      columns: [],
      rows: [],
      totalRows: 0,
      primaryKeyColumns: [],
      currentOffset: 0,
      sortBy: "",
      sortDir: "asc",
      filters: [],
      pendingEdits: {},
      selectedRows: new Set(),
      isAddingRow: false,
      newRowValues: {},
      isLoading: false,
      error: null,
    });
  },
}));
