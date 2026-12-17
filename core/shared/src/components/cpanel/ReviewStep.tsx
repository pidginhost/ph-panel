import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Badge } from "@phpanel/ui/components/badge";
import type { CpanelHtaccessFinding, CpanelMigrationPlan } from "../../lib/api/cpanel-migrations";

export interface ReviewStepProps {
  plan: CpanelMigrationPlan;
  onApply: () => void;
  onCancel?: () => void;
  applying?: boolean;
}

/**
 * ReviewStep shows what the archive held and collects the operator's decision.
 *
 * It renders every resource class the parser reports, including the empty
 * ones. An absent section reads as "the archive had none of these"; a section
 * that says so reads as "we looked". The difference matters when a class is
 * missing because the parser could not read it.
 */
export function ReviewStep({ plan, onApply, onCancel, applying }: ReviewStepProps) {
  const { t } = useTranslation();
  const warnings = plan.warnings ?? [];

  return (
    <Card>
      <CardHeader>
        <CardTitle>
          {t("cpanelMigrations.reviewTitle", { username: plan.username, domain: plan.main_domain })}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-6">
        <Section title={t("cpanelMigrations.section.domains")} count={plan.domains?.length ?? 0}>
          <List
            items={(plan.domains ?? []).map((d) => (
              <span key={d.name}>
                <span>{d.name}</span>
                <span className="text-muted-foreground"> {d.type}</span>
                {d.document_root ? (
                  <span className="text-muted-foreground"> {t("cpanelMigrations.docRootAt", { path: d.document_root })}</span>
                ) : null}
              </span>
            ))}
          />
        </Section>

        <Section title={t("cpanelMigrations.section.databases")} count={plan.databases?.length ?? 0}>
          <List
            items={(plan.databases ?? []).map((db) => (
              <span key={`${db.engine}:${db.name}`}>
                <span>{db.name}</span>
                <span className="text-muted-foreground"> {db.engine}</span>
              </span>
            ))}
          />
        </Section>

        <Section title={t("cpanelMigrations.section.mailboxes")} count={plan.email_accounts?.length ?? 0}>
          <List
            items={(plan.email_accounts ?? []).map((m) => (
              <span key={m.address}>{m.address}</span>
            ))}
          />
        </Section>

        <Section title={t("cpanelMigrations.section.forwarders")} count={plan.forwarders?.length ?? 0}>
          <List
            items={(plan.forwarders ?? []).map((f) => (
              <span key={`${f.source}->${f.destination}`}>
                {t("cpanelMigrations.forwardTo", { source: f.source, destination: f.destination })}
              </span>
            ))}
          />
        </Section>

        <Section title={t("cpanelMigrations.section.dnsZones")} count={plan.dns_zones?.length ?? 0}>
          <List items={(plan.dns_zones ?? []).map((z) => <span key={z}>{z}</span>)} />
        </Section>

        <Section title={t("cpanelMigrations.section.htaccess")} count={plan.htaccess?.length ?? 0}>
          <HtaccessReport findings={plan.htaccess ?? []} />
        </Section>

        {warnings.length > 0 ? (
          <div className="space-y-2">
            <h3 className="text-sm font-medium">{t("cpanelMigrations.parserWarnings")}</h3>
            <ul className="space-y-1 text-sm text-muted-foreground">
              {warnings.map((warning) => (
                <li key={warning}>{warning}</li>
              ))}
            </ul>
          </div>
        ) : null}

        <p className="text-sm text-muted-foreground">
          {t("cpanelMigrations.passwordsNote")}
        </p>

        <div className="flex gap-2">
          {onCancel ? (
            <Button variant="outline" onClick={onCancel} disabled={applying}>
              {t("cpanelMigrations.cancel")}
            </Button>
          ) : null}
          <Button onClick={onApply} disabled={applying}>
            {applying ? t("cpanelMigrations.creatingAccount") : t("cpanelMigrations.createAccount")}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

function Section({
  title,
  count,
  children,
}: {
  title: string;
  count: number;
  children: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2">
        <h3 className="text-sm font-medium">{title}</h3>
        <Badge variant="outline">{count}</Badge>
      </div>
      {count === 0 ? <p className="text-sm text-muted-foreground">{t("cpanelMigrations.noneFound")}</p> : children}
    </div>
  );
}

const htaccessStatusVariant = {
  covered: "secondary",
  equivalent: "secondary",
  manual: "warning",
  unsupported: "destructive",
} as const;

/** HtaccessReport lists each site's .htaccess rules under its domain. */
function HtaccessReport({ findings }: { findings: CpanelHtaccessFinding[] }) {
  const { t } = useTranslation();
  const domains = [...new Set(findings.map((f) => f.domain))];
  return (
    <div className="space-y-4">
      <p className="text-sm text-muted-foreground">{t("cpanelMigrations.htaccess.note")}</p>
      {domains.map((domain) => (
        <div key={domain} className="space-y-1">
          <h4 className="text-sm font-medium">{domain}</h4>
          <ul className="space-y-2 text-sm">
            {findings
              .filter((f) => f.domain === domain)
              .map((f, index) => (
                <li key={index} className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono text-xs">
                      {f.line > 0 ? t("cpanelMigrations.htaccess.lineAt", { file: f.file, line: f.line }) : f.file}
                    </span>
                    <Badge variant={htaccessStatusVariant[f.status] ?? "outline"}>
                      {t(`cpanelMigrations.htaccess.status.${f.status}`)}
                    </Badge>
                    <span className="text-muted-foreground">{t(`cpanelMigrations.htaccess.feature.${f.feature}`)}</span>
                  </div>
                  {f.text ? <div className="break-all font-mono text-xs text-muted-foreground">{f.text}</div> : null}
                </li>
              ))}
          </ul>
        </div>
      ))}
    </div>
  );
}

function List({ items }: { items: ReactNode[] }) {
  return (
    <ul className="space-y-1 text-sm">
      {items.map((item, index) => (
        <li key={index}>{item}</li>
      ))}
    </ul>
  );
}
