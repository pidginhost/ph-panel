import { create } from "zustand";

interface DropState {
  isDragging: boolean;
  dropTargetPath: string | null;
  /** Paths being dragged internally (null = external drag from OS) */
  draggedPaths: string[] | null;
  setIsDragging: (v: boolean) => void;
  setDropTargetPath: (p: string | null) => void;
  startInternalDrag: (paths: string[]) => void;
  resetDrag: () => void;
}

export const useDropStore = create<DropState>((set) => ({
  isDragging: false,
  dropTargetPath: null,
  draggedPaths: null,
  setIsDragging: (v) => set({ isDragging: v }),
  setDropTargetPath: (p) => set({ dropTargetPath: p }),
  startInternalDrag: (paths) => set({ isDragging: true, draggedPaths: paths }),
  resetDrag: () => set({ isDragging: false, dropTargetPath: null, draggedPaths: null }),
}));
