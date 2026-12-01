import { create } from "zustand";
import { persist } from "zustand/middleware";

export type DialogType =
  | "connection"
  | "add-record"
  | "edit-record"
  | "delete-record"
  | "import-zone"
  | "export-zone"
  | null;

interface UIState {
  sidebarWidth: number;
  activeDialog: DialogType;
  dialogProps: Record<string, unknown>;

  setSidebarWidth: (width: number) => void;
  openDialog: (dialog: DialogType, props?: Record<string, unknown>) => void;
  closeDialog: () => void;
}

export const useUiStore = create<UIState>()(
  persist(
    (set) => ({
      sidebarWidth: 240,
      activeDialog: null,
      dialogProps: {},

      setSidebarWidth: (width) => set({ sidebarWidth: width }),
      openDialog: (dialog, props = {}) =>
        set({ activeDialog: dialog, dialogProps: props }),
      closeDialog: () => set({ activeDialog: null, dialogProps: {} }),
    }),
    {
      name: "phpanel-dns-manager-ui",
      partialize: (state) => ({ sidebarWidth: state.sidebarWidth }),
    },
  ),
);
