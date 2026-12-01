import { useCallback, useEffect, useState } from "react";
import { Activity, Clock, Database, Loader2, RefreshCw } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { useDatabaseStore } from "../../stores/database.store";
import { getDatabaseAPI } from "../../lib/client";
import type { SlowQueryInfo } from "../../lib/types";

export function SlowQueriesPanel() {
  const selectedDatabase = useDatabaseStore((s) => s.selectedDatabase);
  const [queries, setQueries] = useState<SlowQueryInfo[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    if (!selectedDatabase) return;
    setLoading(true);
    setError(null);
    try {
      setQueries(await getDatabaseAPI().listSlowQueries(selectedDatabase, 20));
    } catch (err) {
      setQueries([]);
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [selectedDatabase]);

  useEffect(() => {
    refresh();
  }, [refresh]);

  if (!selectedDatabase) {
    return (
      <div className="flex-1 flex items-center justify-center text-muted-foreground text-sm gap-2">
        <Database className="w-5 h-5" />
        Select a database
      </div>
    );
  }

  return (
    <div className="flex-1 flex flex-col overflow-hidden">
      <div className="h-10 flex items-center gap-2 px-3 border-b bg-muted/20 shrink-0">
        <Activity className="w-4 h-4 text-muted-foreground" />
        <span className="text-sm font-medium truncate">{selectedDatabase}</span>
        <span className="text-xs text-muted-foreground">{queries.length} statement(s)</span>
        <div className="flex-1" />
        <Button variant="ghost" size="sm" className="h-7 text-xs gap-1" onClick={refresh} disabled={loading}>
          {loading ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RefreshCw className="w-3.5 h-3.5" />}
          Refresh
        </Button>
      </div>

      {error && (
        <div className="px-3 py-2 text-xs text-destructive border-b bg-destructive/5">
          {error}
        </div>
      )}

      {loading && queries.length === 0 ? (
        <div className="flex-1 flex items-center justify-center text-sm text-muted-foreground">
          <Loader2 className="w-4 h-4 animate-spin mr-2" />
          Loading...
        </div>
      ) : queries.length === 0 ? (
        <div className="flex-1 flex items-center justify-center text-sm text-muted-foreground">
          No slow query data
        </div>
      ) : (
        <div className="flex-1 overflow-auto">
          <table className="w-full min-w-[900px] text-xs">
            <thead className="sticky top-0 bg-background z-10 border-b">
              <tr className="text-left text-muted-foreground">
                <th className="w-[44%] px-3 py-2 font-medium">Query</th>
                <th className="px-3 py-2 font-medium text-right">Avg</th>
                <th className="px-3 py-2 font-medium text-right">Max</th>
                <th className="px-3 py-2 font-medium text-right">Total</th>
                <th className="px-3 py-2 font-medium text-right">Count</th>
                <th className="px-3 py-2 font-medium text-right">Rows</th>
                <th className="px-3 py-2 font-medium">Last seen</th>
              </tr>
            </thead>
            <tbody>
              {queries.map((query, index) => (
                <tr key={`${query.digest}-${index}`} className="border-b hover:bg-muted/30">
                  <td className="px-3 py-2 align-top">
                    <pre className="whitespace-pre-wrap break-words font-mono text-[11px] leading-relaxed">
                      {query.sample || query.digest || "(unknown)"}
                    </pre>
                  </td>
                  <MetricCell value={query.avg_time_ms} />
                  <MetricCell value={query.max_time_ms} />
                  <MetricCell value={query.total_time_ms} />
                  <td className="px-3 py-2 text-right tabular-nums align-top">{query.count.toLocaleString()}</td>
                  <td className="px-3 py-2 text-right tabular-nums align-top">{query.rows_examined.toLocaleString()}</td>
                  <td className="px-3 py-2 align-top text-muted-foreground whitespace-nowrap">{query.last_seen || query.first_seen || "-"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

function MetricCell({ value }: { value: number }) {
  return (
    <td className="px-3 py-2 text-right tabular-nums align-top whitespace-nowrap">
      <span className="inline-flex items-center gap-1">
        <Clock className="w-3 h-3 text-muted-foreground" />
        {formatMS(value)}
      </span>
    </td>
  );
}

function formatMS(value: number) {
  if (!Number.isFinite(value)) return "0 ms";
  if (value >= 1000) return `${(value / 1000).toFixed(2)} s`;
  if (value >= 10) return `${value.toFixed(1)} ms`;
  return `${value.toFixed(3)} ms`;
}
