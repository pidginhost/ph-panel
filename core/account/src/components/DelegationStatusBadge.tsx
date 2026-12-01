import { useTranslation } from "react-i18next";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { formatRelativeTime } from "@phpanel/core-shared/lib/format";
import type { DelegationStatus } from "../lib/api/account";

// The shared status whose colour fits each result: healthy, partly done, broken, not known.
const tones: Record<DelegationStatus, string> = {
  pointed: "active",
  partial: "running",
  not_pointed: "failed",
  not_delegated: "failed",
  unknown: "unknown",
};

export function DelegationStatusBadge({
  status,
  checkedAt,
  stale,
}: {
  status: DelegationStatus;
  checkedAt: string | null;
  stale: boolean;
}) {
  const { t } = useTranslation();
  return (
    <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1">
      <StatusBadge status={tones[status]} label={t(`nameservers.status.${status}`)} />
      {checkedAt && (
        <span className="text-xs text-muted-foreground">
          {t("nameservers.checkedAgo", { age: formatRelativeTime(checkedAt) })}
        </span>
      )}
      {stale && <span className="text-xs text-muted-foreground">{t("nameservers.checking")}</span>}
    </span>
  );
}
