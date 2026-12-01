import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogDescription,
} from "@phpanel/ui/components/dialog";
import { Folder, File as FileIcon, ArrowUp } from "lucide-react";
import { getFileAPI } from "../../lib/client";
import type { DirUsageEntry } from "../../lib/types";
import { useFileStore } from "../../stores/file.store";

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(1)} ${units[i]}`;
}

// DiskUsageDialog shows each child with its recursive size and lets the user
// descend into directories to find what is consuming their disk.
export function DiskUsageDialog({
  open,
  onOpenChange,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const { t } = useTranslation();
  const startPath = useFileStore((s) => s.currentPath);
  const [path, setPath] = useState(startPath);
  const [entries, setEntries] = useState<DirUsageEntry[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const activeRequest = useRef<AbortController | null>(null);

  const load = useCallback(async (p: string) => {
    activeRequest.current?.abort();
    const controller = new AbortController();
    activeRequest.current = controller;
    setLoading(true);
    setError(null);
    try {
      const result = await getFileAPI().directoryUsage(p, controller.signal);
      if (controller.signal.aborted) return;
      setEntries(result);
    } catch (e) {
      if (controller.signal.aborted) return;
      setError(e instanceof Error ? e.message : String(e));
      setEntries([]);
    } finally {
      if (activeRequest.current === controller) {
        activeRequest.current = null;
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    if (!open) return;
    setPath(startPath);
    void load(startPath);
    return () => {
      const request = activeRequest.current;
      activeRequest.current = null;
      request?.abort();
    };
  }, [open, startPath, load]);

  function descend(entry: DirUsageEntry) {
    if (!entry.is_dir) return;
    setPath(entry.path);
    void load(entry.path);
  }

  function goUp() {
    const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) || "/" : "/";
    setPath(parent);
    void load(parent);
  }

  const total = entries.reduce((sum, e) => sum + e.size, 0);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("diskUsage.title")}</DialogTitle>
          <DialogDescription>
            {t("diskUsage.description")}
          </DialogDescription>
        </DialogHeader>

        <div className="flex items-center justify-between text-sm text-muted-foreground">
          <span className="truncate font-mono">{path || "/"}</span>
          <button
            type="button"
            className="inline-flex items-center gap-1 hover:text-foreground disabled:opacity-40"
            onClick={goUp}
            disabled={path === "/" || path === "" || path === "."}
          >
            <ArrowUp className="h-3.5 w-3.5" />
            {t("diskUsage.up")}
          </button>
        </div>

        {error && (
          <p className="text-sm text-destructive" role="alert">
            {error}
          </p>
        )}

        <div className="max-h-96 overflow-y-auto space-y-1" aria-busy={loading}>
          {loading && <p className="text-sm text-muted-foreground">{t("diskUsage.loading")}</p>}
          {!loading &&
            entries.map((e) => {
              const pct = total > 0 ? Math.round((e.size / total) * 100) : 0;
              return (
                <button
                  type="button"
                  key={e.path}
                  onClick={() => descend(e)}
                  disabled={!e.is_dir}
                  className={
                    "w-full text-left rounded-md border border-border p-2 " +
                    (e.is_dir ? "hover:border-primary/40 cursor-pointer" : "cursor-default")
                  }
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="flex items-center gap-2 min-w-0">
                      {e.is_dir ? (
                        <Folder className="h-4 w-4 text-muted-foreground shrink-0" aria-hidden />
                      ) : (
                        <FileIcon className="h-4 w-4 text-muted-foreground shrink-0" aria-hidden />
                      )}
                      <span className="truncate text-sm">{e.name}</span>
                    </span>
                    <span className="text-sm tabular-nums shrink-0">{formatBytes(e.size)}</span>
                  </div>
                  <div className="mt-1 h-1.5 rounded-full bg-muted overflow-hidden">
                    <div className="h-full bg-primary/60" style={{ width: `${pct}%` }} />
                  </div>
                </button>
              );
            })}
          {!loading && entries.length === 0 && !error && (
            <p className="text-sm text-muted-foreground text-center py-4">
              {t("diskUsage.empty")}
            </p>
          )}
        </div>
      </DialogContent>
    </Dialog>
  );
}
