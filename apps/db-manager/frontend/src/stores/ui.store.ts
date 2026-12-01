import { create } from "zustand";

type ActiveView = "data" | "structure" | "query" | "slow" | "extensions";
type DialogType =
  | "connection"
  | "create-database"
  | "drop-database"
  | "create-table"
  | "drop-table"
  | "alter-table"
  | "insert-row"
  | "export"
  | null;

interface UIState {
  activeView: ActiveView;
  sidebarWidth: number;
  activeDialog: DialogType;
  dialogProps: Record<string, unknown>;

  setActiveView: (view: ActiveView) => void;
  setSidebarWidth: (width: number) => void;
  openDialog: (dialog: DialogType, props?: Record<string, unknown>) => void;
  closeDialog: () => void;
}

// Load persisted state
const stored = (() => {
  try {
    const raw = localStorage.getItem("phpanel-db-manager-ui");
    return raw ? JSON.parse(raw) : {};
  } catch {
    return {};
  }
})();

export const useUiStore = create<UIState>((set) => ({
  activeView: (stored.activeView as ActiveView) || "data",
  sidebarWidth: stored.sidebarWidth || 260,
  activeDialog: null,
  dialogProps: {},

  setActiveView: (view) => {
    set({ activeView: view });
    persist({ activeView: view });
  },

  setSidebarWidth: (width) => {
    set({ sidebarWidth: width });
    persist({ sidebarWidth: width });
  },

  openDialog: (dialog, props = {}) => set({ activeDialog: dialog, dialogProps: props }),
  closeDialog: () => set({ activeDialog: null, dialogProps: {} }),
}));

function persist(partial: Record<string, unknown>) {
  try {
    const current = JSON.parse(localStorage.getItem("phpanel-db-manager-ui") || "{}");
    localStorage.setItem("phpanel-db-manager-ui", JSON.stringify({ ...current, ...partial }));
  } catch {
    // localStorage not available
  }
}
