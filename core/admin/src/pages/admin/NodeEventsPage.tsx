import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { fleet, nodes as nodesApi } from "../../lib/api/admin";
import type { NodeEvent, FleetEventFilter } from "../../lib/api/admin";
import type { Node } from "@phpanel/core-shared/lib/types";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { NO_VALUE, formatDateTime, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { AlertCircle, AlertTriangle, Info, RefreshCw } from "lucide-react";

// Fixed page size keeps the UI simple; the admin panel is not
// expected to chew through tens of thousands of events in one view.
// Pagination exists for scrolling back through history without
// punishing the DB.
const PAGE_SIZE = 50;

function severityIcon(sev: string) {
  if (sev === "error") return AlertCircle;
  if (sev === "warn") return AlertTriangle;
  return Info;
}

// The shared status whose colour a severity takes; info stays neutral.
function severityStatus(sev: string) {
  if (sev === "error") return "error";
  return sev === "warn" ? "warning" : "info";
}

// Event types that reach this feed: what the agent reports and what the
// panel records itself (backup lifecycle, orphan scan). Kept as a hint for
// the Select dropdown; an empty string means "any type" and the input
// also accepts free-form values via the underlying filter object so
// a future event type works before this list is updated. Left out on
// purpose: usage and mail telemetry, which never become feed rows, and
// the webmail.* index stream.
const EVENT_TYPES = [
  "agent_update_started",
  "agent_update_succeeded",
  "agent_update_failed",
  "backup_started",
  "backup_completed",
  "backup_failed",
  "backup_progress",
  "backup_forget_started",
  "backup_forget_completed",
  "backup_forget_failed",
  "backup_forget_progress",
  "restore_started",
  "restore_completed",
  "restore_failed",
  "restore_progress",
  "cert_renewal_started",
  "cert_renewed",
  "cert_renewal_failed",
  "dns_zone_expiring",
  "dns_zone_ok",
  "drift_fixed",
  "reconcile_failed",
  "orphan_detected",
  "resource_missing",
  "runtime_progress",
  "runtime_degraded",
  "runtime_recovered",
  "service_down",
  "service_up",
  "state_key_unavailable",
];

// A converged fleet emits drift_fixed, service_up and runtime_progress
// on a schedule. They stay in the log and one node's worth still buries
// everything else, so the feed opens with them hidden.
const DEFAULT_FILTER: FleetEventFilter = { hide_routine: true };

const nodeLabel = (n: Node) => n.name || n.hostname || n.id.slice(0, 8);

export function NodeEventsPage() {
  const { t } = useTranslation();
  const [events, setEvents] = useState<NodeEvent[]>([]);
  const [total, setTotal] = useState(0);
  const [offset, setOffset] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [nodeList, setNodeList] = useState<Node[]>([]);
  const [nodesFailed, setNodesFailed] = useState(false);
  const [nodesAttempt, setNodesAttempt] = useState(0);

  // Filter state kept as draft + applied so the user can tweak
  // several dimensions before firing a query.
  const [draft, setDraft] = useState<FleetEventFilter>(DEFAULT_FILTER);
  const [applied, setApplied] = useState<FleetEventFilter>(DEFAULT_FILTER);

  // Nodes for the filter and the Node column. The feed works without them.
  useEffect(() => {
    fetchAllPages(nodesApi.list).then(setNodeList).catch(() => setNodesFailed(true));
  }, [nodesAttempt]);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    fleet
      .events({ ...applied, limit: PAGE_SIZE, offset })
      .then((r) => {
        if (!alive) return;
        setEvents(r.data?.events || []);
        setTotal(r.data?.total || 0);
        setError(null);
      })
      .catch((e) => {
        if (!alive) return;
        // Rows of the previous query would sit under the new filter.
        setEvents([]);
        setTotal(0);
        setError(e instanceof Error ? e.message : "");
      })
      .finally(() => alive && setLoading(false));
    return () => {
      alive = false;
    };
  }, [applied, offset]);

  const apply = (e: React.FormEvent) => {
    e.preventDefault();
    // The server matches the resource ID exactly, so stray spaces find nothing.
    const next = { ...draft, resource_id: draft.resource_id?.trim() || undefined };
    setDraft(next);
    setOffset(0);
    setApplied(next);
  };
  const clear = () => {
    setDraft(DEFAULT_FILTER);
    setOffset(0);
    setApplied(DEFAULT_FILTER);
  };
  const refresh = () => setApplied({ ...applied });

  const page = Math.floor(offset / PAGE_SIZE) + 1;
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  // Node name lookup so the table can render the node name rather
  // than a raw UUID. Falls back to the UUID when the node row has
  // been pruned (unlikely — events are cascaded) or is still loading.
  const nodeName = (id: string) => {
    const n = nodeList.find((n) => n.id === id);
    return n ? nodeLabel(n) : id.slice(0, 8);
  };

  const severityLabels: Record<string, string> = {
    info: t("events.severity.info"),
    warn: t("events.severity.warn"),
    error: t("events.severity.error"),
  };

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("events.title")}</h2>
        <Button size="sm" variant="ghost" disabled={loading} onClick={refresh}>
          <RefreshCw className={`h-4 w-4 mr-1${loading ? " animate-spin" : ""}`} />
          {t("events.refresh")}
        </Button>
      </div>

      {nodesFailed && (
        <ErrorBanner
          message={t("events.nodesLoadFailed")}
          onRetry={() => {
            setNodesFailed(false);
            setNodesAttempt((n) => n + 1);
          }}
        />
      )}

      <form onSubmit={apply} className="grid grid-cols-1 md:grid-cols-4 gap-3 mb-4 rounded border p-3 bg-muted/30">
        <div className="space-y-1">
          <Label htmlFor="events-filter-node">{t("events.filter.node")}</Label>
          <Select
            value={draft.node_id || "__any__"}
            onValueChange={(v) => setDraft({ ...draft, node_id: v === "__any__" ? undefined : v })}
          >
            <SelectTrigger id="events-filter-node">
              <SelectValue placeholder={t("events.filter.anyNode")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="__any__">{t("events.filter.anyNode")}</SelectItem>
              {nodeList.map((n) => (
                <SelectItem key={n.id} value={n.id}>{nodeLabel(n)}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="events-filter-type">{t("events.filter.type")}</Label>
          <Select
            value={draft.event_type || "__any__"}
            onValueChange={(v) => setDraft({ ...draft, event_type: v === "__any__" ? undefined : v })}
          >
            <SelectTrigger id="events-filter-type">
              <SelectValue placeholder={t("events.filter.anyType")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="__any__">{t("events.filter.anyType")}</SelectItem>
              {EVENT_TYPES.map((et) => (
                <SelectItem key={et} value={et}>{et}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="events-filter-severity">{t("events.filter.severity")}</Label>
          <Select
            value={draft.severity || "__any__"}
            onValueChange={(v) => setDraft({ ...draft, severity: v === "__any__" ? undefined : v })}
          >
            <SelectTrigger id="events-filter-severity">
              <SelectValue placeholder={t("events.filter.anySeverity")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="__any__">{t("events.filter.anySeverity")}</SelectItem>
              {Object.entries(severityLabels).map(([value, label]) => (
                <SelectItem key={value} value={value}>{label}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="events-filter-resource">{t("events.filter.resource")}</Label>
          <Input
            id="events-filter-resource"
            placeholder={t("events.filter.resourcePlaceholder")}
            value={draft.resource_id || ""}
            onChange={(e) => setDraft({ ...draft, resource_id: e.target.value || undefined })}
          />
        </div>
        <div className="md:col-span-4 flex items-center gap-2 justify-end">
          <label className="mr-auto flex items-center gap-2 text-sm text-muted-foreground">
            <input
              type="checkbox"
              className="h-4 w-4"
              checked={draft.hide_routine ?? false}
              onChange={(e) => setDraft({ ...draft, hide_routine: e.target.checked || undefined })}
            />
            {t("events.filter.hideRoutine")}
          </label>
          <Button type="button" variant="outline" size="sm" onClick={clear}>{t("events.filter.clear")}</Button>
          <Button type="submit" size="sm" disabled={loading}>{t("events.filter.apply")}</Button>
        </div>
      </form>

      {loading && events.length === 0 ? (
        <PageLoader label={t("common.loading")} />
      ) : error !== null ? (
        <ErrorBanner message={error || t("common.loadFailed")} onRetry={refresh} />
      ) : events.length === 0 ? (
        <div className="rounded border p-8 text-center text-muted-foreground">
          {t("events.empty")}
        </div>
      ) : (
        <>
          <div className="rounded border overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="bg-muted/50">
                <tr className="text-left">
                  <th className="p-2 font-medium">{t("events.col.when")}</th>
                  <th className="p-2 font-medium">{t("events.col.severity")}</th>
                  <th className="p-2 font-medium">{t("events.col.node")}</th>
                  <th className="p-2 font-medium">{t("events.col.type")}</th>
                  <th className="p-2 font-medium">{t("events.col.resource")}</th>
                  <th className="p-2 font-medium">{t("events.col.message")}</th>
                </tr>
              </thead>
              <tbody>
                {events.map((e) => (
                  <tr key={e.id} className="border-t align-top">
                    <td className="p-2 whitespace-nowrap text-muted-foreground">
                      <span title={formatDateTime(e.received_at, true)}>{formatRelativeTime(e.received_at)}</span>
                    </td>
                    <td className="p-2">
                      <StatusBadge status={severityStatus(e.severity)} label={severityLabels[e.severity] ?? e.severity} icon={severityIcon(e.severity)} />
                    </td>
                    <td className="p-2 font-mono text-xs">{nodeName(e.node_id)}</td>
                    <td className="p-2 font-mono text-xs">{e.event_type}</td>
                    <td className="p-2 text-xs">
                      {e.resource_type ? (
                        <span className="font-mono">{e.resource_type}:{e.resource_id}</span>
                      ) : (
                        <span className="text-muted-foreground">{NO_VALUE}</span>
                      )}
                    </td>
                    <td className="p-2 text-sm">{e.message || <span className="text-muted-foreground italic">{t("events.noMessage")}</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>

          <div className="flex items-center justify-between mt-3 text-xs text-muted-foreground">
            <span>{t("events.pagination", { page, total: totalPages, count: total })}</span>
            <div className="flex gap-2">
              <Button size="sm" variant="outline" disabled={loading || offset === 0}
                onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
              >{t("events.prev")}</Button>
              <Button size="sm" variant="outline" disabled={loading || offset + PAGE_SIZE >= total}
                onClick={() => setOffset(offset + PAGE_SIZE)}
              >{t("events.next")}</Button>
            </div>
          </div>
        </>
      )}
    </div>
  );
}
