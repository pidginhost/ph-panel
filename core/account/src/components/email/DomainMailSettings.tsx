import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { Domain } from "@phpanel/core-shared/lib/types";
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
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { domains as domainsApi } from "../../lib/api/account";
import { DeliverabilityPanel } from "../DeliverabilityPanel";
import { MailClientSettingsCard } from "./MailClientSettingsCard";

type MailRouting = "local" | "remote";
type MTASTSMode = "none" | "testing" | "enforce";

interface DomainMailSettingsProps {
  domain: Domain;
  onChanged: () => void;
}

// DomainMailSettings holds the per-domain mail settings: where mail for the
// domain is delivered, its MTA-STS mode, and whether its mail DNS records
// are published.
export function DomainMailSettings({ domain, onChanged }: DomainMailSettingsProps) {
  const { t } = useTranslation();
  const [saving, setSaving] = useState<"routing" | "mta-sts" | null>(null);
  const [confirmRemote, setConfirmRemote] = useState(false);
  // Read when the dialog opens: the save turns MTA-STS off, and the warning
  // must not vanish from the dialog while it animates out.
  const [warnMtaSts, setWarnMtaSts] = useState(false);
  // The selects show the value being saved, then the server's answer, until
  // the reloaded domain replaces the one the change was made on.
  const [saved, setSaved] = useState<{ base: Domain; value: Domain } | null>(null);
  const shown = saved?.base === domain ? saved.value : domain;
  const routing: MailRouting = shown.mail_routing || "local";
  const mtaSts: MTASTSMode = shown.mta_sts_mode || "none";
  const remote = routing === "remote";

  async function updateRouting(value: MailRouting) {
    const before = saved;
    setSaving("routing");
    setSaved({ base: domain, value: { ...shown, mail_routing: value } });
    try {
      const res = await domainsApi.updateMailRouting(domain.id, value);
      if (res.data) setSaved({ base: domain, value: res.data });
      toast.success(t("emailPage.mailRoutingSaved"));
      setConfirmRemote(false);
      onChanged();
    } catch (err) {
      setSaved(before);
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.mailRoutingSaveFailed"));
    } finally {
      setSaving(null);
    }
  }

  // Routing mail away stops delivery to every mailbox on the domain, so that
  // direction is confirmed first. The confirmation stays open until the
  // change is saved, and after a failure.
  function chooseRouting(value: MailRouting) {
    if (value === routing) return;
    if (value === "remote") {
      setWarnMtaSts(mtaSts !== "none");
      setConfirmRemote(true);
    } else {
      void updateRouting(value);
    }
  }

  async function updateMTASTS(value: MTASTSMode) {
    if (value === mtaSts) return;
    const before = saved;
    setSaving("mta-sts");
    setSaved({ base: domain, value: { ...shown, mta_sts_mode: value } });
    try {
      const res = await domainsApi.updateMTASTSMode(domain.id, value);
      if (res.data) setSaved({ base: domain, value: res.data });
      toast.success(t("emailPage.mtaStsSaved"));
      onChanged();
    } catch (err) {
      setSaved(before);
      toast.error(err instanceof Error && err.message ? err.message : t("emailPage.mtaStsSaveFailed"));
    } finally {
      setSaving(null);
    }
  }

  return (
    <div className="space-y-6">
      <Card className="max-w-3xl">
        <CardHeader>
          <CardTitle className="text-base">{t("emailPage.domainSettingsTitle", { domain: domain.name })}</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4 sm:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="domain-mail-routing">{t("emailPage.mailRouting")}</Label>
            <Select
              value={routing}
              onValueChange={(value) => chooseRouting(value as MailRouting)}
              disabled={saving !== null}
            >
              <SelectTrigger id="domain-mail-routing" className="w-full" aria-label={t("emailPage.mailRouting")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="local">{t("emailPage.mailRoutingLocal")}</SelectItem>
                <SelectItem value="remote">{t("emailPage.mailRoutingRemote")}</SelectItem>
              </SelectContent>
            </Select>
            <p className="text-xs text-muted-foreground">{t("emailPage.mailRoutingHint")}</p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="domain-mta-sts">{t("emailPage.mtaSts")}</Label>
            <Select
              value={mtaSts}
              onValueChange={(value) => void updateMTASTS(value as MTASTSMode)}
              disabled={saving !== null || remote}
            >
              <SelectTrigger id="domain-mta-sts" className="w-full" aria-label={t("emailPage.mtaSts")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="none">{t("emailPage.mtaStsNone")}</SelectItem>
                <SelectItem value="testing">{t("emailPage.mtaStsTesting")}</SelectItem>
                <SelectItem value="enforce">{t("emailPage.mtaStsEnforce")}</SelectItem>
              </SelectContent>
            </Select>
            <p className="text-xs text-muted-foreground">{t(remote ? "emailPage.mtaStsNeedsLocal" : "emailPage.mtaStsHint")}</p>
          </div>
        </CardContent>
      </Card>
      <section aria-label={t("emailPage.sectionConnect")} className="max-w-3xl space-y-2">
        <h3 className="text-base font-semibold">{t("emailPage.sectionConnect")}</h3>
        <MailClientSettingsCard key={`${domain.id}:${domain.mail_routing}`} domainId={domain.id} />
      </section>
      <section aria-label={t("emailPage.deliverability")} className="max-w-3xl space-y-2">
        <h3 className="text-base font-semibold">{t("emailPage.deliverability")}</h3>
        <DeliverabilityPanel domainId={domain.id} />
      </section>
      <AlertDialog open={confirmRemote} onOpenChange={(open) => saving === null && setConfirmRemote(open)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("emailPage.remoteRoutingTitle", { domain: domain.name })}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("emailPage.remoteRoutingDescription", { domain: domain.name })}
              {warnMtaSts && ` ${t("emailPage.remoteRoutingMtaSts")}`}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={saving !== null}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              disabled={saving !== null}
              onClick={(event) => {
                event.preventDefault();
                void updateRouting("remote");
              }}
            >
              {saving === "routing" ? t("common.saving") : t("emailPage.remoteRoutingAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
