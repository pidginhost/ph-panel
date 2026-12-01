import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { MailCheck, Pause, Play, RefreshCw, RotateCw, ShieldAlert, ShieldCheck, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { apiErrorDetail, fleet, mailOps, nodes as nodesApi, type MailLearnClass, type MailQueueAction, type NodeMetric } from "../../lib/api/admin";
import type { Node } from "@phpanel/core-shared/lib/types";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { NO_VALUE, formatBytes, formatDateTime } from "@phpanel/core-shared/lib/format";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";

type QueueMetricRow = {
  id: string;
  node_id: string;
  node_name: string;
  received_at: string;
  total: number;
  active: number;
  deferred: number;
  hold: number;
  incoming: number;
  sample_id: string;
};

type QueueMessageRow = {
  id: string;
  node_id: string;
  node_name: string;
  received_at: string;
  queue_id: string;
  queue_name: string;
  sender: string;
  recipients: string;
  size_bytes?: number;
  sample_id: string;
};

type RspamdMetricRow = {
  id: string;
  node_id: string;
  node_name: string;
  received_at: string;
  scanned: number;
  learned: number;
  reject: number;
  soft_reject: number;
  add_header: number;
  no_action: number;
  sample_id: string;
};

function metaString(sample: NodeMetric, key: string): string {
  const value = sample.metadata?.[key];
  if (Array.isArray(value)) return value.join(", ");
  return typeof value === "string" ? value : value == null ? "" : String(value);
}

function metaNumber(sample: NodeMetric, key: string): number {
  const raw = metaString(sample, key);
  const parsed = Number(raw);
  return Number.isFinite(parsed) ? parsed : 0;
}

// The most queued messages one load asks for.
const MESSAGE_LIMIT = 200;

// A poll that brings the same samples keeps the old array, so the tables stay on their page.
function keepSame(prev: NodeMetric[], next: NodeMetric[]): NodeMetric[] {
  return prev.length === next.length && prev.every((m, i) => m.id === next[i].id) ? prev : next;
}

export function MailOpsPage() {
  const { t } = useTranslation();
  const [queueMetrics, setQueueMetrics] = useState<NodeMetric[]>([]);
  const [queueMessages, setQueueMessages] = useState<NodeMetric[]>([]);
  const [rspamdMetrics, setRspamdMetrics] = useState<NodeMetric[]>([]);
  const [nodes, setNodes] = useState<Node[]>([]);
  const [nodesFailed, setNodesFailed] = useState(false);
  const [nodesAttempt, setNodesAttempt] = useState(0);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [busyAction, setBusyAction] = useState<string | null>(null);
  // The row outlives open so the text does not empty while the dialog fades out.
  const [deleteDialog, setDeleteDialog] = useState<{ row: QueueMessageRow | null; open: boolean }>({ row: null, open: false });
  // Sample ids acted on since the scan on screen. The next scan brings new ids, so these lapse on their own.
  const [deletedIDs, setDeletedIDs] = useState<Set<string>>(new Set());
  const [updatingIDs, setUpdatingIDs] = useState<Set<string>>(new Set());

  async function refresh(showSpinner = false) {
    if (showSpinner) setRefreshing(true);
    try {
      // The endpoint already collapses to the newest sample per node
      // (and per queue id), so the page renders current state rather
      // than sifting a stream of repeated samples.
      const [queueResp, messageResp, rspamdResp] = await Promise.all([
        fleet.metrics("mail_queue_metrics", 100),
        fleet.metrics("mail_queue_message", MESSAGE_LIMIT),
        fleet.metrics("rspamd_metrics", 100),
      ]);
      setQueueMetrics((prev) => keepSame(prev, queueResp.data?.metrics || []));
      setQueueMessages((prev) => keepSame(prev, messageResp.data?.metrics || []));
      setRspamdMetrics((prev) => keepSame(prev, rspamdResp.data?.metrics || []));
      setLoadError("");
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    } finally {
      if (showSpinner) setRefreshing(false);
    }
  }

  useEffect(() => {
    setLoading(true);
    refresh().finally(() => setLoading(false));
  }, []);

  useEffect(() => {
    const id = window.setInterval(() => {
      void refresh();
    }, 15000);
    return () => window.clearInterval(id);
  }, []);

  // Loaded once: walking every node page on each 15s poll would be wasteful.
  useEffect(() => {
    const controller = new AbortController();
    fetchAllPages(nodesApi.list, controller.signal)
      .then((all) => {
        setNodes(all);
        setNodesFailed(false);
      })
      .catch(() => {
        if (!controller.signal.aborted) setNodesFailed(true);
      });
    return () => controller.abort();
  }, [nodesAttempt]);

  const nodeName = (id: string) => nodes.find((node) => node.id === id)?.name || id.slice(0, 8);

  async function runQueueAction(row: QueueMessageRow, action: MailQueueAction) {
    const key = `${row.node_id}:${row.queue_id}:${action}`;
    setBusyAction(key);
    try {
      const resp = await mailOps.queueAction(row.node_id, row.queue_id, action);
      const result = resp.data;
      const failed = !!result && !result.success;
      if (failed) {
        toast.error(t("mailOps.actionFailed"), { description: result.message || result.stderr || undefined });
      } else {
        toast.success(t("mailOps.actionQueued"));
        (action === "delete" ? setDeletedIDs : setUpdatingIDs)((prev) => new Set(prev).add(row.id));
      }
      await refresh();
      return !failed;
    } catch (err) {
      toast.error(t("mailOps.actionFailed"), { description: apiErrorDetail(err) });
      return false;
    } finally {
      setBusyAction(null);
    }
  }

  async function runLearn(row: QueueMessageRow, learnAs: MailLearnClass) {
    const key = `${row.node_id}:${row.queue_id}:learn-${learnAs}`;
    setBusyAction(key);
    try {
      const resp = await mailOps.learn(row.node_id, row.queue_id, learnAs);
      const result = resp.data;
      if (result && !result.success) {
        toast.error(t("mailOps.learnFailed"), { description: result.message || result.stderr || undefined });
      } else {
        toast.success(t("mailOps.messageLearned"));
      }
      await refresh();
    } catch (err) {
      toast.error(t("mailOps.learnFailed"), { description: apiErrorDetail(err) });
    } finally {
      setBusyAction(null);
    }
  }

  async function confirmDelete() {
    if (!deleteDialog.row) return;
    if (await runQueueAction(deleteDialog.row, "delete")) setDeleteDialog((d) => ({ ...d, open: false }));
  }

  function actionBusy(row: QueueMessageRow, action: string) {
    return busyAction === `${row.node_id}:${row.queue_id}:${action}`;
  }

  const queueRows = useMemo<QueueMetricRow[]>(() => {
    return queueMetrics.map((event) => ({
      id: String(event.id),
      node_id: event.node_id,
      node_name: nodeName(event.node_id),
      received_at: event.received_at,
      total: metaNumber(event, "queue_total"),
      active: metaNumber(event, "queue_active"),
      deferred: metaNumber(event, "queue_deferred"),
      hold: metaNumber(event, "queue_hold"),
      incoming: metaNumber(event, "queue_incoming"),
      sample_id: metaString(event, "sample_id"),
    }));
  }, [queueMetrics, nodes]);

  const messageRows = useMemo<QueueMessageRow[]>(
    () =>
      queueMessages.filter((event) => !deletedIDs.has(String(event.id))).map((event) => ({
        id: String(event.id),
        node_id: event.node_id,
        node_name: nodeName(event.node_id),
        received_at: event.received_at,
        queue_id: metaString(event, "queue_id"),
        queue_name: metaString(event, "queue_name"),
        sender: metaString(event, "sender"),
        recipients: metaString(event, "recipients"),
        // A scan that gave no size must not read as a message of zero bytes.
        size_bytes: metaNumber(event, "message_size_bytes") || undefined,
        sample_id: metaString(event, "sample_id"),
      })),
    [queueMessages, nodes, deletedIDs],
  );
  const lastScan = queueMessages.reduce((max, m) => (m.received_at > max ? m.received_at : max), "");

  const rspamdRows = useMemo<RspamdMetricRow[]>(() => {
    return rspamdMetrics.map((event) => ({
      id: String(event.id),
      node_id: event.node_id,
      node_name: nodeName(event.node_id),
      received_at: event.received_at,
      scanned: metaNumber(event, "scanned"),
      learned: metaNumber(event, "learned"),
      reject: metaNumber(event, "action_reject"),
      soft_reject: metaNumber(event, "action_soft_reject"),
      add_header: metaNumber(event, "action_add_header"),
      no_action: metaNumber(event, "action_no_action"),
      sample_id: metaString(event, "sample_id"),
    }));
  }, [rspamdMetrics, nodes]);

  const queueLabels: Record<string, string> = {
    active: t("mailOps.active"),
    deferred: t("mailOps.deferred"),
    hold: t("mailOps.hold"),
    incoming: t("mailOps.incoming"),
  };
  // A queue this build does not know keeps the name the mail server gave it.
  const queueLabel = (name: string) => queueLabels[name] ?? (name || t("mailOps.queueUnknown"));

  const queueColumns: ColumnDef<DataTableFeatures, QueueMetricRow>[] = [
    { accessorKey: "node_name", header: t("mailOps.node") },
    {
      accessorKey: "total",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.total")} />,
    },
    { accessorKey: "active", header: t("mailOps.active") },
    {
      accessorKey: "deferred",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.deferred")} />,
      cell: ({ row }) =>
        row.original.deferred > 0 ? (
          <Badge variant="secondary">{row.original.deferred}</Badge>
        ) : (
          <span>{row.original.deferred}</span>
        ),
    },
    { accessorKey: "hold", header: t("mailOps.hold") },
    { accessorKey: "incoming", header: t("mailOps.incoming") },
    {
      accessorKey: "received_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.updated")} />,
      cell: ({ row }) => formatDateTime(row.original.received_at),
    },
  ];

  const rspamdColumns: ColumnDef<DataTableFeatures, RspamdMetricRow>[] = [
    { accessorKey: "node_name", header: t("mailOps.node") },
    {
      accessorKey: "scanned",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.scanned")} />,
    },
    { accessorKey: "learned", header: t("mailOps.learned") },
    { accessorKey: "reject", header: t("mailOps.reject") },
    { accessorKey: "soft_reject", header: t("mailOps.softReject") },
    { accessorKey: "add_header", header: t("mailOps.addHeader") },
    {
      accessorKey: "received_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.updated")} />,
      cell: ({ row }) => formatDateTime(row.original.received_at),
    },
  ];

  const messageColumns: ColumnDef<DataTableFeatures, QueueMessageRow>[] = [
    { accessorKey: "node_name", header: t("mailOps.node") },
    {
      accessorKey: "queue_name",
      header: t("mailOps.queue"),
      cell: ({ row }) =>
        updatingIDs.has(row.original.id) ? (
          <Badge variant="secondary">{t("mailOps.queueUpdating")}</Badge>
        ) : (
          <Badge variant="outline">{queueLabel(row.original.queue_name)}</Badge>
        ),
    },
    {
      accessorKey: "queue_id",
      header: t("mailOps.queueId"),
      cell: ({ row }) => <code className="text-xs">{row.original.queue_id}</code>,
    },
    { accessorKey: "sender", header: t("mailOps.sender") },
    {
      accessorKey: "recipients",
      header: t("mailOps.recipients"),
      cell: ({ row }) => <span className="line-clamp-2">{row.original.recipients || NO_VALUE}</span>,
    },
    {
      accessorKey: "size_bytes",
      header: t("mailOps.size"),
      cell: ({ row }) => formatBytes(row.original.size_bytes),
    },
    {
      accessorKey: "received_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("mailOps.seen")} />,
      cell: ({ row }) => formatDateTime(row.original.received_at),
    },
    {
      id: "actions",
      header: "",
      cell: ({ row }) => {
        const msg = row.original;
        const disabled = !msg.queue_id || busyAction !== null;
        return (
          <div className="flex items-center justify-end gap-1">
            <IconButton
              tooltip={t("mailOps.holdMessage")}
              disabled={disabled || actionBusy(msg, "hold")}
              onClick={() => runQueueAction(msg, "hold")}
            >
              <Pause className="h-3.5 w-3.5" />
            </IconButton>
            <IconButton
              tooltip={t("mailOps.releaseMessage")}
              disabled={disabled || actionBusy(msg, "release")}
              onClick={() => runQueueAction(msg, "release")}
            >
              <Play className="h-3.5 w-3.5" />
            </IconButton>
            <IconButton
              tooltip={t("mailOps.requeueMessage")}
              disabled={disabled || actionBusy(msg, "requeue")}
              onClick={() => runQueueAction(msg, "requeue")}
            >
              <RotateCw className="h-3.5 w-3.5" />
            </IconButton>
            <IconButton
              tooltip={t("mailOps.learnSpam")}
              disabled={disabled || actionBusy(msg, "learn-spam")}
              onClick={() => runLearn(msg, "spam")}
            >
              <ShieldAlert className="h-3.5 w-3.5" />
            </IconButton>
            <IconButton
              tooltip={t("mailOps.learnHam")}
              disabled={disabled || actionBusy(msg, "learn-ham")}
              onClick={() => runLearn(msg, "ham")}
            >
              <ShieldCheck className="h-3.5 w-3.5" />
            </IconButton>
            <IconButton
              tooltip={t("mailOps.deleteMessage")}
              variant="destructive"
              disabled={disabled || actionBusy(msg, "delete")}
              onClick={() => setDeleteDialog({ row: msg, open: true })}
            >
              <Trash2 className="h-3.5 w-3.5" />
            </IconButton>
          </div>
        );
      },
    },
  ];

  if (loading) return <PageLoader />;

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <MailCheck className="h-5 w-5" />
          <h1 className="text-2xl font-semibold">{t("mailOps.title")}</h1>
        </div>
        <Button variant="outline" onClick={() => void refresh(true)} disabled={refreshing}>
          <RefreshCw className="mr-2 h-4 w-4" />
          {t("common.refresh")}
        </Button>
      </div>

      {loadError && (
        <ErrorBanner message={`${t("mailOps.loadFailed")}: ${loadError}`} onRetry={() => void refresh(true)} />
      )}
      {nodesFailed && (
        <ErrorBanner message={t("mailOps.nodesLoadFailed")} onRetry={() => setNodesAttempt((n) => n + 1)} />
      )}

      {queueRows.length === 0 && rspamdRows.length === 0 && messageRows.length === 0 ? (
        !loadError && <EmptyState
          icon={MailCheck}
          title={t("mailOps.empty")}
          description={t("mailOps.emptyDesc")}
        />
      ) : (
        <>
          <section className="space-y-3">
            <h2 className="text-lg font-semibold">{t("mailOps.queueDepth")}</h2>
            <DataTable columns={queueColumns} data={queueRows} searchKey="node_name" keepPage />
          </section>
          <section className="space-y-3">
            <h2 className="text-lg font-semibold">{t("mailOps.rspamd")}</h2>
            <DataTable columns={rspamdColumns} data={rspamdRows} searchKey="node_name" keepPage />
          </section>
          <section className="space-y-3">
            <h2 className="text-lg font-semibold">{t("mailOps.queueSamples")}</h2>
            {lastScan && (
              <p className="text-xs text-muted-foreground">{t("mailOps.lastScan", { time: formatDateTime(lastScan) })}</p>
            )}
            {queueMessages.length >= MESSAGE_LIMIT && (
              <p className="text-xs text-muted-foreground">{t("mailOps.truncated")}</p>
            )}
            <DataTable
              columns={messageColumns}
              data={messageRows}
              searchKey="sender"
              searchPlaceholder={t("mailOps.searchSender")}
              facetFilters={[
                { columnKey: "node_name", label: t("mailOps.node"), allLabel: t("mailOps.allNodes") },
                { columnKey: "queue_name", label: t("mailOps.queue"), allLabel: t("mailOps.allQueues"), formatValue: queueLabel },
              ]}
              keepPage
            />
          </section>
        </>
      )}

      <AlertDialog
        open={deleteDialog.open}
        onOpenChange={(open) => !open && busyAction === null && setDeleteDialog((d) => ({ ...d, open: false }))}
      >
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("mailOps.deleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("mailOps.deleteDescription", {
                queueId: deleteDialog.row?.queue_id,
                sender: deleteDialog.row?.sender || "-",
                recipients: deleteDialog.row?.recipients || "-",
                node: deleteDialog.row?.node_name,
              })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busyAction !== null}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the node answers, so a failed delete can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={busyAction !== null}
              onClick={(e) => {
                e.preventDefault();
                void confirmDelete();
              }}
            >
              {busyAction !== null ? t("common.loading") : t("mailOps.deleteMessage")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
