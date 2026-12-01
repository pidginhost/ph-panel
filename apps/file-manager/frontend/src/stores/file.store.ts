import { create } from "zustand";
import type { FileInfo } from "../lib/types";
import { getFileAPI } from "../lib/client";

interface FileState {
  currentPath: string;
  files: FileInfo[];
  isLoading: boolean;
  error: string | null;

  // Tree
  treeChildren: Record<string, FileInfo[]>;
  expandedDirs: Set<string>;

  fetchDirectory: (path: string, showHidden: boolean) => Promise<void>;
  refreshCurrentDirectory: (showHidden: boolean) => Promise<void>;
  setCurrentPath: (path: string) => void;
  fetchTreeDir: (path: string, showHidden: boolean) => Promise<void>;
  toggleTreeDir: (path: string, showHidden: boolean) => void;
  reset: () => void;
}

export const useFileStore = create<FileState>((set, get) => ({
  currentPath: "",
  files: [],
  isLoading: false,
  error: null,
  treeChildren: {},
  expandedDirs: new Set<string>(),

  fetchDirectory: async (path, showHidden) => {
    set({ isLoading: true, error: null });
    try {
      const files = await getFileAPI().listDirectory(path, showHidden);
      set({ files: files || [], isLoading: false, currentPath: path });
    } catch (err) {
      set({
        error: err instanceof Error ? err.message : String(err),
        isLoading: false,
      });
    }
  },

  refreshCurrentDirectory: async (showHidden) => {
    const { currentPath } = get();
    if (currentPath) {
      await get().fetchDirectory(currentPath, showHidden);
    }
  },

  setCurrentPath: (path) => set({ currentPath: path }),

  fetchTreeDir: async (path, showHidden) => {
    try {
      const files = await getFileAPI().listDirectory(path, showHidden);
      const dirs = (files || []).filter((f) => f.is_dir);
      set((s) => ({
        treeChildren: { ...s.treeChildren, [path]: dirs },
      }));
    } catch {
      // Silently ignore
    }
  },

  toggleTreeDir: (path, showHidden) => {
    const { expandedDirs, treeChildren, fetchTreeDir } = get();
    const next = new Set(expandedDirs);
    if (next.has(path)) {
      next.delete(path);
    } else {
      next.add(path);
      if (!treeChildren[path]) {
        fetchTreeDir(path, showHidden);
      }
    }
    set({ expandedDirs: next });
  },

  reset: () =>
    set({
      currentPath: "",
      files: [],
      isLoading: false,
      error: null,
      treeChildren: {},
      expandedDirs: new Set(),
    }),
}));
