import { useState, useEffect } from "react";
import { useConnectionStore } from "../../stores/connection.store";
import { useDatabaseStore } from "../../stores/database.store";
import { useTableStore } from "../../stores/table.store";
import { callService, isDesktop, wails } from "../../lib/runtime";
import { apiPath } from "../../lib/api-path";
import { Progress } from "@phpanel/ui/components/progress";

interface ProgressEvent {
  phase: string;
  current: number;
  total: number;
  table: string;
}

const phaseLabels: Record<string, string> = {
  "export-schema": "Exporting schema",
  "export-data": "Exporting data",
  "import-schema": "Importing schema",
  "import-data": "Importing data",
};

export function StatusBar() {
  const { connected, driverName } = useConnectionStore();
  const { selectedDatabase } = useDatabaseStore();
  const { activeTable, totalRows } = useTableStore();
  const [version, setVersion] = useState<string | null>(null);
  const [progress, setProgress] = useState<ProgressEvent | null>(null);

  useEffect(() => {
    if (isDesktop) {
      callService<string>("DBService.GetVersion")
        .then((v) => setVersion(v))
        .catch(() => {});
    } else {
      fetch(apiPath("/api/info"))
        .then((r) => r.json())
        .then((d) => setVersion(d.version))
        .catch(() => {});
    }
  }, []);

  // Listen for progress events
  useEffect(() => {
    if (!isDesktop) return;

    let cleanup: (() => void) | undefined;
    let cancelled = false;
    wails?.then(({ Events }) => {
      if (cancelled) return;
      cleanup = Events.On("db:progress", ({ data }: { data: ProgressEvent }) => {
        if (data.current >= data.total && (data.phase === "export-data" || data.phase === "import-data")) {
          // Last item — clear after a short delay
          setTimeout(() => setProgress(null), 500);
        }
        setProgress(data);
      });
    });

    return () => {
      cancelled = true;
      cleanup?.();
    };
  }, []);

  const pct = progress ? Math.round((progress.current / progress.total) * 100) : 0;

  return (
    <div className="shrink-0 border-t bg-muted/50">
      {progress && (
        <div className="flex items-center gap-2 px-3 py-1">
          <span className="text-[11px] text-muted-foreground shrink-0">
            {phaseLabels[progress.phase] || progress.phase}: {progress.table}
          </span>
          <Progress value={pct} className="h-1.5 flex-1" />
          <span className="text-[10px] text-muted-foreground shrink-0 min-w-[60px] text-right">
            {progress.current}/{progress.total}
          </span>
        </div>
      )}
      <div className="h-6 flex items-center justify-between px-3 text-xs text-muted-foreground">
        <div className="flex items-center gap-4">
          {connected ? (
            <>
              <span className="flex items-center gap-1">
                <span className="w-1.5 h-1.5 rounded-full bg-green-500" />
                {driverName}
              </span>
              {selectedDatabase && <span>Database: {selectedDatabase}</span>}
              {activeTable && (
                <span>
                  {activeTable} ({totalRows.toLocaleString()} rows)
                </span>
              )}
            </>
          ) : (
            <span>Not connected</span>
          )}
        </div>
        {version && <span>v{version.replace(/^v/, "")}</span>}
      </div>
    </div>
  );
}
