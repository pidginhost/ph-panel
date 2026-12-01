import { useEffect, useRef, useState, useCallback } from "react";
import { useTranslation } from "react-i18next";
import { connectionLogs as api } from "../../lib/api/admin";
import { Button } from "@phpanel/ui/components/button";
import { Badge } from "@phpanel/ui/components/badge";
import { Input } from "@phpanel/ui/components/input";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@phpanel/ui/components/select";
import { ChevronLeft, ChevronRight, CheckCircle2, AlertTriangle, XCircle } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE, endOfLocalDay, formatDateTime } from "@phpanel/core-shared/lib/format";
import i18n from "@phpanel/core-shared/i18n";

interface ConnLog {
  id: string;
  level: string;
  node_id?: string;
  node_name: string;
  target: string;
  method: string;
  path: string;
  status: number;
  duration_ms: number;
  message: string;
  error?: string;
  created_at: string;
}

const levelIcon = (level: string) => {
  switch (level) {
    case "success": return <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500" />;
    case "warning": return <AlertTriangle className="h-3.5 w-3.5 text-amber-500" />;
    case "error": return <XCircle className="h-3.5 w-3.5 text-destructive" />;
    default: return null;
  }
};

export function ConnectionLogsPage() {
  const { t } = useTranslation();
  const [logs, setLogs] = useState<ConnLog[]>([]);
  const [stats, setStats] = useState<{ total: number; success: number; warning: number; errors: number } | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const latest = useRef(0);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [level, setLevel] = useState("");
  const [since, setSince] = useState("");
  const [until, setUntil] = useState("");
  const perPage = 25;

  // Only the newest request may write, so a slow answer cannot replace a fresher one.
  const fetchLogs = useCallback(async () => {
    const request = ++latest.current;
    setLoading(true);
    setError(null);
    const params: Record<string, string | number> = { page };
    if (level) params.level = level;
    // A date with a time and no zone parses as local time, so each bound covers the day the operator picked.
    if (since) params.since = new Date(`${since}T00:00:00`).toISOString();
    if (until) params.until = endOfLocalDay(until);

    // The counts are a summary: without them the rows still load.
    api.stats().then((res) => {
      if (latest.current === request && res.data) setStats(res.data);
    }).catch(() => {});
    try {
      const res = await api.list(params as Parameters<typeof api.list>[0]);
      if (latest.current !== request) return;
      setLogs((res.data as ConnLog[]) || []);
      setTotal(res.meta?.total ?? 0);
    } catch (e) {
      if (latest.current !== request) return;
      setError(e instanceof Error && e.message ? e.message : t("common.loadFailed"));
    }
    setLoading(false);
  }, [page, level, since, until, t]);

  useEffect(() => { fetchLogs(); }, [fetchLogs]);

  const totalPages = Math.ceil(total / perPage);
  // A level this build has no text for is shown as the API sent it.
  const levelLabel = (value: string) => (i18n.exists(`connLogs.level.${value}`) ? t(`connLogs.level.${value}`) : value);

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("connLogs.title")}</h2>

      {/* Stats */}
      {stats && <div className="flex gap-4 mb-4">
        <div className="flex items-center gap-1.5 text-sm">
          <CheckCircle2 className="h-4 w-4 text-emerald-500" />
          <span className="tabular-nums font-medium">{stats.success}</span>
          <span className="text-muted-foreground">{t("connLogs.stats.success", { count: stats.success })}</span>
        </div>
        <div className="flex items-center gap-1.5 text-sm">
          <AlertTriangle className="h-4 w-4 text-amber-500" />
          <span className="tabular-nums font-medium">{stats.warning}</span>
          <span className="text-muted-foreground">{t("connLogs.stats.warning", { count: stats.warning })}</span>
        </div>
        <div className="flex items-center gap-1.5 text-sm">
          <XCircle className="h-4 w-4 text-destructive" />
          <span className="tabular-nums font-medium">{stats.errors}</span>
          <span className="text-muted-foreground">{t("connLogs.stats.errors", { count: stats.errors })}</span>
        </div>
      </div>}

      {/* Filters */}
      <div className="flex flex-wrap gap-3 mb-4 items-end">
        <div>
          <label htmlFor="conn-logs-level" className="text-xs text-muted-foreground block mb-1">{t("connLogs.col.level")}</label>
          <Select value={level} onValueChange={(v) => { setLevel(v === "all" ? "" : v); setPage(1); }}>
            <SelectTrigger id="conn-logs-level" className="w-36">
              <SelectValue placeholder={t("connLogs.allLevels")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("connLogs.allLevels")}</SelectItem>
              <SelectItem value="success">{t("connLogs.level.success")}</SelectItem>
              <SelectItem value="warning">{t("connLogs.level.warning")}</SelectItem>
              <SelectItem value="error">{t("connLogs.level.error")}</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div>
          <label htmlFor="conn-logs-since" className="text-xs text-muted-foreground block mb-1">{t("connLogs.since")}</label>
          <Input id="conn-logs-since" type="date" className="w-36" value={since} onChange={(e) => { setSince(e.target.value); setPage(1); }} />
        </div>
        <div>
          <label htmlFor="conn-logs-until" className="text-xs text-muted-foreground block mb-1">{t("connLogs.until")}</label>
          <Input id="conn-logs-until" type="date" className="w-36" value={until} onChange={(e) => { setUntil(e.target.value); setPage(1); }} />
        </div>
        <Button variant="ghost" size="sm" onClick={() => { setLevel(""); setSince(""); setUntil(""); setPage(1); }}>
          {t("connLogs.clear")}
        </Button>
      </div>

      {/* Table */}
      {error ? (
        <ErrorBanner message={error} onRetry={fetchLogs} />
      ) : loading ? (
        <PageLoader />
      ) : logs.length === 0 ? (
        <EmptyState title={t("connLogs.emptyTitle")} description={t("connLogs.emptyDescription")} />
      ) : (
        <div className="border rounded-lg overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr>
                <th className="text-left px-3 py-2 font-medium w-8"><span className="sr-only">{t("connLogs.col.level")}</span></th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.time")}</th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.node")}</th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.request")}</th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.status")}</th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.duration")}</th>
                <th className="text-left px-3 py-2 font-medium">{t("connLogs.col.message")}</th>
              </tr>
            </thead>
            <tbody>
              {logs.map((log) => (
                <tr key={log.id} className="border-t hover:bg-muted/30">
                  <td className="px-3 py-2">
                    {levelIcon(log.level)}
                    <span className="sr-only">{levelLabel(log.level)}</span>
                  </td>
                  <td className="px-3 py-2 text-xs whitespace-nowrap tabular-nums">
                    {formatDateTime(log.created_at, true)}
                  </td>
                  <td className="px-3 py-2 text-xs">
                    {log.node_name || <span className="text-muted-foreground">{log.node_id?.slice(0, 8) || NO_VALUE}</span>}
                  </td>
                  <td className="px-3 py-2">
                    <span className="text-xs font-mono">
                      <Badge variant="outline" className="text-[10px] mr-1.5 px-1 py-0">{log.method}</Badge>
                      {log.path}
                    </span>
                  </td>
                  <td className="px-3 py-2">
                    <StatusBadge status={log.level} label={String(log.status || NO_VALUE)} className="text-xs tabular-nums" />
                  </td>
                  <td className="px-3 py-2 text-xs tabular-nums text-muted-foreground">
                    {new Intl.NumberFormat(i18n.language, { style: "unit", unit: "millisecond", unitDisplay: "narrow" }).format(log.duration_ms)}
                  </td>
                  <td className="px-3 py-2 text-xs max-w-[20rem]">
                    <span>{log.message}</span>
                    {log.error && (
                      <span className="block text-destructive truncate" title={log.error}>{log.error}</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {totalPages > 1 && (
        <div className="flex items-center justify-between mt-4 text-sm text-muted-foreground">
          <span>{t("connLogs.pagination", { page, pages: totalPages, count: total })}</span>
          <div className="flex gap-1">
            <Button variant="outline" size="icon-sm" aria-label={t("connLogs.prevPage")} disabled={page <= 1} onClick={() => setPage(page - 1)}>
              <ChevronLeft className="h-4 w-4" />
            </Button>
            <Button variant="outline" size="icon-sm" aria-label={t("connLogs.nextPage")} disabled={page >= totalPages} onClick={() => setPage(page + 1)}>
              <ChevronRight className="h-4 w-4" />
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
