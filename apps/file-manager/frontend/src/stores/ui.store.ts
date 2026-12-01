import { create } from "zustand";
import { persist } from "zustand/middleware";
import type { ViewMode, SortField, SortDirection } from "../lib/types";

export type DialogType =
  | "createFile"
  | "createFolder"
  | "rename"
  | "delete"
  | "compress"
  | "properties"
  | "permissions"
  | "settings"
  | "openFile"
  | "diskUsage"
  | null;

export interface DialogProps {
  paths?: string[];
  path?: string;
  name?: string;
}

interface UiState {
  viewMode: ViewMode;
  sortBy: SortField;
  sortDirection: SortDirection;
  showHidden: boolean;
  sidebarWidth: number;
  searchQuery: string;

  // Dialog
  activeDialog: DialogType;
  dialogProps: DialogProps;

  setViewMode: (mode: ViewMode) => void;
  setSort: (field: SortField, direction?: SortDirection) => void;
  toggleSort: (field: SortField) => void;
  setShowHidden: (show: boolean) => void;
  toggleShowHidden: () => void;
  setSidebarWidth: (width: number) => void;
  setSearchQuery: (query: string) => void;
  openDialog: (type: DialogType, props?: DialogProps) => void;
  closeDialog: () => void;
}

export const useUiStore = create<UiState>()(
  persist(
    (set, get) => ({
      viewMode: "list" as ViewMode,
      sortBy: "name" as SortField,
      sortDirection: "asc" as SortDirection,
      showHidden: false,
      sidebarWidth: 224,
      searchQuery: "",
      activeDialog: null,
      dialogProps: {},

      setViewMode: (mode) => set({ viewMode: mode }),

      setSort: (field, direction) =>
        set({ sortBy: field, sortDirection: direction || "asc" }),

      toggleSort: (field) => {
        const { sortBy, sortDirection } = get();
        if (sortBy === field) {
          set({ sortDirection: sortDirection === "asc" ? "desc" : "asc" });
        } else {
          set({ sortBy: field, sortDirection: "asc" });
        }
      },

      setShowHidden: (show) => set({ showHidden: show }),
      toggleShowHidden: () => set((s) => ({ showHidden: !s.showHidden })),
      setSidebarWidth: (width) => set({ sidebarWidth: width }),
      setSearchQuery: (query) => set({ searchQuery: query }),

      openDialog: (type, props = {}) =>
        set({ activeDialog: type, dialogProps: props }),

      closeDialog: () => set({ activeDialog: null, dialogProps: {} }),
    }),
    {
      name: "phpanel-file-manager-ui",
      partialize: (state) => ({
        viewMode: state.viewMode,
        sortBy: state.sortBy,
        sortDirection: state.sortDirection,
        showHidden: state.showHidden,
        sidebarWidth: state.sidebarWidth,
      }),
    },
  ),
);
