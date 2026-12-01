import { useMemo, useRef, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useVirtualizer } from "@tanstack/react-virtual";
import { useFileStore } from "../../stores/file.store";
import { useUiStore } from "../../stores/ui.store";
import { useSelectionStore } from "../../stores/selection.store";
import { useDropStore } from "../../stores/drop.store";
import { useNavigation } from "../../hooks/useNavigation";
import { useKeyboardNav } from "../../hooks/useKeyboardNav";
import { EmptyState } from "./EmptyState";
import { FileContextMenu } from "../menus/FileContextMenu";
import { FileIcon } from "./FileIcon";
import { getFileViewerType } from "../../lib/file-types";
import { cn } from "@phpanel/ui";
import { dropTargetClass } from "../../lib/native-drop";
import type { FileInfo, SortField } from "../../lib/types";

function sortFiles(
  files: FileInfo[],
  sortBy: SortField,
  direction: "asc" | "desc",
): FileInfo[] {
  return [...files].sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
    let cmp = 0;
    switch (sortBy) {
      case "name":
        cmp = a.name.localeCompare(b.name, undefined, { sensitivity: "base" });
        break;
      case "size":
        cmp = a.size - b.size;
        break;
      case "modified":
        cmp = new Date(a.mod_time).getTime() - new Date(b.mod_time).getTime();
        break;
      case "type": {
        const extA = a.name.includes(".") ? a.name.split(".").pop()! : "";
        const extB = b.name.includes(".") ? b.name.split(".").pop()! : "";
        cmp = extA.localeCompare(extB);
        break;
      }
    }
    return direction === "desc" ? -cmp : cmp;
  });
}

const ITEM_WIDTH = 120;
const ITEM_HEIGHT = 120;
const GAP = 8;

