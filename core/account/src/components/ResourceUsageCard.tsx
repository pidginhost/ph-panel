import { useTranslation } from "react-i18next";
import type { AccountUsageResponse } from "../lib/api/account";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Cpu, MemoryStick, Activity } from "lucide-react";
import { formatMB, formatPercent } from "@phpanel/core-shared/lib/format";

// ResourceUsageCard surfaces the live per-tenant runtime figures the
// agent reports (CPU %, concurrent processes, memory). These are
// sampled every ~5 minutes; a freshly provisioned tenant with no
// running workload reads zero. Distinct from QuotaOverview, which
// covers disk/bandwidth/count quotas.
export function ResourceUsageCard({
  data,
  className = "",
}: {
  data: AccountUsageResponse | null;
  className?: string;
}) {
  const { t } = useTranslation();
  const account = data?.account;
  if (!account) return null;

  const cpuPct = account.cpu_pct_5min ?? 0;
  const procs = account.concurrent_procs ?? 0;
  const memUsed = account.memory_used_mb ?? 0;
  const memLimit = account.memory_limit_mb ?? 0;
  const memPct = memLimit > 0 ? Math.min(100, Math.round((memUsed / memLimit) * 100)) : null;

  return (
    <Card className={className}>
      <CardHeader className="pb-3">
        <CardTitle className="text-base">
          {t("resources.title")}
        </CardTitle>
      </CardHeader>
      <CardContent>
        <div className="grid gap-3 sm:grid-cols-3">
          <Stat
            icon={Cpu}
            label={t("resources.cpu")}
            value={formatPercent(cpuPct)}
            hint={t("resources.cpuHint")}
          />
          <Stat
            icon={Activity}
            label={t("resources.processes")}
            value={String(procs)}
          />
          <Stat
            icon={MemoryStick}
            label={t("resources.memory")}
            value={memLimit > 0 ? `${formatMB(memUsed)} / ${formatMB(memLimit)}` : formatMB(memUsed)}
            hint={memPct !== null ? formatPercent(memPct) : t("resources.memoryNoLimit")}
          />
        </div>
      </CardContent>
    </Card>
  );
}

function Stat({
  icon: Icon,
  label,
  value,
  hint,
}: {
  icon: typeof Cpu;
  label: string;
  value: string;
  hint?: string;
}) {
  return (
    <div className="rounded-md border border-border p-3">
      <div className="flex items-center gap-2 text-xs text-muted-foreground">
        <Icon className="h-3.5 w-3.5" aria-hidden />
        <span>{label}</span>
      </div>
      <div className="mt-1 text-lg font-semibold tabular-nums">{value}</div>
      {hint && <div className="text-xs text-muted-foreground">{hint}</div>}
    </div>
  );
}
