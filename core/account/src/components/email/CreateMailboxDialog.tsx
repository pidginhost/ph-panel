import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@phpanel/ui/components/dialog";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { emailAccounts as emailAccountsApi } from "../../lib/api/account";
import { PasswordFields } from "./PasswordFields";

interface CreateMailboxDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  domains: Domain[];
  defaultDomainId: string;
  onCreated: () => void;
}

export function CreateMailboxDialog({ open, onOpenChange, domains, defaultDomainId, onCreated }: CreateMailboxDialogProps) {
  const { t } = useTranslation();
  const [domainId, setDomainId] = useState("");
  const [localPart, setLocalPart] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [quota, setQuota] = useState("");
  const [saving, setSaving] = useState(false);

  // Reset only as the dialog opens. A parent rerender that hands over an
  // equal but new domains array must not wipe what the user has typed.
  const wasOpen = useRef(false);
  useEffect(() => {
    if (open && !wasOpen.current) {
      setDomainId(defaultDomainId || domains[0]?.id || "");
      setLocalPart("");
      setPassword("");
      setConfirm("");
      setQuota("");
    }
    wasOpen.current = open;
  }, [open, defaultDomainId, domains]);

  const domainName = domains.find((domain) => domain.id === domainId)?.name ?? "";

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!domainId || !localPart || !password) return;
    if (password !== confirm) {
      toast.error(t("emailPage.passwordMismatch"));
      return;
    }
    setSaving(true);
    try {
      // No quota lets the server apply the plan's own default, which a fixed
      // number here could exceed.
      await emailAccountsApi.create(domainId, { local_part: localPart, password, quota_mb: quota ? Number(quota) : undefined });
      toast.success(t("emailPage.emailCreated"));
      onCreated();
      onOpenChange(false);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.emailCreateFailed"));
    } finally {
      setSaving(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !saving && onOpenChange(next)}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("emailPage.newMailbox")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={(event) => void submit(event)}>
          {domains.length > 1 && (
            <div className="space-y-1.5">
              <Label htmlFor="new-mailbox-domain">{t("emailPage.domainFilter")}</Label>
              <Select value={domainId} onValueChange={setDomainId}>
                <SelectTrigger id="new-mailbox-domain" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {domains.map((domain) => (
                    <SelectItem key={domain.id} value={domain.id}>{domain.name}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="new-mailbox-local">{t("emailPage.address")}</Label>
            <div className="flex items-center gap-2">
              <Input
                id="new-mailbox-local"
                value={localPart}
                onChange={(event) => setLocalPart(event.target.value)}
                placeholder={t("emailPage.localPartPlaceholder")}
                autoComplete="off"
                required
              />
              <span className="shrink-0 text-sm text-muted-foreground">@{domainName}</span>
            </div>
          </div>
          <PasswordFields
            passwordId="new-mailbox-password"
            confirmId="new-mailbox-confirm"
            passwordLabel={t("emailPage.password")}
            confirmLabel={t("emailPage.confirmPassword")}
            password={password}
            confirm={confirm}
            onPasswordChange={setPassword}
            onConfirmChange={setConfirm}
            required
          />
          <div className="space-y-1.5">
            <Label htmlFor="new-mailbox-quota">{t("emailPage.quotaMb")}</Label>
            <Input
              id="new-mailbox-quota"
              type="number"
              min={1}
              step={1}
              value={quota}
              onChange={(event) => setQuota(event.target.value)}
              placeholder={t("emailPage.quotaPlanDefault")}
              className="w-40"
            />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)} disabled={saving}>
              {t("common.cancel")}
            </Button>
            <Button type="submit" disabled={saving || !domainId || !localPart || !password}>
              {saving ? t("common.saving") : t("emailPage.createMailbox")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
