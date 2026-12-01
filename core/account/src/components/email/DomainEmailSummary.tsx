import { useTranslation } from "react-i18next";
import { Link } from "react-router";
import { Mail } from "lucide-react";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { Button } from "@phpanel/ui/components/button";

interface DomainEmailSummaryProps {
  domain: Domain;
  mailboxCount: number;
  forwarderCount: number;
}

// DomainEmailSummary stands in for email management on the domain page:
// mailboxes, forwarders and mail settings are managed in the email hub.
// The deliverability check is not run here because it resolves public DNS
// on every call; the hub runs it when its settings tab is opened.
export function DomainEmailSummary({ domain, mailboxCount, forwarderCount }: DomainEmailSummaryProps) {
  const { t } = useTranslation();
  const hubPath = `/email?domain=${encodeURIComponent(domain.id)}`;
  const routing = domain.mail_routing === "remote" ? t("emailPage.mailRoutingRemote") : t("emailPage.mailRoutingLocal");

  return (
    <section aria-labelledby="domain-email-summary-title" className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-md border p-4">
      <div className="flex items-start gap-3">
        <Mail className="mt-0.5 h-4 w-4 text-muted-foreground" aria-hidden />
        <div className="space-y-0.5 text-sm">
          <h3 id="domain-email-summary-title" className="font-medium">{t("emailPage.hubTitle")}</h3>
          <p className="text-muted-foreground">
            {t("emailPage.mailboxCount", { count: mailboxCount })}, {t("emailPage.forwarderCount", { count: forwarderCount })}
          </p>
          <p className="text-muted-foreground">{t("emailPage.mailRoutingSummary", { mode: routing })}</p>
        </div>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button asChild size="sm" variant="outline">
          <Link to={hubPath}>{t("emailPage.manageEmail")}</Link>
        </Button>
        <Button asChild size="sm" variant="ghost">
          <Link to={`${hubPath}&tab=settings`}>{t("emailPage.mailSettingsLink")}</Link>
        </Button>
      </div>
    </section>
  );
}
