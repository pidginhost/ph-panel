import { useCallback } from "react";
import { useSelectionStore } from "../stores/selection.store";
import { useUiStore } from "../stores/ui.store";
import { useNavigation } from "./useNavigation";
import { useFileOperations } from "./useFileOperations";
import { getFileViewerType } from "../lib/file-types";
import type { FileInfo } from "../lib/types";

/**
 * Shared keyboard handler for FileList and FileGrid.
 * Supports arrow navigation, Enter to open, Delete, Cmd+C/X/V/A.
 */
export function useKeyboardNav(displayFiles: FileInfo[], allPaths: string[]) {
  const selectedPaths = useSelectionStore((s) => s.selectedPaths);
  const lastSelectedPath = useSelectionStore((s) => s.lastSelectedPath);
  const select = useSelectionStore((s) => s.select);
  const rangeSelect = useSelectionStore((s) => s.rangeSelect);
  const selectAll = useSelectionStore((s) => s.selectAll);
  const clipboard = useSelectionStore((s) => s.clipboard);
  const selectCopy = useSelectionStore((s) => s.copy);
  const selectCut = useSelectionStore((s) => s.cut);
  const openDialog = useUiStore((s) => s.openDialog);
  const { navigate } = useNavigation();
  const { pasteFromClipboard } = useFileOperations();

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      const mod = e.metaKey || e.ctrlKey;

      // Cmd/Ctrl+A — select all
      if (mod && e.key === "a") {
        e.preventDefault();
        selectAll(allPaths);
        return;
      }

      // Cmd/Ctrl+C — copy
      if (mod && e.key === "c") {
        e.preventDefault();
        const paths = Array.from(selectedPaths);
        if (paths.length > 0) selectCopy(paths);
        return;
      }

      // Cmd/Ctrl+X — cut
      if (mod && e.key === "x") {
        e.preventDefault();
        const paths = Array.from(selectedPaths);
        if (paths.length > 0) selectCut(paths);
        return;
      }

      // Cmd/Ctrl+V — paste
      if (mod && e.key === "v") {
        e.preventDefault();
        if (clipboard) pasteFromClipboard();
        return;
      }

      // Delete / Backspace — delete selected
      if (e.key === "Delete" || e.key === "Backspace") {
        // Don't intercept Backspace if typing in an input
        if (e.key === "Backspace" && (e.target as HTMLElement).tagName === "INPUT") return;
        e.preventDefault();
        const paths = Array.from(selectedPaths);
        if (paths.length > 0) {
          openDialog("delete", { paths });
        }
        return;
      }

      // Enter — open selected file/folder (single selection only)
      if (e.key === "Enter") {
        e.preventDefault();
        if (selectedPaths.size === 1) {
          const path = Array.from(selectedPaths)[0];
          const file = displayFiles.find((f) => f.path === path);
          if (!file) return;
          if (file.is_dir) {
            navigate(file.path);
          } else {
            const viewerType = getFileViewerType(file.name);
            if (viewerType && viewerType !== "office") {
              openDialog("openFile", { path: file.path });
            }
          }
        }
        return;
      }

      // Arrow keys — navigate selection
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (displayFiles.length === 0) return;

        const currentIndex = lastSelectedPath
          ? allPaths.indexOf(lastSelectedPath)
          : -1;

        let nextIndex: number;
        if (e.key === "ArrowDown") {
          nextIndex = currentIndex < allPaths.length - 1 ? currentIndex + 1 : currentIndex;
        } else {
          nextIndex = currentIndex > 0 ? currentIndex - 1 : 0;
        }

        if (e.shiftKey) {
          rangeSelect(allPaths[nextIndex], allPaths);
        } else {
          select(allPaths[nextIndex]);
        }
        return;
      }
    },
    [
      displayFiles,
      allPaths,
      selectedPaths,
      lastSelectedPath,
      clipboard,
      select,
      rangeSelect,
      selectAll,
      selectCopy,
      selectCut,
      openDialog,
      navigate,
      pasteFromClipboard,
    ],
  );

  return handleKeyDown;
}
