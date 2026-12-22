import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useSearchParams } from "react-router";
import { alerts as alertsApi, nodes as nodesApi } from "../../lib/api/admin";
import type { AlertEntry, AlertFilter } from "../../lib/api/admin";
import type { Node } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@phpanel/ui/components/select";
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE, formatDateTime, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import { toast } from "sonner";
import { RefreshCw, BellOff, BookOpen, Settings } from "lucide-react";

const ANY = "__any__";
const PAGE_SIZE = 100;

// Every rule in core/internal/alerts. A rule missing here cannot be filtered.
const RULES = [
  "cert_expiring",
  "cert_renewal_failed",
  "service_down",
  "runtime_down",
  "static_profile_missing",
  "static_storage_capacity",
  "node_offline",
  "orphan_unresolved",
  "csm_finding",
  "dns_zone_expiring",
  "dns_cluster_zone_missing",
  "dns_cluster_zone_lag",
  "dns_cluster_zone_unknown",
  "dns_cluster_apply_failed",
  "dns_cluster_blocked",
  "dns_cluster_health_stale",
] as const;

interface Loaded {
  filter: AlertFilter;
  rows: AlertEntry[];
  total: number;
  error: string | null;
}

function StateBadge({ state, severity }: { state: string; severity: string }) {
  const { t } = useTranslation();
  if (state === "resolved") return <StatusBadge status="resolved" />;
  if (severity === "error") return <StatusBadge status="error" label={t("alerts.severity.error")} />;
  return <StatusBadge status="warning" label={t("alerts.severity.warn")} />;
}

function alertRunbookURL(alert: AlertEntry): string | null {
  const value = alert.metadata?.runbook_url;
  return typeof value === "string" && value.length > 0 ? value : null;
}

