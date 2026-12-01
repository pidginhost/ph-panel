import { useRef } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { AlertCircle, Clock, CheckCircle2 } from "lucide-react";
import type { QueryTab } from "../../lib/types";

interface Props {
  tab: QueryTab;
}

export function ResultGrid({ tab }: Props) {
  const parentRef = useRef<HTMLDivElement>(null);
  const { result, error, isExecuting } = tab;

  const columns = result?.columns || [];
  const rows = result?.rows || [];

  const rowVirtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => parentRef.current,
    estimateSize: () => 28,
    overscan: 10,
  });

  if (isExecuting) {
    return (
      <div className="flex-1 flex items-center justify-center text-sm text-muted-foreground">
        Executing query...
      </div>
    );
  }

  if (error) {
    return (
      <div className="flex-1 flex items-center gap-2 p-4 text-sm text-destructive">
        <AlertCircle className="w-4 h-4 shrink-0" />
        <pre className="whitespace-pre-wrap font-mono text-xs">{error}</pre>
      </div>
    );
  }

  if (!result) {
    return (
      <div className="flex-1 flex items-center justify-center text-sm text-muted-foreground">
        Press Ctrl+Enter to execute
      </div>
    );
  }

  // DML result (not a SELECT)
  if (!result.is_select) {
    return (
      <div className="flex-1 flex items-center gap-2 p-4 text-sm">
        <CheckCircle2 className="w-4 h-4 text-green-500" />
        <span>
          {result.rows_affected} row(s) affected
        </span>
        <span className="flex items-center gap-1 ml-2 text-muted-foreground text-xs">
          <Clock className="w-3 h-3" />
          {result.execution_time_ms}ms
        </span>
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col overflow-hidden">
      {/* Status bar */}
      <div className="flex items-center gap-3 px-3 py-1 text-xs text-muted-foreground border-b shrink-0">
        <span>{rows.length} row(s)</span>
        <span className="flex items-center gap-1">
          <Clock className="w-3 h-3" />
          {result.execution_time_ms}ms
        </span>
      </div>

      {/* Header */}
      <div className="flex bg-muted/50 border-b text-xs font-medium shrink-0 overflow-x-auto">
        {columns.map((col) => (
          <div
            key={col.name}
            className="min-w-[100px] max-w-[250px] flex-1 px-2 py-1 border-r truncate"
          >
            {col.name}
          </div>
        ))}
      </div>

      {/* Virtual rows */}
      <div ref={parentRef} className="flex-1 overflow-auto">
        <div
          style={{
            height: `${rowVirtualizer.getTotalSize()}px`,
            width: "100%",
            position: "relative",
          }}
        >
          {rowVirtualizer.getVirtualItems().map((virtualRow) => {
            const row = rows[virtualRow.index];
            return (
              <div
                key={virtualRow.index}
                className="flex items-center text-xs border-b absolute w-full hover:bg-muted/30"
                style={{
                  height: `${virtualRow.size}px`,
                  transform: `translateY(${virtualRow.start}px)`,
                }}
              >
                {columns.map((col) => {
                  const value = row?.[col.name];
                  return (
                    <div
                      key={col.name}
                      className="min-w-[100px] max-w-[250px] flex-1 px-2 py-0.5 border-r truncate"
                    >
                      {value === null || value === undefined ? (
                        <span className="italic text-muted-foreground">NULL</span>
                      ) : (
                        String(value)
                      )}
                    </div>
                  );
                })}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
