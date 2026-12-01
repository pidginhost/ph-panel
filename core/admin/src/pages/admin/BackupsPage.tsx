import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  accounts as accountsApi,
  backups as backupsApi,
  nodes as nodesApi,
  type Backup,
  type NodeEvent,
} from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Badge } from "@phpanel/ui/components/badge";
import { Progress } from "@phpanel/ui/components/progress";
import { Switch } from "@phpanel/ui/components/switch";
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
import { Archive, Clock3, FolderOpen, Play, RotateCcw, Trash2 } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { formatBytes, formatDateTime, NO_VALUE } from "@phpanel/core-shared/lib/format";

type DialogTarget =
  | { kind: "restore"; row: Backup }
  | { kind: "forget"; row: Backup }
  | { kind: "run-now" }
  | null;

// The list endpoint has no paging: it returns the newest rows up to this many.
const LIST_LIMIT = 200;

function metadataString(event: NodeEvent | undefined, key: string): string {
  const value = event?.metadata?.[key];
  return typeof value === "string" ? value : "";
}

const STEP_ORDER: Record<string, string[]> = {
  backup: ["stage", "dump", "manifest", "restic_backup"],
  restore: ["stage", "restic_restore", "manifest_read", "db_reload", "home_apply"],
  backup_forget: ["restic_forget"],
};

const STEP_KEYS: Record<string, string> = {
  stage: "backups.step.stage",
  dump: "backups.step.dump",
  manifest: "backups.step.manifest",
  restic_backup: "backups.step.restic_backup",
  restic_restore: "backups.step.restic_restore",
  manifest_read: "backups.step.manifest_read",
  db_reload: "backups.step.db_reload",
  home_apply: "backups.step.home_apply",
  restic_forget: "backups.step.restic_forget",
};

const RETENTION_KEYS: Record<string, string> = {
  daily: "backups.type.daily",
  weekly: "backups.type.weekly",
  monthly: "backups.type.monthly",
};

const SEVERITY_KEYS: Record<string, string> = {
  info: "backups.severity.info",
  warn: "backups.severity.warn",
  error: "backups.severity.error",
};

const PHASE_KEYS: Record<string, string> = {
  queued: "backups.phase.queued",
  suspending: "backups.phase.suspending",
  restoring: "backups.phase.restoring",
  resuming: "backups.phase.resuming",
  completed: "backups.phase.completed",
};

function backupEventKey(row: Backup, event: NodeEvent): boolean {
  const catalogID = metadataString(event, "catalog_id");
  if (catalogID && catalogID === row.id) return true;
  if (event.resource_id === row.id) return true;
  if (row.restic_snapshot_id && event.resource_id === row.restic_snapshot_id) return true;
  const snapshotID = metadataString(event, "snapshot_id");
  return Boolean(row.restic_snapshot_id && snapshotID === row.restic_snapshot_id);
}

function latestBackupEvent(row: Backup, events: NodeEvent[]): NodeEvent | undefined {
  return events
    .filter((event) => backupEventKey(row, event))
    .sort((a, b) => new Date(b.received_at).getTime() - new Date(a.received_at).getTime())[0];
}

function progressValue(event: NodeEvent): number {
  const operation = metadataString(event, "operation") || event.event_type.replace(/_progress$/, "");
  const step = metadataString(event, "step");
  const status = metadataString(event, "status");
  const order = STEP_ORDER[operation] || [step];
  const idx = Math.max(0, order.indexOf(step));
  const base = (idx / Math.max(1, order.length)) * 100;
  if (status === "completed") return Math.round(((idx + 1) / Math.max(1, order.length)) * 100);
  if (status === "failed") return Math.max(8, Math.round(base));
  return Math.max(5, Math.round(base + 8));
}

