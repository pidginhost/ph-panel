import { useEffect, useRef, useCallback } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { isDesktop, wails } from "../lib/runtime";
import { observeNativeDrop, type FilesDropped } from "../lib/native-drop";
import { getFileAPI } from "../lib/client";
import { useFileStore } from "../stores/file.store";
import { useUiStore } from "../stores/ui.store";
import { useDropStore } from "../stores/drop.store";
import { useConnectionStore } from "../stores/connection.store";

/**
 * Hook that manages drag-and-drop into the file manager.
 * Handles both:
 * - Internal drags (moving files/folders between directories)
 * - External drags (importing files from the OS). On desktop, Wails resolves
 *   the drop target natively and the Go side sends a files:dropped event.
 *
 * Internal drags are detected via draggedPaths in the drop store (set by
 * FileList/FileGrid onDragStart). This is more reliable than checking
 * dataTransfer.types during dragenter which can be restricted.
 */
export function useFileDrop() {
  const { t } = useTranslation();
  const dragCounterRef = useRef(0);
  const connected = useConnectionStore((s) => s.connected);
  const currentPath = useFileStore((s) => s.currentPath);
  const refreshCurrentDirectory = useFileStore(
    (s) => s.refreshCurrentDirectory,
  );
  const showHidden = useUiStore((s) => s.showHidden);
  const setIsDragging = useDropStore((s) => s.setIsDragging);
  const setDropTargetPath = useDropStore((s) => s.setDropTargetPath);
  const resetDrag = useDropStore((s) => s.resetDrag);

  const findDropTarget = useCallback((x: number, y: number): string | null => {
    const els = document.elementsFromPoint(x, y);
    for (const el of els) {
      const attr = (el as HTMLElement).getAttribute?.("data-drop-path");
      if (attr) return attr;
      const closest = (el as HTMLElement).closest?.("[data-drop-path]");
      if (closest) return closest.getAttribute("data-drop-path");
    }
    return null;
  }, []);

  // Wails delivers OS file drops only on [data-file-drop-target] elements.
  // Marking the page lets a drop anywhere import into the current folder;
  // folder rows carry the attribute as well. The runtime marks the hovered
  // target with a class, which drives the drop overlay and folder highlight.
  useEffect(() => {
    if (!isDesktop || !connected) return;
    const page = document.documentElement;
    page.setAttribute("data-file-drop-target", "");
    const stop = observeNativeDrop(page);
    return () => {
      stop();
      page.removeAttribute("data-file-drop-target");
    };
  }, [connected]);

  // Import files dropped from the OS (desktop only).
  useEffect(() => {
    if (!wails) return;
    let off: (() => void) | undefined;
    let cancelled = false;
    wails.then(({ Events }) => {
      if (cancelled) return;
      off = Events.On("files:dropped", async ({ data }: { data: FilesDropped }) => {
        // Skip internal drags: draggedPaths is set for those.
        if (useDropStore.getState().draggedPaths !== null) return;
        // Native hover and DOM handlers own drag cleanup. This notification
        // and its I/O can finish after a newer drag has already started.
        const paths = data.paths ?? [];
        if (!connected || paths.length === 0) return;

        const targetDir = data.target || currentPath;
        const folderName = targetDir.split("/").pop() || targetDir;

        try {
          await getFileAPI().importFiles(paths, targetDir);
          await refreshCurrentDirectory(showHidden);
          toast.success(
            t("droppedItems", { count: paths.length, folder: folderName }),
          );
        } catch (err) {
          toast.error(t("failedToImport", { error: String(err) }));
        }
      });
    });

    return () => {
      cancelled = true;
      off?.();
    };
  }, [
    connected,
    currentPath,
    showHidden,
    refreshCurrentDirectory,
    t,
  ]);

  // HTML5 drag events on window for visual feedback + internal drop handling
  useEffect(() => {
    if (!connected) return;

    function handleDragEnter(e: DragEvent) {
      e.preventDefault();
      dragCounterRef.current++;
      if (dragCounterRef.current === 1) {
        // For external drags, set isDragging (internal drags already set it via startInternalDrag)
        const { draggedPaths } = useDropStore.getState();
        if (draggedPaths === null) {
          setIsDragging(true);
        }
      }
    }

    function handleDragOver(e: DragEvent) {
      e.preventDefault();
      if (e.dataTransfer) {
        e.dataTransfer.dropEffect = "move";
      }
      const target = findDropTarget(e.clientX, e.clientY);
      setDropTargetPath(target);
    }

    function handleDragLeave(e: DragEvent) {
      e.preventDefault();
      dragCounterRef.current--;
      if (dragCounterRef.current <= 0) {
        dragCounterRef.current = 0;
        resetDrag();
      }
    }

    async function handleDrop(e: DragEvent) {
      e.preventDefault();
      dragCounterRef.current = 0;

      const { draggedPaths } = useDropStore.getState();
      const targetDir = findDropTarget(e.clientX, e.clientY);

      // Handle internal drag (move files)
      if (draggedPaths !== null && draggedPaths.length > 0) {
        const dest = targetDir || currentPath;

        // Don't drop onto itself or a child of a dragged folder
        const invalid = draggedPaths.some(
          (p) => p === dest || dest.startsWith(p + "/"),
        );
        if (!invalid) {
          const folderName = dest.split("/").pop() || dest;
          try {
            await getFileAPI().moveFiles(draggedPaths, dest);
            await refreshCurrentDirectory(showHidden);
            toast.success(
              t("movedItems", { count: draggedPaths.length, folder: folderName }),
            );
          } catch (err) {
            toast.error(t("failedToMove", { error: String(err) }));
            // Earlier moves can have committed before a later one failed.
            await refreshCurrentDirectory(showHidden);
          }
        }
      }
      // External drops on desktop arrive as the files:dropped event.

      resetDrag();
    }

    window.addEventListener("dragenter", handleDragEnter);
    window.addEventListener("dragover", handleDragOver);
    window.addEventListener("dragleave", handleDragLeave);
    window.addEventListener("drop", handleDrop);

    return () => {
      window.removeEventListener("dragenter", handleDragEnter);
      window.removeEventListener("dragover", handleDragOver);
      window.removeEventListener("dragleave", handleDragLeave);
      window.removeEventListener("drop", handleDrop);
    };
  }, [
    connected,
    currentPath,
    showHidden,
    findDropTarget,
    refreshCurrentDirectory,
    setIsDragging,
    setDropTargetPath,
    resetDrag,
    t,
  ]);
}
