import { useTranslation } from "react-i18next";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";

const SUSPENDED_LABEL = [
  { field: "login_suspended", label: "emailPage.loginSuspended" },
  { field: "incoming_suspended", label: "emailPage.incomingSuspended" },
  { field: "outgoing_suspended", label: "emailPage.outgoingSuspended" },
] as const;

// MailboxStatusBadges says which parts of a mailbox are suspended, one
// badge each, or that it is active.
export function MailboxStatusBadges({ mailbox }: { mailbox: EmailAccount }) {
  const { t } = useTranslation();
  const suspended = SUSPENDED_LABEL.filter(({ field }) => mailbox[field]);
  if (suspended.length === 0) return <StatusBadge status="active" label={t("emailPage.statusActive")} />;
  return (
    <>
      {suspended.map(({ field, label }) => (
        <StatusBadge key={field} status="suspended" label={t(label)} />
      ))}
    </>
  );
}
