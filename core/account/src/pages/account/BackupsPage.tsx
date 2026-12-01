import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Archive, Download, RotateCcw } from "lucide-react";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE, formatBytes, formatDateTime } from "@phpanel/core-shared/lib/format";
import { backups as backupsApi, type Backup, type BackupRestore } from "../../lib/api/account";

// The page's own wording for a state or type; a value it does not know is shown in plain words.
function useEnumLabel() {
  const { t, i18n } = useTranslation();
  return (prefix: "backups.state" | "backups.type", value: string) =>
    i18n.exists(`${prefix}.${value}`) ? t(`${prefix}.${value}`) : statusLabel(value);
}

export function BackupsPage() {
  const { t } = useTranslation();
  const enumLabel = useEnumLabel();
  const [enabled, setEnabled] = useState(false);
  const [rows, setRows] = useState<Backup[]>([]);
  const [lastRestore, setLastRestore] = useState<BackupRestore | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [restoreTarget, setRestoreTarget] = useState<Backup | null>(null);
  const [restoring, setRestoring] = useState(false);
  const [downloadingId, setDownloadingId] = useState<string | null>(null);

  function load() {
    backupsApi
      .list()
      .then((r) => {
        setEnabled(Boolean(r.data?.enabled));
        setRows(r.data?.backups || []);
        setLastRestore(r.data?.last_restore ?? null);
      })
      .catch((err) => setLoadError(err instanceof Error && err.message ? err.message : t("backups.loadFailed")))
      .finally(() => setLoading(false));
  }

  useEffect(load, []);

  function retryLoad() {
    setLoading(true);
    setLoadError(null);
    load();
  }

  const restoreRunning = lastRestore?.status === "running";

  async function download(row: Backup) {
    setDownloadingId(row.id);
    try {
      const res = await backupsApi.download(row.id);
      const url = URL.createObjectURL(res.blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = res.filename || `backup-${row.restic_snapshot_id || row.id}.tar`;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      toast.success(t("backups.downloaded"));
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("backups.downloadFailed"));
    } finally {
      setDownloadingId(null);
    }
  }

  // The restore runs in the background. Its first step suspends the account,
  // which signs this session out, so the page cannot poll for the outcome;
  // the customer sees it as the last restore when they sign back in.
  async function restore() {
    if (!restoreTarget) return;
    setRestoring(true);
    try {
      const res = await backupsApi.restore(restoreTarget.id);
      setLastRestore(res.data?.restore ?? null);
      toast.success(t("backups.restoreBegun"));
      setRestoreTarget(null);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("backups.restoreNotStarted"));
    } finally {
      setRestoring(false);
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex items-center gap-2">
        <Archive className="h-5 w-5" />
        <h2 className="text-2xl font-bold">{t("nav.backups")}</h2>
      </div>

      {lastRestore && <LastRestoreCard restore={lastRestore} />}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("backups.available")}</CardTitle>
        </CardHeader>
        <CardContent>
          {loading ? (
            <PageLoader />
          ) : loadError ? (
            <ErrorBanner message={loadError} onRetry={retryLoad} />
          ) : !enabled ? (
            <div className="text-sm text-muted-foreground">
              {t("backups.disabled")}
            </div>
          ) : rows.length === 0 ? (
            <EmptyState icon={Archive} title={t("backups.emptyTitle")} description={t("backups.emptyDescription")} />
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("backups.colTakenAt")}</TableHead>
                  <TableHead>{t("backups.colType")}</TableHead>
                  <TableHead>{t("common.status")}</TableHead>
                  <TableHead>{t("backups.colSize")}</TableHead>
                  <TableHead>{t("backups.colReference")}</TableHead>
                  <TableHead className="text-right">{t("common.actions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell>{formatDateTime(row.taken_at)}</TableCell>
                    <TableCell>
                      <Badge variant="outline">{enumLabel("backups.type", row.retention_class)}</Badge>
                    </TableCell>
                    <TableCell>
                      <StatusBadge status={row.status} label={enumLabel("backups.state", row.status)} />
                    </TableCell>
                    <TableCell>{formatBytes(row.bytes)}</TableCell>
                    <TableCell className="font-mono text-xs">
                      {row.restic_snapshot_id ? row.restic_snapshot_id.slice(0, 12) : NO_VALUE}
                    </TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-2">
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={row.status !== "success" || downloadingId !== null || restoreRunning}
                          onClick={() => download(row)}
                        >
                          <Download className="mr-1 h-3.5 w-3.5" />
                          {downloadingId === row.id ? t("backups.preparing") : t("backups.download")}
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={row.status !== "success" || restoreRunning}
                          onClick={() => setRestoreTarget(row)}
                        >
                          <RotateCcw className="mr-1 h-3.5 w-3.5" />
                          {t("backups.restoreButton")}
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {downloadingId !== null && (
            <p role="status" className="mt-3 text-sm text-muted-foreground">{t("backups.keepTabOpen")}</p>
          )}
        </CardContent>
      </Card>

      <AlertDialog open={restoreTarget !== null} onOpenChange={(open) => !open && !restoring && setRestoreTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {restoreTarget && t("backups.restoreTitle", { date: formatDateTime(restoreTarget.taken_at) })}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("backups.restoreDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={restoring}>{t("common.cancel")}</AlertDialogCancel>
            <Button variant="destructive" onClick={restore} disabled={restoring}>
              {restoring ? t("backups.restoring") : t("backups.restoreButton")}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function LastRestoreCard({ restore }: { restore: BackupRestore }) {
  const { t } = useTranslation();
  const enumLabel = useEnumLabel();
  const snapshot = restore.snapshot_id ? restore.snapshot_id.slice(0, 12) : "";
  let title: string;
  let detail: string;
  if (restore.status === "running") {
    title = t("backups.lastRestore.running");
    detail = t("backups.lastRestore.runningDetail");
  } else if (restore.status === "success") {
    title = t("backups.lastRestore.succeeded");
    detail = restore.left_suspended
      ? t("backups.lastRestore.succeededSuspended")
      : t("backups.lastRestore.succeededDetail");
  } else {
    title = t("backups.lastRestore.failed");
    if (restore.phase === "resuming") {
      detail = t("backups.lastRestore.failedResume");
    } else if (restore.left_suspended) {
      detail = t("backups.lastRestore.failedSuspended");
    } else {
      detail = t("backups.lastRestore.failedDetail");
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          {title}
          <StatusBadge status={restore.status} label={enumLabel("backups.state", restore.status)} />
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-1 text-sm">
        <div className="text-muted-foreground">
          {formatDateTime(restore.started_at)}
          {snapshot && <span className="ml-2 font-mono text-xs">{snapshot}</span>}
        </div>
        <div>{detail}</div>
        {restore.status === "failed" && restore.error && (
          <div className="font-mono text-xs text-muted-foreground">{restore.error}</div>
        )}
      </CardContent>
    </Card>
  );
}
