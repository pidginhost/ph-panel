import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Textarea } from "@phpanel/ui/components/textarea";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";

interface AutoresponderFormProps {
  email: EmailAccount;
  address: string;
  onSaved: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  actions: (state: { saving: boolean }) => ReactNode;
}

// AutoresponderForm edits one mailbox's auto-reply. It starts from the
// mailbox as given and keeps its draft when the mailbox prop refreshes; a
// successful save becomes the new clean baseline.
export function AutoresponderForm({ email, address, onSaved, onDirtyChange, actions }: AutoresponderFormProps) {
  const { t } = useTranslation();
  const stored = (mailbox: EmailAccount) => ({
    enabled: Boolean(mailbox.autoresponder_enabled),
    subject: mailbox.autoresponder_subject || t("emailPage.autoresponderDefaultSubject", { address }),
    body: mailbox.autoresponder_body || "",
  });
  const [initial, setInitial] = useState(() => stored(email));
  const [enabled, setEnabled] = useState(initial.enabled);
  const [subject, setSubject] = useState(initial.subject);
  const [body, setBody] = useState(initial.body);
  const [saving, setSaving] = useState(false);

  const dirty = enabled !== initial.enabled || subject !== initial.subject || body !== initial.body;
  useEffect(() => { onDirtyChange?.(dirty); }, [dirty, onDirtyChange]);

  async function save(event: React.FormEvent) {
    event.preventDefault();
    if (enabled && !subject.trim()) {
      toast.error(t("emailPage.autoresponderSubjectRequired"));
      return;
    }
    if (enabled && !body.trim()) {
      toast.error(t("emailPage.autoresponderBodyRequired"));
      return;
    }
    setSaving(true);
    try {
      const res = await emailAccountsApi.updateAutoresponder(email.id, { enabled, subject, body });
      // Show what the server stored: it can differ from what was typed.
      const next = res.data ? stored(res.data) : { enabled, subject, body };
      setInitial(next);
      setEnabled(next.enabled);
      setSubject(next.subject);
      setBody(next.body);
      toast.success(t("emailPage.autoresponderSaved"));
      onSaved();
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.autoresponderSaveFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <form className="space-y-4" onSubmit={(event) => void save(event)}>
      <div className="flex items-center gap-2">
        <Checkbox id={`mail-autoresponder-enabled-${email.id}`} checked={enabled} onCheckedChange={(checked) => setEnabled(Boolean(checked))} />
        <Label htmlFor={`mail-autoresponder-enabled-${email.id}`}>{t("emailPage.autoresponderEnabled")}</Label>
      </div>
      <div className="space-y-1.5">
        <Label htmlFor={`mail-autoresponder-subject-${email.id}`}>{t("emailPage.autoresponderSubject")}</Label>
        <Input
          id={`mail-autoresponder-subject-${email.id}`}
          value={subject}
          onChange={(event) => setSubject(event.target.value)}
          maxLength={255}
          disabled={!enabled}
        />
      </div>
      <div className="space-y-1.5">
        <Label htmlFor={`mail-autoresponder-body-${email.id}`}>{t("emailPage.autoresponderBody")}</Label>
        <Textarea
          id={`mail-autoresponder-body-${email.id}`}
          value={body}
          onChange={(event) => setBody(event.target.value)}
          rows={7}
          maxLength={10000}
          disabled={!enabled}
        />
      </div>
      {actions({ saving })}
    </form>
  );
}
