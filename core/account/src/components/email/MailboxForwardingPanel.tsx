import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Plus } from "lucide-react";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { Button } from "@phpanel/ui/components/button";
import { emailForwarders as emailForwardersApi } from "../../lib/api/account";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { useQuota } from "../../hooks/useQuota";
import { ForwarderDialog } from "./ForwarderDialog";
import { ForwarderTable } from "./ForwarderTable";

interface MailboxForwardingPanelProps {
  mailbox: EmailAccount;
  address: string;
}

// MailboxForwardingPanel shows the forwarders that touch this mailbox:
// those that copy its mail elsewhere and those that deliver other
// addresses into it.
export function MailboxForwardingPanel({ mailbox, address }: MailboxForwardingPanelProps) {
  const { t } = useTranslation();
  const { atLimit, remainingLabel, refresh: refreshQuota, error: quotaError } = useQuota();
  const forwarders = useLoadedList(emailForwardersApi.listAll, t("emailPage.forwardersLoadFailed"));
  const [creating, setCreating] = useState(false);
  const forwarderLimit = atLimit("email_forwarders");
  const target = address.toLowerCase();
  const related = forwarders.items.filter((forwarder) =>
    forwarder.source.toLowerCase() === target || forwarder.destination.toLowerCase() === target);

  function changed() {
    forwarders.reload();
    refreshQuota();
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm text-muted-foreground">{t("emailPage.forwardingDescription")}</p>
        <Button size="sm" onClick={() => setCreating(true)} disabled={forwarderLimit}>
          <Plus className="mr-1 h-3.5 w-3.5" aria-hidden />{t("emailPage.newForwarder")}
        </Button>
      </div>
      {forwarderLimit && (
        <p className="text-sm text-muted-foreground">
          {t("emailPage.forwarderLimitReached")}: {remainingLabel("email_forwarders")}
        </p>
      )}
      {quotaError && <p className="text-sm text-muted-foreground">{quotaError}</p>}
      {forwarders.error && <ErrorBanner message={forwarders.error} onRetry={forwarders.reload} />}
      {!forwarders.error && forwarders.loading && forwarders.items.length === 0 && <PageLoader label={t("common.loading")} />}
      {(forwarders.items.length > 0 || (!forwarders.error && !forwarders.loading)) && (
        <ForwarderTable forwarders={related} emptyMessage={t("emailPage.noMailboxForwarders")} onChanged={changed} />
      )}
      <ForwarderDialog
        open={creating}
        onOpenChange={setCreating}
        domains={[{ id: mailbox.domain_id, name: mailbox.domain_name ?? "" }]}
        defaultDomainId={mailbox.domain_id}
        defaultSource={mailbox.local_part}
        onSaved={changed}
      />
    </div>
  );
}