// The status sits in the badge next to this text, so it is not repeated here.
function activityText(event: NodeEvent, t: (key: string) => string): string {
  const operation = metadataString(event, "operation") || event.event_type.replace(/_progress$/, "");
  const step = metadataString(event, "step");
  const database = metadataString(event, "database_name");
  const label = STEP_KEYS[step] ? t(STEP_KEYS[step]) : step || operation.replace(/_/g, " ");
  return `${label}${database ? ` (${database})` : ""}`;
}

export function BackupsPage() {
  const { t } = useTranslation();
  const [rows, setRows] = useState<Backup[]>([]);
  const [events, setEvents] = useState<NodeEvent[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [accountNames, setAccountNames] = useState<Map<string, string>>(new Map());
  const [nodeNames, setNodeNames] = useState<Map<string, string>>(new Map());
  const [dialog, setDialog] = useState<DialogTarget>(null);
  const [restoreAutoSuspend, setRestoreAutoSuspend] = useState(true);
  const [restoreAutoResume, setRestoreAutoResume] = useState(false);
  const [busy, setBusy] = useState(false);

  async function refresh() {
    const [backupResp, eventResp] = await Promise.all([
      backupsApi.list({ limit: LIST_LIMIT }),
      // Events only feed the Activity column; without them the list still shows.
      backupsApi.events({ limit: 500 }).catch(() => null),
    ]);
    setRows((backupResp.data as Backup[]) || []);
    if (eventResp) setEvents(eventResp.data?.events || []);
    setLoadError(null);
  }

  function load() {
    setLoading(true);
    refresh()
      .catch((err: unknown) => setLoadError(err instanceof Error ? err.message : ""))
      .finally(() => setLoading(false));
    // Backup rows carry ids only; without the names a row falls back to its short id.
    fetchAllPages(accountsApi.listAll)
      .then((list) => setAccountNames(new Map(list.map((a) => [a.id, a.main_domain]))))
      .catch(() => undefined);
    fetchAllPages(nodesApi.list)
      .then((list) => setNodeNames(new Map(list.map((n) => [n.id, n.name]))))
      .catch(() => undefined);
  }

  useEffect(() => {
    load();
  }, []);

  useEffect(() => {
    const id = window.setInterval(() => {
      refresh().catch(() => undefined);
    }, 15000);
    return () => window.clearInterval(id);
  }, []);

  const latestEventByBackupID = useMemo(() => {
    const out = new Map<string, NodeEvent>();
    for (const row of rows) {
      const event = latestBackupEvent(row, events);
      if (event) out.set(row.id, event);
    }
    return out;
  }, [rows, events]);

  const accountLabel = (row: Backup) => accountNames.get(row.tenant_id) || row.tenant_id.slice(0, 8);
  const restorable = (row: Backup) => row.status === "success";

  function openRestoreDialog(row: Backup) {
    setRestoreAutoSuspend(true);
    setRestoreAutoResume(false);
    setDialog({ kind: "restore", row });
  }

  async function handleConfirm() {
    if (!dialog) return;
    setBusy(true);
    try {
      if (dialog.kind === "run-now") {
        await backupsApi.runNow();
        toast.success(t("backups.runNowQueued"));
      } else if (dialog.kind === "restore") {
        // The restore runs in the background; the Activity column follows it.
        await backupsApi.restore(dialog.row.id, {
          auto_suspend: restoreAutoSuspend,
          auto_resume: restoreAutoSuspend && restoreAutoResume,
        });
        toast.success(t("backups.restoreQueued"));
      } else if (dialog.kind === "forget") {
        await backupsApi.forget(dialog.row.id);
        setRows((prev) => prev.filter((r) => r.id !== dialog.row.id));
        toast.success(t("backups.forgotten"));
      }
      setDialog(null);
    } catch (err) {
      // The dialog stays open so the action can be retried from it.
      const msg = err instanceof Error ? err.message : String(err);
      toast.error(msg);
    } finally {
      setBusy(false);
      refresh().catch(() => undefined);
    }
  }

  const columns: ColumnDef<DataTableFeatures, Backup>[] = [
    {
      accessorKey: "taken_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("backups.colTakenAt")} />,
      cell: ({ row }) => formatDateTime(row.original.taken_at),
    },
    {
      id: "account",
      accessorFn: accountLabel,
      header: t("backups.account"),
    },
    {
      accessorKey: "node_id",
      header: t("backups.colNode"),
      cell: ({ row }) => nodeNames.get(row.original.node_id) || row.original.node_id.slice(0, 8),
    },
    {
      accessorKey: "retention_class",
      header: t("backups.colRetention"),
      cell: ({ row }) => {
        const key = RETENTION_KEYS[row.original.retention_class];
        return <Badge variant="outline">{key ? t(key) : row.original.retention_class}</Badge>;
      },
    },
    {
      accessorKey: "status",
      header: t("common.status"),
      cell: ({ row }) => (
        <div className="space-y-1">
          <StatusBadge status={row.original.status} />
          {row.original.error && (
            <div className="max-w-[240px] truncate text-xs text-destructive" title={row.original.error}>
              {row.original.error}
            </div>
          )}
        </div>
      ),
    },
    {
      id: "activity",
      header: t("backups.colActivity"),
      cell: ({ row }) => {
        const restore = row.original.last_restore;
        const event = latestEventByBackupID.get(row.original.id);
        if (restore) {
          const progress = restore.status === "running" && restore.phase === "restoring" && event
            && event.event_type === "restore_progress"
            && new Date(event.received_at) >= new Date(restore.started_at) ? event : undefined;
          return (
            <div className="min-w-[180px] space-y-1 text-xs">
              <div className="flex items-center justify-between gap-2">
                <span>{PHASE_KEYS[restore.phase] ? t(PHASE_KEYS[restore.phase]) : restore.phase}</span>
                <StatusBadge status={restore.status} />
              </div>
              {progress && <Progress value={progressValue(progress)} className="h-1.5" />}
              {restore.error && <div>{restore.error}</div>}
              {restore.left_suspended && <div>{t("backups.leftSuspended")}</div>}
            </div>
          );
        }
        if (!event) return <span className="text-muted-foreground">{NO_VALUE}</span>;
        const status = metadataString(event, "status");
        const severity = SEVERITY_KEYS[event.severity] ? t(SEVERITY_KEYS[event.severity]) : statusLabel(event.severity);
        return (
          <div className="min-w-[180px] space-y-1">
            <div className="flex items-center justify-between gap-2">
              <span className="truncate text-xs" title={event.message || activityText(event, t)}>
                {activityText(event, t)}
              </span>
              {/* An error event is red whatever step status it carries. */}
              <StatusBadge
                status={event.severity === "error" ? "error" : status || event.severity}
                label={status ? statusLabel(status) : severity}
              />
            </div>
            <Progress value={progressValue(event)} className="h-1.5" />
            <div className="flex items-center gap-1 text-[11px] text-muted-foreground">
              <Clock3 className="h-3 w-3" />
              {formatDateTime(event.received_at)}
            </div>
          </div>
        );
      },
    },
    {
      accessorKey: "bytes",
      header: t("backups.colSize"),
      cell: ({ row }) => formatBytes(row.original.bytes),
    },
    {
      accessorKey: "restic_snapshot_id",
      header: t("backups.colSnapshot"),
      cell: ({ row }) =>
        row.original.restic_snapshot_id ? (
          <code className="text-xs">{row.original.restic_snapshot_id.slice(0, 12)}</code>
        ) : (
          <span className="text-muted-foreground">{NO_VALUE}</span>
        ),
    },
    {
      id: "actions",
      header: "",
      cell: ({ row }) => (
        <div className="flex items-center justify-end gap-1">
          {/* aria-disabled, not disabled: a disabled button gets no hover, so its tooltip could not give the reason. */}
          <IconButton
            tooltip={restorable(row.original) ? t("backups.restoreAction") : t("backups.restoreUnavailable")}
            aria-label={t("backups.restoreAction")}
            aria-disabled={!restorable(row.original)}
            className={restorable(row.original) ? undefined : "cursor-not-allowed opacity-50"}
            onClick={() => restorable(row.original) && openRestoreDialog(row.original)}
          >
            <RotateCcw className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton tooltip={t("backups.restoreItems")} asChild>
            <Link to={`/tenants/${row.original.tenant_id}/restore`}><FolderOpen className="h-3.5 w-3.5" /></Link>
          </IconButton>
          <IconButton
            tooltip={t("backups.forget")}
            variant="destructive"
            onClick={() => setDialog({ kind: "forget", row: row.original })}
          >
            <Trash2 className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      ),
    },
  ];

  // The dialog keeps showing its last target while it animates closed.
  const [shown, setShown] = useState<DialogTarget>(null);
  if (dialog && dialog !== shown) setShown(dialog);
  const dialogNames = shown && shown.kind !== "run-now"
    ? { account: accountLabel(shown.row), date: formatDateTime(shown.row.taken_at) }
    : {};

  if (loading) return <PageLoader />;

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <Archive className="h-5 w-5" />
          <h1 className="text-2xl font-semibold">{t("nav.backups")}</h1>
        </div>
        <Button onClick={() => setDialog({ kind: "run-now" })}>
          <Play className="mr-2 h-4 w-4" />
          {t("backups.runNow")}
        </Button>
      </div>

      {loadError !== null ? (
        <ErrorBanner
          message={loadError ? `${t("backups.loadFailed")}: ${loadError}` : t("backups.loadFailed")}
          onRetry={load}
        />
      ) : rows.length === 0 ? (
        <EmptyState
          icon={Archive}
          title={t("backups.empty")}
          description={t("backups.emptyDesc")}
        />
      ) : (
        <>
          {rows.length >= LIST_LIMIT && (
            <p className="text-sm text-muted-foreground">{t("backups.truncated", { count: LIST_LIMIT })}</p>
          )}
          <DataTable
            columns={columns}
            data={rows}
            searchKey="account"
            searchPlaceholder={t("backups.searchAccount")}
            keepPage
          />
        </>
      )}

      <AlertDialog open={dialog !== null} onOpenChange={(open) => !open && !busy && setDialog(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {shown?.kind === "run-now"
                ? t("backups.runNowConfirmTitle")
                : shown?.kind === "restore"
                ? t("backups.restoreConfirmTitle", dialogNames)
                : t("backups.forgetConfirmTitle", dialogNames)}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {shown?.kind === "run-now"
                ? t("backups.runNowConfirmBody")
                : shown?.kind === "restore"
                ? t("backups.restoreConfirmBody")
                : t("backups.forgetConfirmBody")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          {shown?.kind === "restore" && (
            <div className="space-y-3 rounded-md border p-3">
              <label className="flex items-center justify-between gap-4 text-sm">
                <span>{t("backups.autoSuspend")}</span>
                <Switch
                  checked={restoreAutoSuspend}
                  onCheckedChange={(checked) => {
                    setRestoreAutoSuspend(checked);
                    if (!checked) setRestoreAutoResume(false);
                  }}
                />
              </label>
              <label className="flex items-center justify-between gap-4 text-sm">
                <span>{t("backups.autoResumeAfterRestore")}</span>
                <Switch
                  checked={restoreAutoResume}
                  disabled={!restoreAutoSuspend}
                  onCheckedChange={setRestoreAutoResume}
                />
              </label>
            </div>
          )}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the request ends. */}
            <AlertDialogAction
              variant={shown?.kind === "run-now" ? "default" : "destructive"}
              disabled={busy}
              onClick={(e) => {
                e.preventDefault();
                void handleConfirm();
              }}
            >
              {busy
                ? t("backups.working")
                : shown?.kind === "run-now"
                ? t("backups.runNowConfirm")
                : shown?.kind === "restore"
                ? t("backups.restoreConfirm")
                : t("backups.forget")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
