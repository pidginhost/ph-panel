import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useTranslation } from "react-i18next";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Database, Forward, Globe, HardDrive, Mail, MemoryStick, Network, ParkingCircle, Send, Users } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import type { TFunction } from "i18next";
import { formatMB, formatPercent } from "@phpanel/core-shared/lib/format";
import type { AccountUsageResponse, QuotaSummary, QuotaUsage } from "../lib/api/account";

interface CompactQuotaItem {
  key: Exclude<keyof QuotaSummary, "disk" | "bandwidth" | "redis">;
  label: string;
  icon: LucideIcon;
}

// barTone maps usage percent to a state-aware Tailwind class pair.
// Below 70% the bar tracks the primary text colour so headline metrics
// read as healthy; 70–89% switches to amber as a soft warning; 90%+ uses
// the destructive token so a full quota stops looking identical to a
// fresh one. The container background stays neutral so the fill is the
// only visual change.
function barTone(percent: number, unlimited: boolean) {
  if (unlimited) return "bg-muted-foreground/40";
  if (percent >= 90) return "bg-destructive";
  if (percent >= 70) return "bg-amber-500";
  return "bg-foreground/80";
}

function formatUsageShort(quota: QuotaUsage) {
  return `${quota.used} / ${quota.unlimited ? "∞" : quota.limit}`;
}

function HeadlineQuota({
  t,
  quota,
  label,
  icon: Icon,
}: {
  t: TFunction;
  quota: QuotaUsage;
  label: string;
  icon: LucideIcon;
}) {
  const pct = quota.unlimited ? 0 : Math.max(0, Math.min(100, quota.percent));
  return (
    <div className="rounded-lg border bg-card p-4">
      <div className="flex items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <Icon className="h-4 w-4 text-muted-foreground" aria-hidden />
          <span className="text-sm font-medium">{label}</span>
        </div>
        <span className="text-xs tabular-nums text-muted-foreground">
          {quota.unlimited
            ? t("quota.unlimited")
            : t("quota.percentUsed", { percent: formatPercent(quota.percent) })}
        </span>
      </div>
      <div className="mt-2 flex items-baseline gap-2">
        <span className="text-2xl font-semibold tracking-tight tabular-nums">
          {formatMB(quota.used)}
        </span>
        <span className="text-sm text-muted-foreground tabular-nums">
          / {quota.unlimited ? "∞" : formatMB(quota.limit)}
        </span>
      </div>
      <div className="mt-3 h-1.5 w-full overflow-hidden rounded-full bg-muted">
        <div
          className={`h-full rounded-full transition-[width] duration-300 ease-out ${barTone(pct, quota.unlimited)}`}
          style={{ width: quota.unlimited ? "8%" : `${pct}%` }}
          role="progressbar"
          aria-valuenow={pct}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-label={label}
        />
      </div>
    </div>
  );
}

function CompactQuotaRow({
  quota,
  label,
  icon: Icon,
}: {
  quota: QuotaUsage;
  label: string;
  icon: LucideIcon;
}) {
  const pct = quota.unlimited ? 0 : Math.max(0, Math.min(100, quota.percent));
  return (
    <div className="rounded-md border bg-card px-3 py-2.5">
      <div className="flex items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2">
          <Icon className="h-3.5 w-3.5 shrink-0 text-muted-foreground" aria-hidden />
          <span className="truncate text-sm">{label}</span>
        </div>
        <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
          {formatUsageShort(quota)}
        </span>
      </div>
      <div className="mt-2 h-1 w-full overflow-hidden rounded-full bg-muted">
        <div
          className={`h-full rounded-full transition-[width] duration-300 ease-out ${barTone(pct, quota.unlimited)}`}
          style={{ width: quota.unlimited ? "8%" : `${pct}%` }}
          role="progressbar"
          aria-valuenow={pct}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-label={label}
        />
      </div>
    </div>
  );
}

export function QuotaOverview({ data, className = "" }: { data: AccountUsageResponse | null; className?: string }) {
  const { t } = useTranslation();
  const kind = useAccountKind();
  const summary = data?.quota_summary;
  if (!summary) return null;

  // Disk + Bandwidth + Redis are the only quotas where MB-of-MB conveys
  // real load. The remaining seven are integer counts (domains, emails,
  // ...) that read better as a single-line "used / limit" with a thin
  // bar, so the headline tiles can keep operator attention on the
  // metrics that actually trend day-to-day.
  const compact: CompactQuotaItem[] = [
    { key: "domains", label: t("quota.domains"), icon: Globe },
    { key: "parked_domains", label: t("quota.parkedDomains"), icon: ParkingCircle },
    { key: "subdomains", label: t("quota.subdomains"), icon: Send },
    { key: "email_accounts", label: t("quota.emailAccounts"), icon: Mail },
    { key: "email_forwarders", label: t("quota.emailForwarders"), icon: Forward },
    { key: "databases", label: t("quota.databases"), icon: Database },
    { key: "database_users", label: t("quota.databaseUsers"), icon: Users },
  ];

  return (
    <Card className={className}>
      <CardHeader className="pb-3">
        <CardTitle className="text-base">{t("quota.overviewTitle")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <HeadlineQuota t={t} quota={summary.disk} label={t("quota.disk")} icon={HardDrive} />
          <HeadlineQuota t={t} quota={summary.bandwidth} label={t("quota.bandwidth")} icon={Network} />
          {kind === "hosting" && <HeadlineQuota t={t} quota={summary.redis} label={t("quota.redis")} icon={MemoryStick} />}
        </div>
        <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
          {compact.filter(item => kind === "hosting" || item.key === "domains").map((item) => (
            <CompactQuotaRow
              key={item.key}
              quota={summary[item.key]}
              label={item.label}
              icon={item.icon}
            />
          ))}
        </div>
      </CardContent>
    </Card>
  );
}
