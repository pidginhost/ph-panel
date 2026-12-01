import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Download } from "lucide-react";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";
import { downloadMailboxExport } from "./mailbox-export";

interface DeleteMailboxPanelProps {
  mailbox: EmailAccount;
  address: string;
  onDeleted: () => void;
}

// DeleteMailboxPanel removes a mailbox and every message in it, so it asks
// for the address to be typed rather than a single click.
export function DeleteMailboxPanel({ mailbox, address, onDeleted }: DeleteMailboxPanelProps) {
  const { t } = useTranslation();
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState<"export" | "delete" | null>(null);
  const confirmed = typed.trim().toLowerCase() === address.toLowerCase();

  async function exportFirst() {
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

  async function remove(event: React.FormEvent) {
    event.preventDefault();
    if (!confirmed) return;
    setBusy("delete");
    try {
      await emailAccountsApi.delete(mailbox.id);
      toast.success(t("emailPage.deletedSuccessfully"));
      onDeleted();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.deleteFailed"));
      setBusy(null);
    }
  }

  return (
    <form className="max-w-lg space-y-4 rounded-md border border-destructive/40 p-4" onSubmit={(event) => void remove(event)}>
      <p className="text-sm">{t("emailPage.deleteMailboxDescription")}</p>
      <Button type="button" variant="outline" size="sm" disabled={busy !== null} onClick={() => void exportFirst()}>
        <Download className="mr-1 h-3.5 w-3.5" aria-hidden />
        {busy === "export" ? t("emailPage.exporting") : t("emailPage.exportMailbox")}
      </Button>
      <div className="space-y-1.5">
        <Label htmlFor="mailbox-delete-confirm">{t("emailPage.typeAddressToConfirm", { address })}</Label>
        <Input
          id="mailbox-delete-confirm"
          value={typed}
          onChange={(event) => setTyped(event.target.value)}
          autoComplete="off"
          spellCheck={false}
        />
      </div>
      <Button type="submit" variant="destructive" disabled={!confirmed || busy !== null}>
        {t("emailPage.deleteMailbox")}
      </Button>
    </form>
  );
}
