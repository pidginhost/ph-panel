import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { domains as domainsApi, type MailClientSettings, type MailServer } from "../../lib/api/account";
import { CopyButton } from "../CopyButton";

interface MailClientSettingsCardProps {
  domainId: string;
  // The mailbox the settings are for. Without it the card says to sign in
  // with the full address of whichever mailbox is being set up.
  address?: string;
}

// MailClientSettingsCard shows how to set up a mail app by hand. The values
// come from the same source autoconfig and autodiscover serve.
export function MailClientSettingsCard({ domainId, address }: MailClientSettingsCardProps) {
  const { t } = useTranslation();
  const [settings, setSettings] = useState<MailClientSettings | null>(null);
  const [error, setError] = useState<string | null>(null);
  const generation = useRef(0);

  const load = useCallback(() => {
    const request = ++generation.current;
    setSettings(null);
    setError(null);
    domainsApi.mailClientSettings(domainId).then((res) => {
      if (generation.current === request) setSettings(res.data ?? null);
    }).catch((err: unknown) => {
      if (generation.current === request) setError(err instanceof Error && err.message ? err.message : t("emailPage.clientSettingsFailed"));
    });
  }, [domainId, t]);

  useEffect(() => {
    load();
    return () => { generation.current++; };
  }, [load]);

  if (error) return <ErrorBanner message={error} onRetry={load} />;
  if (!settings) return <PageLoader label={t("common.loading")} />;
  if (settings.mail_routing === "remote" || !settings.incoming || !settings.outgoing) {
    return <p className="text-sm text-muted-foreground">{t("emailPage.clientRemote", { domain: settings.domain })}</p>;
  }

  return (
    <div className="space-y-4">
      <div className="grid gap-3 md:grid-cols-3">
        <ServerBlock label={t("emailPage.clientIncoming", { protocol: settings.incoming.protocol.toUpperCase() })} server={settings.incoming} />
        <ServerBlock label={t("emailPage.clientOutgoing", { protocol: settings.outgoing.protocol.toUpperCase() })} server={settings.outgoing} />
        <section role="group" aria-label={t("emailPage.clientSignIn")} className="rounded-md border p-3 text-sm">
          <h4 className="mb-2 font-medium">{t("emailPage.clientSignIn")}</h4>
          <dl className="space-y-1">
            <div className="flex items-center justify-between gap-2">
              <dt className="text-muted-foreground">{t("emailPage.clientUsername")}</dt>
              <dd className="flex items-center gap-1 font-mono text-xs">
                {address ?? t("emailPage.clientUsernameAny")}
                {address && <CopyButton value={address} />}
              </dd>
            </div>
            <div className="flex items-center justify-between gap-2">
              <dt className="text-muted-foreground">{t("emailPage.password")}</dt>
              <dd className="text-xs">{t("emailPage.clientPasswordHint")}</dd>
            </div>
          </dl>
        </section>
      </div>
      <p className="text-xs text-muted-foreground">{t("emailPage.clientAutodetect")}</p>
    </div>
  );
}

function ServerBlock({ label, server }: { label: string; server: MailServer }) {
  const { t } = useTranslation();
  return (
    <section role="group" aria-label={label} className="rounded-md border p-3 text-sm">
      <h4 className="mb-2 font-medium">{label}</h4>
      <dl className="space-y-1">
        <div className="flex items-center justify-between gap-2">
          <dt className="text-muted-foreground">{t("emailPage.clientServer")}</dt>
          <dd className="flex items-center gap-1 font-mono text-xs">{server.host}<CopyButton value={server.host} /></dd>
        </div>
        <div className="flex items-center justify-between gap-2">
          <dt className="text-muted-foreground">{t("emailPage.clientPort")}</dt>
          <dd className="font-mono text-xs">{server.port}</dd>
        </div>
        <div className="flex items-center justify-between gap-2">
          <dt className="text-muted-foreground">{t("emailPage.clientSecurity")}</dt>
          <dd className="text-xs">{t(server.security === "starttls" ? "emailPage.clientSecurityStarttls" : "emailPage.clientSecurityTls")}</dd>
        </div>
      </dl>
    </section>
  );
}
