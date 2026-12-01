import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { EmailAccount, MailboxUsage } from "@phpanel/core-shared/lib/types";
import { formatBytes } from "@phpanel/core-shared/lib/format";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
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
import { Button } from "@phpanel/ui/components/button";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

const CLEANABLE_FOLDERS = new Set(["Trash", "Junk", "Spam"]);
const AGE_OPTIONS = [30, 90, 180, 365];

interface PendingCleanup {
  folder: string;
  name: string;
  action: "empty_folder" | "delete_older_than";
  days: number;
}

interface MailboxStoragePanelProps {
  mailbox: EmailAccount;
  onChanged: () => void;
  // Called once a live usage check has answered. The check also refreshes
  // the stored usage, which the rest of the page reads from the mailbox.
  onUsageLoaded?: () => void;
}

// MailboxStoragePanel asks the mailbox's node for live folder sizes and
// offers cleanup. Cleanup deletes mail for good, so it waits for a
// confirmation, which stays open until the server has answered and after
// a failure. Only the newest request may write state, so an answer
// from an earlier visit to the section cannot replace a fresher one.
export function MailboxStoragePanel({ mailbox, onChanged, onUsageLoaded }: MailboxStoragePanelProps) {
  const { t } = useTranslation();
  const [usage, setUsage] = useState<MailboxUsage | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [age, setAge] = useState(AGE_OPTIONS[0]);
  // The request outlives the open flag so the dialog still names the folder
  // while it animates out.
  const [pending, setPending] = useState<PendingCleanup | null>(null);
  const [confirming, setConfirming] = useState(false);
  const generation = useRef(0);

  const load = useCallback(() => {
    const request = ++generation.current;
    setUsage(null);
    setError(null);
    emailAccountsApi.usage(mailbox.id).then((res) => {
      if (generation.current !== request) return;
      setUsage(res.data ?? null);
      onUsageLoaded?.();
    }).catch((err: unknown) => {
      if (generation.current === request) setError(err instanceof Error && err.message ? err.message : t("emailPage.usageFailed"));
    });
  }, [mailbox.id, onUsageLoaded, t]);

  useEffect(() => {
    load();
    return () => { generation.current++; };
  }, [load]);

  function ask(request: PendingCleanup) {
    setPending(request);
    setConfirming(true);
  }

  async function cleanup() {
    const target = pending;
    if (!target || busy) return;
    const { folder, action } = target;
    const request = generation.current;
    setBusy(true);
    try {
      const payload = action === "delete_older_than" ? { action, folder, older_than_days: target.days } : { action, folder };
      const res = await emailAccountsApi.cleanup(mailbox.id, payload);
      if (generation.current === request && res.data?.usage) setUsage(res.data.usage);
      const removed = res.data?.removed_messages;
      toast.success(typeof removed === "number" ? t("emailPage.cleanupRemoved", { count: removed }) : t("emailPage.cleanupDone"));
      setConfirming(false);
      onChanged();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.cleanupFailed"));
    } finally {
      setBusy(false);
    }
  }

  if (error) return <ErrorBanner message={error} onRetry={load} />;
  if (!usage) return <PageLoader label={t("common.loading")} />;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-muted-foreground">
          {t("emailPage.storageTotal", { size: formatBytes(usage.total_bytes), count: usage.total_messages })}
        </p>
        <div className="flex items-center gap-2">
          <Label htmlFor="mailbox-cleanup-age" className="text-sm text-muted-foreground">{t("emailPage.cleanupAge")}</Label>
          <Select value={String(age)} onValueChange={(value) => setAge(Number(value))}>
            <SelectTrigger id="mailbox-cleanup-age" className="w-32" aria-label={t("emailPage.cleanupAge")}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {AGE_OPTIONS.map((days) => (
                <SelectItem key={days} value={String(days)}>{t("emailPage.days", { count: days })}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>
      <ul className="grid gap-2 sm:grid-cols-2">
        {usage.folders.map((folder) => {
          const name = folder.display_name || folder.folder;
          return (
            <li key={folder.folder} aria-label={name} className="rounded border p-3 text-sm">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium">{name}</span>
                <span className="text-xs text-muted-foreground">
                  {t("emailPage.folderUsage", { size: formatBytes(folder.bytes), count: folder.messages })}
                </span>
              </div>
              {(CLEANABLE_FOLDERS.has(folder.folder) || folder.messages > 0) && (
                <div className="mt-2 flex flex-wrap gap-2">
                  {CLEANABLE_FOLDERS.has(folder.folder) && (
                    <Button size="sm" variant="outline" disabled={busy} onClick={() => ask({ folder: folder.folder, name, action: "empty_folder", days: age })}>
                      {t("emailPage.emptyFolder")}
                    </Button>
                  )}
                  {folder.messages > 0 && (
                    <Button size="sm" variant="ghost" disabled={busy} onClick={() => ask({ folder: folder.folder, name, action: "delete_older_than", days: age })}>
                      {t("emailPage.deleteOlderThan", { count: age })}
                    </Button>
                  )}
                </div>
              )}
            </li>
          );
        })}
      </ul>
      <AlertDialog open={confirming} onOpenChange={(open) => !busy && setConfirming(open)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {pending?.action === "delete_older_than"
                ? t("emailPage.cleanupOlderTitle", { count: pending.days, folder: pending.name })
                : t("emailPage.cleanupEmptyTitle", { folder: pending?.name ?? "" })}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("emailPage.cleanupConfirmDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={busy}
              onClick={(event) => {
                event.preventDefault();
                void cleanup();
              }}
            >
              {busy ? t("emailPage.deleting") : t("emailPage.cleanupConfirmAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
