import { useTranslation } from "react-i18next";
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuShortcut,
  ContextMenuTrigger,
} from "@phpanel/ui/components/context-menu";
import { useFileStore } from "../../stores/file.store";
import { useUiStore } from "../../stores/ui.store";
import { useSelectionStore } from "../../stores/selection.store";
import { useNavigation } from "../../hooks/useNavigation";
import { useFileOperations } from "../../hooks/useFileOperations";
import type { FileInfo } from "../../lib/types";
import { getFileViewerType } from "../../lib/file-types";
import {
  FolderOpen,
  Pencil,
  Copy,
  Scissors,
  Clipboard,
  Trash2,
  FilePlus,
  FolderPlus,
  RefreshCw,
  CheckSquare,
  FileArchive,
  Download,
} from "lucide-react";

interface FileContextMenuProps {
  children: React.ReactNode;
  file?: FileInfo;
}

export function FileContextMenu({ children, file }: FileContextMenuProps) {
  const { t } = useTranslation();
  const currentPath = useFileStore((s) => s.currentPath);
  const selectedPaths = useSelectionStore((s) => s.selectedPaths);
  const clipboard = useSelectionStore((s) => s.clipboard);
  const selectCopy = useSelectionStore((s) => s.copy);
  const selectCut = useSelectionStore((s) => s.cut);
  const selectAll = useSelectionStore((s) => s.selectAll);
  const files = useFileStore((s) => s.files);
  const openDialog = useUiStore((s) => s.openDialog);
  const { navigate, refresh } = useNavigation();
  const { pasteFromClipboard, extract } = useFileOperations();

  const isMultiSelect = file != null && selectedPaths.has(file.path) && selectedPaths.size > 1;
  const isArchive =
    !isMultiSelect && file && !file.is_dir && /\.(zip|tar\.gz|tgz)$/i.test(file.name);
  const fileViewerType = file && !file.is_dir ? getFileViewerType(file.name) : null;
  const canOpen = file != null && (file.is_dir || (fileViewerType !== null && fileViewerType !== "office"));

  function handleOpen() {
    if (!file) return;
    if (file.is_dir) {
      navigate(file.path);
    } else if (canOpen) {
      openDialog("openFile", { path: file.path });
    }
  }

  // If the right-clicked file is part of the current selection, operate on the
  // full selection. Otherwise operate only on the single right-clicked file.
  function getTargetPaths(): string[] {
    if (file && selectedPaths.has(file.path) && selectedPaths.size > 1) {
      return Array.from(selectedPaths);
    }
    return file ? [file.path] : Array.from(selectedPaths);
  }

  function handleCopy() {
    const paths = getTargetPaths();
    if (paths.length > 0) selectCopy(paths);
  }

  function handleCut() {
    const paths = getTargetPaths();
    if (paths.length > 0) selectCut(paths);
  }

  function handleDelete() {
    const paths = getTargetPaths();
    if (paths.length > 0) {
      openDialog("delete", { paths });
    }
  }

  function handleRename() {
    if (!file) return;
    openDialog("rename", { path: file.path, name: file.name });
  }

  function handleExtract() {
    if (!file) return;
    extract(file.path, currentPath);
  }

  // Background context menu
  if (!file) {
    return (
      <ContextMenu>
        <ContextMenuTrigger asChild>{children}</ContextMenuTrigger>
        <ContextMenuContent className="w-56 rounded-xl">
          <ContextMenuItem onClick={() => openDialog("createFile")}>
            <FilePlus className="mr-2 h-4 w-4" />
            {t("newFileTitle")}
          </ContextMenuItem>
          <ContextMenuItem onClick={() => openDialog("createFolder")}>
            <FolderPlus className="mr-2 h-4 w-4" />
            {t("newFolderTitle")}
          </ContextMenuItem>
          <ContextMenuSeparator />
          {clipboard && (
            <>
              <ContextMenuItem onClick={pasteFromClipboard}>
                <Clipboard className="mr-2 h-4 w-4" />
                {t("paste")}
                <ContextMenuShortcut>⌘V</ContextMenuShortcut>
              </ContextMenuItem>
              <ContextMenuSeparator />
            </>
          )}
          <ContextMenuItem
            onClick={() => selectAll(files.map((f) => f.path))}
          >
            <CheckSquare className="mr-2 h-4 w-4" />
            {t("selectAll")}
            <ContextMenuShortcut>⌘A</ContextMenuShortcut>
          </ContextMenuItem>
          <ContextMenuSeparator />
          <ContextMenuItem onClick={refresh}>
            <RefreshCw className="mr-2 h-4 w-4" />
            {t("refreshLabel")}
            <ContextMenuShortcut>F5</ContextMenuShortcut>
          </ContextMenuItem>
        </ContextMenuContent>
      </ContextMenu>
    );
  }

  // File/folder context menu
  return (
    <ContextMenu>
      <ContextMenuTrigger asChild>{children}</ContextMenuTrigger>
      <ContextMenuContent className="w-56 rounded-xl">
        {!isMultiSelect && (
          <>
            <ContextMenuItem onClick={handleOpen} disabled={!canOpen}>
              <FolderOpen className="mr-2 h-4 w-4" />
              {t("open")}
              <ContextMenuShortcut>Enter</ContextMenuShortcut>
            </ContextMenuItem>
            <ContextMenuSeparator />
          </>
        )}
        <ContextMenuItem onClick={handleCut}>
          <Scissors className="mr-2 h-4 w-4" />
          {t("cut")}
          <ContextMenuShortcut>⌘X</ContextMenuShortcut>
        </ContextMenuItem>
        <ContextMenuItem onClick={handleCopy}>
          <Copy className="mr-2 h-4 w-4" />
          {t("copy")}
          <ContextMenuShortcut>⌘C</ContextMenuShortcut>
        </ContextMenuItem>
        {clipboard && (
          <ContextMenuItem onClick={pasteFromClipboard}>
            <Clipboard className="mr-2 h-4 w-4" />
            {t("paste")}
            <ContextMenuShortcut>⌘V</ContextMenuShortcut>
          </ContextMenuItem>
        )}
        <ContextMenuSeparator />
        {!isMultiSelect && (
          <ContextMenuItem onClick={handleRename}>
            <Pencil className="mr-2 h-4 w-4" />
            {t("rename")}
            <ContextMenuShortcut>F2</ContextMenuShortcut>
          </ContextMenuItem>
        )}
        {isArchive && (
          <ContextMenuItem onClick={handleExtract}>
            <FileArchive className="mr-2 h-4 w-4" />
            {t("extractHere")}
          </ContextMenuItem>
        )}
        {!isMultiSelect && (
          <>
            <ContextMenuSeparator />
            <ContextMenuItem disabled>
              <Download className="mr-2 h-4 w-4" />
              {t("download")}
            </ContextMenuItem>
          </>
        )}
        <ContextMenuSeparator />
        <ContextMenuItem
          onClick={handleDelete}
          className="text-destructive focus:text-destructive"
        >
          <Trash2 className="mr-2 h-4 w-4" />
          {t("delete")}
          <ContextMenuShortcut>Del</ContextMenuShortcut>
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  );
}
