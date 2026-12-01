import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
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
import { Clock, Trash2, Plus } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { cronJobs as cronJobsApi, type CronJob } from "../../lib/api/account";

// Cron schedule presets, surfaced as a quick picker so customers
// don't have to remember 5-field syntax. The right-hand value is
// what we send to the server; cron(8) accepts these verbatim.
const presets: Array<{ key: string; schedule: string }> = [
  { key: "everyMinute", schedule: "* * * * *" },
  { key: "everyFiveMinutes", schedule: "*/5 * * * *" },
  { key: "everyFifteenMinutes", schedule: "*/15 * * * *" },
  { key: "hourly", schedule: "@hourly" },
  { key: "daily", schedule: "@daily" },
  { key: "weekly", schedule: "@weekly" },
  { key: "monthly", schedule: "@monthly" },
];

export function CronPage() {
  const { t } = useTranslation();
  const { items: jobs, loading, error: loadError, reload: load } = useLoadedList(cronJobsApi.list, t("cron.loadFailed"));
  const [schedule, setSchedule] = useState("@daily");
  const [command, setCommand] = useState("");
  const [comment, setComment] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<CronJob | null>(null);
  const [deleting, setDeleting] = useState(false);

  async function handleCreate(e: React.FormEvent) {
    e.preventDefault();
    if (!command.trim()) return;
    setSubmitting(true);
    try {
      await cronJobsApi.create({ schedule, command, comment, enabled: true });
      toast.success(t("cron.created"));
      setCommand("");
      setComment("");
      load();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("cron.createFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  async function toggleEnabled(j: CronJob) {
    setBusyId(j.id);
    try {
      await cronJobsApi.update(j.id, {
        schedule: j.schedule, command: j.command, comment: j.comment, enabled: !j.enabled,
      });
      toast.success(j.enabled ? t("cron.jobPaused") : t("cron.jobEnabled"));
      load();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("cron.updateFailed"));
    } finally {
      setBusyId(null);
    }
  }

  async function remove(j: CronJob) {
    setDeleting(true);
    try {
      await cronJobsApi.remove(j.id);
      toast.success(t("cron.deleted"));
      setDeleteTarget(null);
      load();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("cron.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  }

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("cron.title")}</h2>

      <Card className="mb-6">
        <CardHeader>
          <CardTitle className="text-base">{t("cron.addTitle")}</CardTitle>
          <CardDescription>
            {t("cron.addDescription")}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleCreate} className="space-y-4">
            <div className="grid grid-cols-2 gap-3">
              <div>
                <Label htmlFor="cron-schedule" className="text-xs">{t("cron.schedule")}</Label>
                <Input id="cron-schedule" value={schedule} onChange={(e) => setSchedule(e.target.value)} className="font-mono" />
                <div className="flex flex-wrap gap-1 mt-2">
                  {presets.map((p) => (
                    <Button
                      key={p.key}
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => setSchedule(p.schedule)}
                    >
                      {t(`cron.preset.${p.key}`)}
                    </Button>
                  ))}
                </div>
              </div>
              <div>
                <Label htmlFor="cron-comment" className="text-xs">{t("cron.comment")}</Label>
                <Input id="cron-comment" value={comment} onChange={(e) => setComment(e.target.value)} placeholder={t("cron.commentPlaceholder")} />
              </div>
            </div>
            <div>
              <Label htmlFor="cron-command" className="text-xs">{t("cron.command")}</Label>
              <Input
                id="cron-command"
                value={command}
                onChange={(e) => setCommand(e.target.value)}
                placeholder={t("cron.commandPlaceholder")}
                className="font-mono"
              />
            </div>
            <Button type="submit" disabled={submitting || !command.trim()}>
              <Plus className="h-3.5 w-3.5 mr-1" />
              {submitting ? t("common.saving") : t("cron.add")}
            </Button>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("cron.listTitle")}</CardTitle>
        </CardHeader>
        <CardContent>
          {loadError && <ErrorBanner message={loadError} onRetry={load} />}
          {loadError && jobs.length === 0 ? null : loading && jobs.length === 0 ? (
            <PageLoader />
          ) : jobs.length === 0 ? (
            <EmptyState icon={Clock} title={t("cron.emptyTitle")} description={t("cron.emptyDescription")} />
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("cron.schedule")}</TableHead>
                  <TableHead>{t("cron.command")}</TableHead>
                  <TableHead>{t("cron.colComment")}</TableHead>
                  <TableHead>{t("common.status")}</TableHead>
                  <TableHead className="text-right">{t("common.actions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {jobs.map((j) => (
                  <TableRow key={j.id}>
                    <TableCell className="font-mono text-xs">{j.schedule}</TableCell>
                    <TableCell className="font-mono text-xs max-w-md truncate" title={j.command}>{j.command}</TableCell>
                    <TableCell className="text-xs text-muted-foreground">{j.comment || NO_VALUE}</TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <Switch
                          checked={j.enabled}
                          disabled={busyId === j.id}
                          onCheckedChange={() => void toggleEnabled(j)}
                          aria-label={t("cron.enabledToggle")}
                        />
                        <span className="text-xs text-muted-foreground">
                          {j.enabled ? t("common.enabled") : t("cron.paused")}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell className="text-right">
                      <IconButton tooltip={t("common.delete")} disabled={busyId === j.id} onClick={() => setDeleteTarget(j)}>
                        <Trash2 className="h-3.5 w-3.5" />
                      </IconButton>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("cron.deleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription className="break-all">
              {t("cron.deleteDescription", { command: deleteTarget?.command, schedule: deleteTarget?.schedule })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                // Stay open until the request ends, so a failure is not lost behind a closed dialog.
                e.preventDefault();
                if (deleteTarget) void remove(deleteTarget);
              }}
            >
              {deleting ? t("cron.deleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
