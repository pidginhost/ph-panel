import { useMemo, useRef, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useVirtualizer } from "@tanstack/react-virtual";
import { useFileStore } from "../../stores/file.store";
import { useUiStore } from "../../stores/ui.store";
import { useSelectionStore } from "../../stores/selection.store";
import { useDropStore } from "../../stores/drop.store";
import { useNavigation } from "../../hooks/useNavigation";
import { useKeyboardNav } from "../../hooks/useKeyboardNav";
import { FileIcon } from "./FileIcon";
import { EmptyState } from "./EmptyState";
import { FileContextMenu } from "../menus/FileContextMenu";
import { formatFileSize, formatDate, formatPermissions } from "../../lib/format";
import { getFileViewerType } from "../../lib/file-types";
import { cn } from "@phpanel/ui";
import { dropTargetClass } from "../../lib/native-drop";
import { ArrowDown, ArrowUp } from "lucide-react";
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

const ROW_HEIGHT = 32;

export function FileList() {
  const { t } = useTranslation();
  const files = useFileStore((s) => s.files);
  const isLoading = useFileStore((s) => s.isLoading);
  const error = useFileStore((s) => s.error);
  const sortBy = useUiStore((s) => s.sortBy);
  const sortDirection = useUiStore((s) => s.sortDirection);
  const toggleSort = useUiStore((s) => s.toggleSort);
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

  const virtualizer = useVirtualizer({
    count: displayFiles.length,
    getScrollElement: () => parentRef.current,
    estimateSize: () => ROW_HEIGHT,
    overscan: 20,
  });

  function handleDragStart(file: FileInfo, e: React.DragEvent) {
    const paths = selectedPaths.has(file.path) && selectedPaths.size > 1
      ? Array.from(selectedPaths)
      : [file.path];
    e.dataTransfer.setData("application/x-phpanel-files", JSON.stringify(paths));
    e.dataTransfer.effectAllowed = "move";

    // Custom drag image showing just the filename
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
    if (!lastSelectedPath) return;
    const idx = allPaths.indexOf(lastSelectedPath);
    if (idx >= 0) {
      virtualizer.scrollToIndex(idx, { align: "auto" });
    }
  }, [lastSelectedPath, allPaths, virtualizer]);

  function SortIndicator({ field }: { field: SortField }) {
    if (sortBy !== field) return null;
    return sortDirection === "asc" ? (
      <ArrowUp className="inline h-3 w-3 ml-1" />
    ) : (
      <ArrowDown className="inline h-3 w-3 ml-1" />
    );
  }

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
        className="h-full overflow-auto outline-none"
        tabIndex={0}
        onKeyDown={handleKeyDown}
        onClick={(e) => {
          if (e.target === e.currentTarget) clearSelection();
        }}
      >
        {/* Header */}
        <div className="sticky top-0 z-10 flex border-b bg-background text-xs font-medium text-muted-foreground select-none">
          <div
            className="flex-1 px-3 py-2 cursor-pointer hover:text-foreground"
            onClick={() => toggleSort("name")}
          >
            {t("name")} <SortIndicator field="name" />
          </div>
          <div
            className="w-24 px-3 py-2 text-right cursor-pointer hover:text-foreground"
            onClick={() => toggleSort("size")}
          >
            {t("size")} <SortIndicator field="size" />
          </div>
          <div
            className="w-36 px-3 py-2 cursor-pointer hover:text-foreground"
            onClick={() => toggleSort("modified")}
          >
            {t("modified")} <SortIndicator field="modified" />
          </div>
          <div className="w-28 px-3 py-2">{t("permissions")}</div>
        </div>

        {/* Virtualized rows */}
        <div
          style={{
            height: `${virtualizer.getTotalSize()}px`,
            width: "100%",
            position: "relative",
          }}
        >
          {virtualizer.getVirtualItems().map((virtualRow) => {
            const file = displayFiles[virtualRow.index];
            return (
              <FileContextMenu key={file.path} file={file}>
                <div
                  className={cn(
                    "absolute left-0 w-full flex items-center cursor-default select-none hover:bg-muted/50",
                    selectedPaths.has(file.path) && "bg-accent",
                    dropTargetClass(isInternalDrag && file.is_dir && dropTargetPath === file.path),
                  )}
                  style={{
                    height: `${ROW_HEIGHT}px`,
                    transform: `translateY(${virtualRow.start}px)`,
                  }}
                  draggable
                  onDragStart={(e) => handleDragStart(file, e)}
                  onDragEnd={() => resetDrag()}
                  onClick={(e) => handleClick(file, e)}
                  {...(file.is_dir ? { "data-drop-path": file.path, "data-file-drop-target": "" } : {})}
                >
                  <div className="flex-1 px-3 flex items-center gap-2 min-w-0">
                    <FileIcon name={file.name} isDir={file.is_dir} />
                    <span className="truncate text-sm">{file.name}</span>
                  </div>
                  <div className="w-24 px-3 text-right text-sm text-muted-foreground">
                    {file.is_dir ? "—" : formatFileSize(file.size)}
                  </div>
                  <div className="w-36 px-3 text-sm text-muted-foreground">
                    {formatDate(file.mod_time)}
                  </div>
                  <div className="w-28 px-3 font-mono text-xs text-muted-foreground">
                    {formatPermissions(file.mode)}
                  </div>
                </div>
              </FileContextMenu>
            );
          })}
        </div>
      </div>
    </FileContextMenu>
  );
}