export function AlertsPage() {
  const { t, i18n } = useTranslation();
  const [params] = useSearchParams();
  const [filter, setFilter] = useState<AlertFilter>(() => ({
    state: "firing", limit: PAGE_SIZE, offset: 0,
    rule: RULES.find((rule) => rule === params.get("rule")),
  }));
  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const latest = useRef(0);
  const [nodeList, setNodeList] = useState<Node[]>([]);
  const [nodesFailed, setNodesFailed] = useState(false);
  const [nodesAttempt, setNodesAttempt] = useState(0);
  const [silenceTarget, setSilenceTarget] = useState<AlertEntry | null>(null);
  const [silenceReason, setSilenceReason] = useState("");
  const [silencing, setSilencing] = useState(false);

  const offset = filter.offset ?? 0;
  // Any filter change starts again from the first page.
  const applyFilter = (patch: Partial<AlertFilter>) => setFilter((f) => ({ ...f, ...patch, offset: 0 }));

  // Only the newest request may write, so a slow answer cannot replace a fresher one.
  const load = useCallback(async () => {
    const request = ++latest.current;
    try {
      const res = await alertsApi.list(filter);
      if (latest.current !== request) return;
      const rows = res.data?.alerts || [];
      const total = res.data?.total || 0;
      // The open page emptied since it was listed: go to the last page that has rows.
      if (rows.length === 0 && offset > 0 && offset >= total) {
        setFilter((f) => ({ ...f, offset: Math.max(0, Math.ceil(total / PAGE_SIZE) - 1) * PAGE_SIZE }));
        return;
      }
      setLoaded({ filter, rows, total, error: null });
    } catch (e) {
      if (latest.current !== request) return;
      const error = e instanceof Error && e.message ? e.message : t("common.loadFailed");
      // A failed refresh keeps the rows already shown for these filters.
      setLoaded((prev) => (prev?.filter === filter ? { ...prev, error } : { filter, rows: [], total: 0, error }));
    }
  }, [filter, offset, t]);

  // Rows loaded for other filters are never shown as the current result.
  const current = loaded?.filter === filter ? loaded : null;
  const rows = current?.rows ?? [];
  const total = current?.total ?? 0;
  const error = current?.error ?? null;
  const loading = current === null;
  // While a page loads, the pager keeps the last known total so it does not vanish.
  const pagerTotal = (current ?? loaded)?.total ?? 0;

  useEffect(() => {
    void load();
    const id = setInterval(load, 30_000);
    return () => clearInterval(id);
  }, [load]);

  useEffect(() => {
    const controller = new AbortController();
    // Without the node list, rows fall back to a short id.
    fetchAllPages(nodesApi.list, controller.signal)
      .then((all) => {
        setNodeList(all);
        setNodesFailed(false);
      })
      .catch(() => {
        if (!controller.signal.aborted) setNodesFailed(true);
      });
    return () => controller.abort();
  }, [nodesAttempt]);

  const nodeName = (id: string) => nodeList.find((n) => n.id === id)?.name || id.slice(0, 8);

  const onSilenceConfirm = async () => {
    if (!silenceTarget || !silenceReason.trim()) return;
    setSilencing(true);
    try {
      await alertsApi.silence(silenceTarget.id, silenceReason.trim());
      toast.success(t("alerts.silenceSuccess"));
      setSilenceTarget(null);
      setSilenceReason("");
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("alerts.silenceFailed"));
    } finally {
      setSilencing(false);
    }
  };

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("alerts.title")}</h2>
        <div className="flex gap-2">
          <Button asChild size="sm" variant="outline">
            <Link to="/fleet/alerts/channels">
              <Settings className="h-4 w-4 mr-1" />
              {t("alerts.channelsLink")}
            </Link>
          </Button>
          <Button size="sm" variant="ghost" onClick={load}>
            <RefreshCw className="h-4 w-4 mr-1" />
            {t("alerts.refresh")}
          </Button>
        </div>
      </div>

      <p className="text-sm text-muted-foreground mb-4">{t("alerts.intro")}</p>

      <div className="grid grid-cols-1 sm:grid-cols-4 gap-2 mb-4">
        <Select
          value={filter.state || ANY}
          onValueChange={(v) => applyFilter({ state: v === ANY ? "" : (v as AlertFilter["state"]) })}
        >
          <SelectTrigger aria-label={t("alerts.filter.state")}><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="firing">{t("alerts.state.firing")}</SelectItem>
            <SelectItem value="resolved">{t("alerts.state.resolved")}</SelectItem>
            <SelectItem value={ANY}>{t("alerts.state.all")}</SelectItem>
          </SelectContent>
        </Select>
        <Select
          value={filter.severity || ANY}
          onValueChange={(v) => applyFilter({ severity: v === ANY ? "" : v })}
        >
          <SelectTrigger aria-label={t("alerts.filter.severity")}><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ANY}>{t("alerts.severity.any")}</SelectItem>
            <SelectItem value="warn">{t("alerts.severity.warn")}</SelectItem>
            <SelectItem value="error">{t("alerts.severity.error")}</SelectItem>
          </SelectContent>
        </Select>
        <Select
          value={filter.rule || ANY}
          onValueChange={(v) => applyFilter({ rule: v === ANY ? "" : v })}
        >
          <SelectTrigger aria-label={t("alerts.filter.rule")}><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ANY}>{t("alerts.rule.any")}</SelectItem>
            {RULES.map((rule) => (
              <SelectItem key={rule} value={rule}>{t(`alerts.rule.${rule}`)}</SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select
          value={filter.node_id || ANY}
          onValueChange={(v) => applyFilter({ node_id: v === ANY ? "" : v })}
        >
          <SelectTrigger aria-label={t("alerts.filter.node")}><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ANY}>{t("alerts.node.any")}</SelectItem>
            {nodeList.map((n) => (
              <SelectItem key={n.id} value={n.id}>{n.name}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      {nodesFailed ? (
        <ErrorBanner message={t("alerts.nodesLoadFailed")} onRetry={() => setNodesAttempt((n) => n + 1)} />
      ) : null}
      {error ? <ErrorBanner message={error} onRetry={load} /> : null}

      {loading && rows.length === 0 ? (
        <PageLoader />
      ) : rows.length === 0 ? (
        error ? null : <EmptyState title={t("alerts.emptyTitle")} description={t("alerts.empty")} />
      ) : (
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("alerts.col.state")}</th>
                <th className="p-2 font-medium">{t("alerts.col.rule")}</th>
                <th className="p-2 font-medium">{t("alerts.col.node")}</th>
                <th className="p-2 font-medium">{t("alerts.col.message")}</th>
                <th className="p-2 font-medium">{t("alerts.col.fired")}</th>
                <th className="p-2 font-medium text-right">{t("alerts.col.actions")}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((a) => (
                <tr key={a.id} className="border-t align-top">
                  <td className="p-2"><StateBadge state={a.state} severity={a.severity} /></td>
                  {/* A rule this build does not know keeps its id. */}
                  <td className="p-2" title={a.rule}>{i18n.exists(`alerts.rule.${a.rule}`) ? t(`alerts.rule.${a.rule}`) : a.rule}</td>
                  <td className="p-2 font-mono text-xs">{a.node_id ? nodeName(a.node_id) : NO_VALUE}</td>
                  <td className="p-2 text-sm">
                    <div>{a.message}</div>
                    {a.silenced_reason && (
                      <div className="text-xs text-muted-foreground">
                        {t("alerts.silencedBecause", { reason: a.silenced_reason })}
                      </div>
                    )}
                  </td>
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(a.last_fired_at, true)}>
                      {formatRelativeTime(a.last_fired_at)}
                    </span>
                  </td>
                  <td className="p-2 text-right">
                    <div className="flex justify-end gap-1">
                      {alertRunbookURL(a) ? (
                        // A link, not window.open: a browser never blocks it as a pop-up.
                        <IconButton asChild tooltip={t("alerts.runbookTooltip")}>
                          <a href={alertRunbookURL(a)!} target="_blank" rel="noopener noreferrer">
                            <BookOpen className="h-3.5 w-3.5" />
                          </a>
                        </IconButton>
                      ) : null}
                      {a.state === "firing" ? (
                        <IconButton
                          tooltip={t("alerts.silenceTooltip")}
                          onClick={() => { setSilenceTarget(a); setSilenceReason(""); }}
                        >
                          <BellOff className="h-3.5 w-3.5" />
                        </IconButton>
                      ) : alertRunbookURL(a) ? null : (
                        <span className="text-xs text-muted-foreground">{NO_VALUE}</span>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {rows.length > 0 || pagerTotal > PAGE_SIZE ? (
        <div className="flex items-center justify-between mt-2 text-xs text-muted-foreground">
          <span>
            {rows.length > 0
              ? t("alerts.totalRows", { from: offset + 1, to: offset + rows.length, total })
              : null}
          </span>
          {pagerTotal > PAGE_SIZE ? (
            <div className="flex gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={loading || offset === 0}
                onClick={() => setFilter((f) => ({ ...f, offset: Math.max(0, offset - PAGE_SIZE) }))}
              >{t("alerts.prev")}</Button>
              <Button
                size="sm"
                variant="outline"
                disabled={loading || offset + PAGE_SIZE >= pagerTotal}
                onClick={() => setFilter((f) => ({ ...f, offset: offset + PAGE_SIZE }))}
              >{t("alerts.next")}</Button>
            </div>
          ) : null}
        </div>
      ) : null}

      <AlertDialog open={!!silenceTarget} onOpenChange={(o) => !o && setSilenceTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("alerts.silenceTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("alerts.silenceDesc")}</AlertDialogDescription>
          </AlertDialogHeader>
          <div className="space-y-1">
            <Label htmlFor="alert-silence-reason">{t("alerts.silenceReasonLabel")}</Label>
            <Input
              id="alert-silence-reason"
              placeholder={t("alerts.silenceReasonPlaceholder")}
              value={silenceReason}
              onChange={(e) => setSilenceReason(e.target.value)}
            />
          </div>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={silencing}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open, so a failed silence keeps the reason. */}
            <AlertDialogAction
              disabled={silencing || !silenceReason.trim()}
              onClick={(e) => {
                e.preventDefault();
                void onSilenceConfirm();
              }}
            >
              {silencing ? t("common.loading") : t("alerts.silenceAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
