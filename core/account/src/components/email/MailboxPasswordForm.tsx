import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";
import { PasswordFields } from "./PasswordFields";

export function MailboxPasswordForm({ mailbox }: { mailbox: EmailAccount }) {
  const { t } = useTranslation();
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [saving, setSaving] = useState(false);
  // Counts saves; a new key hides the fields again for the next password.
  const [round, setRound] = useState(0);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!password) {
      toast.error(t("emailPage.passwordRequired"));
      return;
    }
    if (password !== confirm) {
      toast.error(t("emailPage.passwordMismatch"));
      return;
    }
    setSaving(true);
    try {
      await emailAccountsApi.resetPassword(mailbox.id, { password });
      toast.success(t("emailPage.passwordReset"));
      setPassword("");
      setConfirm("");
      setRound((current) => current + 1);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.passwordResetFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className="max-w-md space-y-4" onSubmit={(event) => void submit(event)}>
      <p className="text-sm text-muted-foreground">{t("emailPage.resetPasswordDesc")}</p>
      <PasswordFields
        key={round}
        passwordId="mailbox-new-password"
        confirmId="mailbox-new-password-confirm"
        passwordLabel={t("emailPage.newPassword")}
        confirmLabel={t("emailPage.confirmNewPassword")}
        password={password}
        confirm={confirm}
        onPasswordChange={setPassword}
        onConfirmChange={setConfirm}
      />
      <Button type="submit" disabled={saving || !password}>
        {saving ? t("common.saving") : t("emailPage.changePassword")}
      </Button>
    </form>
  );
}
