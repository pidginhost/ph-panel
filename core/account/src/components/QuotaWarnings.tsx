import { useTranslation } from "react-i18next";
import i18n from "@phpanel/core-shared/i18n";
import { formatMB, formatPercent } from "@phpanel/core-shared/lib/format";
import { Alert, AlertDescription, AlertTitle } from "@phpanel/ui/components/alert";
import { Progress } from "@phpanel/ui/components/progress";
import { AlertTriangle } from "lucide-react";
import type { AccountUsageResponse } from "../lib/api/account";

export function QuotaWarnings({ data, className = "" }: { data: AccountUsageResponse | null; className?: string }) {
  const { t } = useTranslation();
  const warnings = data?.quota_warnings ?? [];
  if (warnings.length === 0) return null;

  const hasCritical = warnings.some((w) => w.level === "critical");
  return (
    <Alert variant={hasCritical ? "destructive" : "default"} className={className}>
      <AlertTriangle className="h-4 w-4" />
      <AlertTitle>{t(hasCritical ? "quota.criticalTitle" : "quota.warningTitle")}</AlertTitle>
      <AlertDescription>
        <div className="w-full space-y-2">
          {warnings.map((w) => {
            // A resource this build has no name for is shown as the server sent it.
            const resource = i18n.exists(`quota.${w.resource}`) ? t(`quota.${w.resource}`) : w.resource;
            return (
              <div key={w.resource} className="space-y-1">
                <div className="flex items-center justify-between gap-3 text-xs">
                  <span>
                    {t("quota.usageLine", {
                      resource,
                      used: formatMB(w.used_mb),
                      limit: formatMB(w.limit_mb),
                      percent: formatPercent(w.percent),
                    })}
                  </span>
                </div>
                <Progress value={Math.max(0, Math.min(100, w.percent))} className="h-1.5" />
              </div>
            );
          })}
        </div>
      </AlertDescription>
    </Alert>
  );
}