export function FileGrid() {
  const { t } = useTranslation();
  const files = useFileStore((s) => s.files);
  const isLoading = useFileStore((s) => s.isLoading);
  const error = useFileStore((s) => s.error);
  const sortBy = useUiStore((s) => s.sortBy);
  const sortDirection = useUiStore((s) => s.sortDirection);
  const searchQuery = useUiStore((s) => s.searchQuery);
  const openDialog = useUiStore((s) => s.openDialog);
  const selectedPaths = useSelectionStore((s) => s.selectedPaths);
  const lastSelectedPath = useSelectionStore((s) => s.lastSelectedPath);
  const select = useSelectionStore((s) => s.select);
  const toggleSelect = useSelectionStore((s) => s.toggleSelect);
  const rangeSelect = useSelectionStore((s) => s.rangeSelect);
  const clearSelection = useSelectionStore((s) => s.clearSelection);
  const isInternalDrag = useDropStore((s) => s.isDragging && s.draggedPaths !== null);
  const dropTargetPath = useDropStore((s) => s.dropTargetPath);
  const startInternalDrag = useDropStore((s) => s.startInternalDrag);
  const resetDrag = useDropStore((s) => s.resetDrag);
  const { navigate } = useNavigation();

  const displayFiles = useMemo(() => {
    let filtered = files;
    if (searchQuery) {
      const q = searchQuery.toLowerCase();
      filtered = files.filter((f) => f.name.toLowerCase().includes(q));
    }
    return sortFiles(filtered, sortBy, sortDirection);
  }, [files, searchQuery, sortBy, sortDirection]);

  const allPaths = useMemo(
    () => displayFiles.map((f) => f.path),
    [displayFiles],
  );

  const parentRef = useRef<HTMLDivElement>(null);
  const [containerWidth, setContainerWidth] = useState(0);

  // Track container width via ResizeObserver
  useEffect(() => {
    const el = parentRef.current;
    if (!el) return;
    const observer = new ResizeObserver((entries) => {
      const w = entries[0]?.contentRect.width ?? 0;
      if (w > 0) setContainerWidth(w);
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const columns = containerWidth > 0
    ? Math.max(1, Math.floor((containerWidth - GAP * 2) / (ITEM_WIDTH + GAP)))
    : Math.max(1, Math.floor((window.innerWidth - 256 - GAP * 2) / (ITEM_WIDTH + GAP)));

  const rowCount = Math.ceil(displayFiles.length / columns);

  const virtualizer = useVirtualizer({
    count: rowCount,
    getScrollElement: () => parentRef.current,
    estimateSize: () => ITEM_HEIGHT + GAP,
    overscan: 5,
  });

  function handleDragStart(file: FileInfo, e: React.DragEvent) {
    const paths = selectedPaths.has(file.path) && selectedPaths.size > 1
      ? Array.from(selectedPaths)
      : [file.path];
    e.dataTransfer.setData("application/x-phpanel-files", JSON.stringify(paths));
    e.dataTransfer.effectAllowed = "move";

    const ghost = document.createElement("div");
    ghost.style.cssText = "position:fixed;top:-1000px;left:-1000px;padding:4px 10px;border-radius:6px;font-size:13px;background:var(--color-accent);color:var(--color-accent-foreground);white-space:nowrap;pointer-events:none;";
    ghost.textContent = paths.length > 1 ? `${file.name} (+${paths.length - 1})` : file.name;
    document.body.appendChild(ghost);
    e.dataTransfer.setDragImage(ghost, 0, 0);
    requestAnimationFrame(() => document.body.removeChild(ghost));

    startInternalDrag(paths);
  }

  function handleClick(file: FileInfo, e: React.MouseEvent) {
    if (e.detail === 2) {
      if (file.is_dir) {
        navigate(file.path);
      } else {
        const viewerType = getFileViewerType(file.name);
        if (viewerType && viewerType !== "office") {
          openDialog("openFile", { path: file.path });
        }
      }
      return;
    }
    if (e.shiftKey) {
      rangeSelect(file.path, allPaths);
    } else if (e.metaKey || e.ctrlKey) {
      toggleSelect(file.path);
    } else {
      select(file.path);
    }
  }

  const handleKeyDown = useKeyboardNav(displayFiles, allPaths);

  // Scroll the selected item into view when navigating with arrow keys
  useEffect(() => {
    if (!lastSelectedPath || columns === 0) return;
    const idx = allPaths.indexOf(lastSelectedPath);
    if (idx >= 0) {
      const rowIdx = Math.floor(idx / columns);
      virtualizer.scrollToIndex(rowIdx, { align: "auto" });
    }
  }, [lastSelectedPath, allPaths, columns, virtualizer]);

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
        {t("loading")}
      </div>
    );
  }
  if (error) {
    return (
      <div className="flex items-center justify-center h-full text-destructive text-sm p-4 text-center">
        {error}
      </div>
    );
  }
  if (displayFiles.length === 0) return <EmptyState />;

  return (
    <FileContextMenu>
      <div
        ref={parentRef}
        className="h-full overflow-auto outline-none p-2"
        tabIndex={0}
        onKeyDown={handleKeyDown}
        onClick={(e) => {
          if (e.target === e.currentTarget) clearSelection();
        }}
      >
        <div
          style={{
            height: `${virtualizer.getTotalSize()}px`,
            width: "100%",
            position: "relative",
          }}
        >
          {virtualizer.getVirtualItems().map((virtualRow) => {
            const startIdx = virtualRow.index * columns;
            const rowFiles = displayFiles.slice(startIdx, startIdx + columns);

            return (
              <div
                key={virtualRow.index}
                className="absolute left-0 w-full flex gap-2 px-1"
                style={{
                  height: `${ITEM_HEIGHT + GAP}px`,
                  transform: `translateY(${virtualRow.start}px)`,
                }}
              >
                {rowFiles.map((file) => {
                  const isSelected = selectedPaths.has(file.path);
                  return (
                    <FileContextMenu key={file.path} file={file}>
                      <div
                        className={cn(
                          "flex flex-col items-center justify-center gap-1 rounded-lg cursor-default select-none",
                          "hover:bg-accent/50",
                          isSelected && "bg-accent ring-2 ring-ring",
                          dropTargetClass(isInternalDrag && file.is_dir && dropTargetPath === file.path),
                        )}
                        style={{ width: ITEM_WIDTH, height: ITEM_HEIGHT }}
                        draggable
                        onDragStart={(e) => handleDragStart(file, e)}
                        onDragEnd={() => resetDrag()}
                        onClick={(e) => handleClick(file, e)}
                        {...(file.is_dir ? { "data-drop-path": file.path, "data-file-drop-target": "" } : {})}
                      >
                        <FileIcon name={file.name} isDir={file.is_dir} size={40} />
                        <span className="text-xs text-center truncate w-full px-1 mt-1">
                          {file.name}
                        </span>
                      </div>
                    </FileContextMenu>
                  );
                })}
              </div>
            );
          })}
        </div>
      </div>
    </FileContextMenu>
  );
}
