import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { EmailAccount, MailboxSuspension } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

interface MailboxSuspensionFormProps {
  mailbox: EmailAccount;
  onSaved: () => void;
  onDirtyChange?: (dirty: boolean) => void;
}

const PARTS = [
  { key: "login", label: "emailPage.suspendLogin", hint: "emailPage.suspendLoginHint" },
  { key: "incoming", label: "emailPage.suspendIncoming", hint: "emailPage.suspendIncomingHint" },
  { key: "outgoing", label: "emailPage.suspendOutgoing", hint: "emailPage.suspendOutgoingHint" },
] as const;

function mailboxSuspension(mailbox: EmailAccount): MailboxSuspension {
  return {
    login: Boolean(mailbox.login_suspended),
    incoming: Boolean(mailbox.incoming_suspended),
    outgoing: Boolean(mailbox.outgoing_suspended),
  };
}

// MailboxSuspensionForm withdraws parts of a mailbox's service without
// deleting it. The three switches are saved together, so the API always
// gets the state the user saw; a successful save is the new baseline.
export function MailboxSuspensionForm({ mailbox, onSaved, onDirtyChange }: MailboxSuspensionFormProps) {
  const { t } = useTranslation();
  const [initial, setInitial] = useState(() => mailboxSuspension(mailbox));
  const [draft, setDraft] = useState(initial);
  const [saving, setSaving] = useState(false);
  const dirty = PARTS.some(({ key }) => draft[key] !== initial[key]);
  useEffect(() => { onDirtyChange?.(dirty); }, [dirty, onDirtyChange]);

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (!dirty) return;
    setSaving(true);
    try {
      await emailAccountsApi.updateSuspension(mailbox.id, draft);
      setInitial(draft);
      toast.success(t("emailPage.suspensionSaved"));
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.suspensionSaveFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className="space-y-4" onSubmit={(event) => void save(event)}>
      <p className="text-sm text-muted-foreground">{t("emailPage.suspensionDescription")}</p>
      <div className="divide-y rounded-md border">
        {PARTS.map(({ key, label, hint }) => {
          const id = `mailbox-suspend-${key}-${mailbox.id}`;
          return (
            <div key={key} className="flex items-start justify-between gap-4 p-3">
              <div className="space-y-0.5">
                <Label htmlFor={id}>{t(label)}</Label>
                <p id={`${id}-hint`} className="text-sm text-muted-foreground">{t(hint)}</p>
              </div>
              <Switch
                id={id}
                checked={draft[key]}
                aria-describedby={`${id}-hint`}
                onCheckedChange={(checked) => setDraft((current) => ({ ...current, [key]: checked }))}
                disabled={saving}
              />
            </div>
          );
        })}
      </div>
      <Button type="submit" disabled={saving || !dirty}>{saving ? t("common.saving") : t("common.save")}</Button>
    </form>
  );
}
