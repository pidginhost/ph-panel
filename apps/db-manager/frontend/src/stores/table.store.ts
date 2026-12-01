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
  pendingEdits: Record<number, Record<string, unknown>>;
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
  deleteSelectedRows: () => Promise<void>;
  reset: () => void;
}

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
      isLoading: true,
      error: null,
    });

    try {
      const opts: TableDataOptions = {
        offset: 0,
        limit: get().pageSize,
        sort_by: "",
        sort_dir: "asc",
        filters: [],
      };
      const result = await getDatabaseAPI().getTableData(database, table, opts);
      set({
        columns: result.columns,
        rows: result.rows,
        totalRows: result.total_rows,
        primaryKeyColumns: result.primary_key_columns || [],
        isLoading: false,
      });
    } catch (err) {
      set({ error: err instanceof Error ? err.message : String(err), isLoading: false });
    }
  },

  fetchPage: async (offset) => {
    const { activeDatabase, activeTable, pageSize, sortBy, sortDir, filters } = get();
    if (!activeTable) return;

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
      set({
        rows: result.rows,
        totalRows: result.total_rows,
        currentOffset: offset,
        isLoading: false,
      });
    } catch (err) {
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
    set((state) => ({
      pendingEdits: {
        ...state.pendingEdits,
        [rowIndex]: {
          ...state.pendingEdits[rowIndex],
          [column]: value,
        },
      },
    }));
  },

  cancelEdits: () => set({ pendingEdits: {} }),

  commitEdits: async () => {
    const { activeDatabase, activeTable, rows, primaryKeyColumns, pendingEdits } = get();
    if (primaryKeyColumns.length === 0) {
      set({ error: "Cannot edit: table has no primary key" });
      return;
    }

    const api = getDatabaseAPI();
    for (const [rowIdxStr, changes] of Object.entries(pendingEdits)) {
      const rowIdx = parseInt(rowIdxStr, 10);
      const row = rows[rowIdx];
      if (!row) continue;

      const pk: Record<string, unknown> = {};
      for (const col of primaryKeyColumns) {
        pk[col] = row[col];
      }

      await api.updateRow(activeDatabase, activeTable, pk, changes);
    }

    set({ pendingEdits: {} });
    await get().refresh();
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
    await getDatabaseAPI().insertRow(activeDatabase, activeTable, row);
    set({ isAddingRow: false, newRowValues: {} });
    await get().refresh();
  },

  insertNewRow: async (values) => {
    const { activeDatabase, activeTable } = get();
    await getDatabaseAPI().insertRow(activeDatabase, activeTable, values);
    await get().refresh();
  },

  deleteSelectedRows: async () => {
    const { activeDatabase, activeTable, rows, primaryKeyColumns, selectedRows } = get();
    if (primaryKeyColumns.length === 0) {
      set({ error: "Cannot delete: table has no primary key" });
      return;
    }

    const pks: Record<string, unknown>[] = [];
    for (const rowIdx of selectedRows) {
      const row = rows[rowIdx];
      if (!row) continue;
      const pk: Record<string, unknown> = {};
      for (const col of primaryKeyColumns) {
        pk[col] = row[col];
      }
      pks.push(pk);
    }

    await getDatabaseAPI().deleteRows(activeDatabase, activeTable, pks);
    set({ selectedRows: new Set() });
    await get().refresh();
  },

  reset: () => {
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
      error: null,
    });
  },
}));
