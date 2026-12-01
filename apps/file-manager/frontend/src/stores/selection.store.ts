import { create } from "zustand";

interface ClipboardData {
  action: "copy" | "cut";
  paths: string[];
}

interface SelectionState {
  selectedPaths: Set<string>;
  lastSelectedPath: string | null;
  clipboard: ClipboardData | null;

  select: (path: string) => void;
  toggleSelect: (path: string) => void;
  rangeSelect: (path: string, allPaths: string[]) => void;
  selectAll: (allPaths: string[]) => void;
  clearSelection: () => void;
  isSelected: (path: string) => boolean;

  copy: (paths: string[]) => void;
  cut: (paths: string[]) => void;
  clearClipboard: () => void;
}

export const useSelectionStore = create<SelectionState>((set, get) => ({
  selectedPaths: new Set<string>(),
  lastSelectedPath: null,
  clipboard: null,

  select: (path) =>
    set({ selectedPaths: new Set([path]), lastSelectedPath: path }),

  toggleSelect: (path) => {
    const next = new Set(get().selectedPaths);
    if (next.has(path)) {
      next.delete(path);
    } else {
      next.add(path);
    }
    set({ selectedPaths: next, lastSelectedPath: path });
  },

  rangeSelect: (path, allPaths) => {
    const { lastSelectedPath, selectedPaths } = get();
    const next = new Set(selectedPaths);
    if (!lastSelectedPath) {
      next.add(path);
    } else {
      const start = allPaths.indexOf(lastSelectedPath);
      const end = allPaths.indexOf(path);
      const [from, to] = start < end ? [start, end] : [end, start];
      for (let i = from; i <= to; i++) {
        next.add(allPaths[i]);
      }
    }
    set({ selectedPaths: next, lastSelectedPath: path });
  },

  selectAll: (allPaths) =>
    set({ selectedPaths: new Set(allPaths) }),

  clearSelection: () =>
    set({ selectedPaths: new Set(), lastSelectedPath: null }),

  isSelected: (path) => get().selectedPaths.has(path),

  copy: (paths) =>
    set({ clipboard: { action: "copy", paths } }),

  cut: (paths) =>
    set({ clipboard: { action: "cut", paths } }),

  clearClipboard: () => set({ clipboard: null }),
}));
