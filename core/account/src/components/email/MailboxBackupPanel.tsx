import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Download, Upload } from "lucide-react";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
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
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";
import { downloadMailboxExport } from "./mailbox-export";

// Matches accountMailboxArchiveLimitBytes in the mailbox import handler.
const MAX_IMPORT_MB = 512;

interface MailboxBackupPanelProps {
  mailbox: EmailAccount;
  address: string;
  onChanged: () => void;
}

export function MailboxBackupPanel({ mailbox, address, onChanged }: MailboxBackupPanelProps) {
  const { t } = useTranslation();
  const fileInput = useRef<HTMLInputElement | null>(null);
  // The file outlives the open flag so the dialog still names it while it
  // animates out.
  const [pendingFile, setPendingFile] = useState<File | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState<"export" | "import" | null>(null);

  async function exportArchive() {
    setBusy("export");
    try {
      await downloadMailboxExport(mailbox.id, address);
      toast.success(t("emailPage.mailboxExported"));
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.mailboxExportFailed"));
    } finally {
      setBusy(null);
    }
  }

  // The confirmation stays open while the archive uploads, and after a
  // failure, so the import can be tried again from it.
  async function importArchive() {
    if (!pendingFile || busy !== null) return;
    setBusy("import");
    try {
      await emailAccountsApi.importMailbox(mailbox.id, pendingFile);
      toast.success(t("emailPage.mailboxImported"));
      setConfirming(false);
      onChanged();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.mailboxImportFailed"));
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="space-y-4">
      <p className="text-sm text-muted-foreground">{t("emailPage.backupDescription", { max: MAX_IMPORT_MB })}</p>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" disabled={busy !== null} onClick={() => void exportArchive()}>
          <Download className="mr-1 h-3.5 w-3.5" aria-hidden />
          {busy === "export" ? t("emailPage.exporting") : t("emailPage.exportMailbox")}
        </Button>
        <Button variant="outline" disabled={busy !== null} onClick={() => fileInput.current?.click()}>
          <Upload className="mr-1 h-3.5 w-3.5" aria-hidden />
          {busy === "import" ? t("emailPage.importing") : t("emailPage.importMailbox")}
        </Button>
        <input
          ref={fileInput}
          type="file"
          accept=".tar.gz,.tgz,application/gzip,application/x-gzip,application/octet-stream"
          className="hidden"
          aria-label={t("emailPage.importMailbox")}
          onChange={(event) => {
            const file = event.target.files?.[0];
            event.target.value = "";
            if (!file) return;
            if (file.size > MAX_IMPORT_MB * 1024 * 1024) {
              toast.error(t("emailPage.importTooLarge", { file: file.name, max: MAX_IMPORT_MB }));
              return;
            }
            setPendingFile(file);
            setConfirming(true);
          }}
        />
      </div>
      <AlertDialog open={confirming} onOpenChange={(open) => busy === null && setConfirming(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("emailPage.importConfirmTitle", { address })}</AlertDialogTitle>
            <AlertDialogDescription>{t("emailPage.importConfirmDescription", { file: pendingFile?.name ?? "" })}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy !== null}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              disabled={busy !== null}
              onClick={(event) => {
                event.preventDefault();
                void importArchive();
              }}
            >
              {busy === "import" ? t("emailPage.importing") : t("emailPage.importAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
