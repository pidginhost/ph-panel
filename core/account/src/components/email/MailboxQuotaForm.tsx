import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

interface MailboxQuotaFormProps {
  mailbox: EmailAccount;
  onSaved: () => void;
}

// MailboxQuotaForm changes a mailbox's quota. A quota below what the
// mailbox already uses is refused here as it is by the API: the node would
// refuse new mail until the mailbox is cleaned up.
export function MailboxQuotaForm({ mailbox, onSaved }: MailboxQuotaFormProps) {
  const { t } = useTranslation();
  const [value, setValue] = useState(String(mailbox.quota_mb));
  const [saving, setSaving] = useState(false);
  const quota = Number(value);
  const valid = Number.isInteger(quota) && quota >= 1;
  const belowUsage = valid && quota < mailbox.used_mb;
  const changed = valid && quota !== mailbox.quota_mb;

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!changed || belowUsage) return;
    setSaving(true);
    try {
      await emailAccountsApi.updateQuota(mailbox.id, { quota_mb: quota });
      toast.success(t("emailPage.quotaSaved"));
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.quotaSaveFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className="space-y-1.5" onSubmit={(event) => void save(event)}>
      <Label htmlFor="mailbox-quota">{t("emailPage.quotaMb")}</Label>
      <div className="flex items-center gap-2">
        <Input
          id="mailbox-quota"
          type="number"
          min={1}
          step={1}
          value={value}
          onChange={(event) => setValue(event.target.value)}
          className="w-32"
          aria-describedby={belowUsage ? "mailbox-quota-error" : undefined}
        />
        <Button type="submit" size="sm" disabled={saving || !changed || belowUsage}>
          {saving ? t("common.saving") : t("emailPage.saveQuota")}
        </Button>
      </div>
      {belowUsage && (
        <p id="mailbox-quota-error" className="text-sm text-destructive">
          {t("emailPage.quotaBelowUsage", { used: mailbox.used_mb })}
        </p>
      )}
    </form>
  );
}
