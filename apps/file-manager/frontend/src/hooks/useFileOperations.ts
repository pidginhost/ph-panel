import { useCallback } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { getFileAPI } from "../lib/client";
import { useFileStore } from "../stores/file.store";
import { useUiStore } from "../stores/ui.store";
import { useSelectionStore } from "../stores/selection.store";

export function useFileOperations() {
  const { t } = useTranslation();
  const currentPath = useFileStore((s) => s.currentPath);
  const showHidden = useUiStore((s) => s.showHidden);
  const closeDialog = useUiStore((s) => s.closeDialog);
  const refreshCurrentDirectory = useFileStore(
    (s) => s.refreshCurrentDirectory,
  );
  const clipboard = useSelectionStore((s) => s.clipboard);
  const clearClipboard = useSelectionStore((s) => s.clearClipboard);
  const api = getFileAPI();

  const refresh = useCallback(
    () => refreshCurrentDirectory(showHidden),
    [refreshCurrentDirectory, showHidden],
  );

  const createFile = useCallback(
    async (name: string) => {
      const path = currentPath + "/" + name;
      try {
        await api.createFile(path);
        await refresh();
        closeDialog();
        toast.success(t("createdFile", { name }));
      } catch (err) {
        toast.error(t("failedToCreateFile", { error: err }));
      }
    },
    [api, currentPath, refresh, closeDialog, t],
  );

  const createDirectory = useCallback(
    async (name: string) => {
      const path = currentPath + "/" + name;
      try {
        await api.createDirectory(path);
        await refresh();
        closeDialog();
        toast.success(t("createdFolder", { name }));
      } catch (err) {
        toast.error(t("failedToCreateFolder", { error: err }));
      }
    },
    [api, currentPath, refresh, closeDialog, t],
  );

  const rename = useCallback(
    async (path: string, newName: string) => {
      try {
        await api.rename(path, newName);
        await refresh();
        closeDialog();
        toast.success(t("renamedTo", { name: newName }));
      } catch (err) {
        toast.error(t("failedToRename", { error: err }));
      }
    },
    [api, refresh, closeDialog, t],
  );

  const deleteFiles = useCallback(
    async (paths: string[]) => {
      try {
        if (paths.length === 1) {
          await api.delete(paths[0]);
        } else {
          await api.deleteBulk(paths);
        }
        await refresh();
        closeDialog();
        toast.success(t("deletedItems", { count: paths.length }));
      } catch (err) {
        toast.error(t("failedToDelete", { error: err }));
      }
    },
    [api, refresh, closeDialog, t],
  );

  const moveFiles = useCallback(
    async (srcPaths: string[], destDir: string) => {
      let name = "";
      try {
        for (const src of srcPaths) {
          name = src.split("/").pop()!;
          await api.move(src, destDir + "/" + name);
        }
        await refresh();
        toast.success(t("movedItems", { count: srcPaths.length }));
      } catch (err) {
        const reason = err instanceof Error ? err.message : String(err);
        toast.error(t("failedToMove", { error: `${name}: ${reason}` }));
        // Earlier items can be done before a later one fails.
        await refresh();
      }
    },
    [api, refresh, t],
  );

  const copyFiles = useCallback(
    async (srcPaths: string[], destDir: string) => {
      let name = "";
      try {
        for (const src of srcPaths) {
          name = src.split("/").pop()!;
          await api.copy(src, destDir + "/" + name);
        }
        await refresh();
        toast.success(t("copiedItems", { count: srcPaths.length }));
      } catch (err) {
        const reason = err instanceof Error ? err.message : String(err);
        toast.error(t("failedToCopy", { error: `${name}: ${reason}` }));
        // Earlier items can be done before a later one fails.
        await refresh();
      }
    },
    [api, refresh, t],
  );

  const pasteFromClipboard = useCallback(async () => {
    if (!clipboard) return;
    const { action, paths } = clipboard;
    if (action === "copy") {
      await copyFiles(paths, currentPath);
    } else {
      await moveFiles(paths, currentPath);
      clearClipboard();
    }
  }, [clipboard, currentPath, copyFiles, moveFiles, clearClipboard]);

  const compress = useCallback(
    async (paths: string[], destPath: string, format: string) => {
      try {
        await api.compress(paths, destPath, format);
        await refresh();
        toast.success(t("archiveCreated"));
      } catch (err) {
        toast.error(t("failedToCompress", { error: err }));
      }
    },
    [api, refresh, t],
  );

  const extract = useCallback(
    async (archivePath: string, destDir: string) => {
      try {
        await api.extract(archivePath, destDir);
        await refresh();
        toast.success(t("extractedSuccessfully"));
      } catch (err) {
        toast.error(t("failedToExtract", { error: err }));
      }
    },
    [api, refresh, t],
  );

  return {
    createFile,
    createDirectory,
    rename,
    deleteFiles,
    moveFiles,
    copyFiles,
    pasteFromClipboard,
    compress,
    extract,
  };
}
