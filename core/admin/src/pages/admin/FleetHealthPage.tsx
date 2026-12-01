import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { fleet } from "../../lib/api/admin";
import type { FleetHealthEntry } from "../../lib/api/admin";
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from "@phpanel/ui/components/card";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { Progress } from "@phpanel/ui/components/progress";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { NO_VALUE, formatBytes, formatDateTime, formatPercent, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import { AlertTriangle, CheckCircle2, Cpu, HardDrive, MemoryStick, ShieldOff, Users } from "lucide-react";

// Matches the agent's default heartbeat interval + panel's
// HeartbeatStaleAfter. A 10 s poll shows state changes (going offline,
// coming back) within roughly one heartbeat cycle without battering
// the API. Backend computes `is_fresh` so we do not need to be clever
// about clock skew here.
const POLL_INTERVAL_MS = 10_000;

// Load-level thresholds for the green/amber/red indicator. Values are
// conservative defaults: a dashboard operator can refine these per
// deployment later, but greying out a host with 50% CPU as "warning"
// would cry wolf too early.
const WARNING_PCT = 70;
const CRITICAL_PCT = 90;

function formatUptime(seconds: number, t: TFunction): string {
  if (seconds < 60) return t("fleet.uptimeSeconds", { seconds });
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  if (days > 0) return t("fleet.uptimeDays", { days, hours });
  if (hours > 0) return t("fleet.uptimeHours", { hours, minutes });
  return t("fleet.uptimeMinutes", { minutes });
}

// Worst-case severity across the three load dimensions decides the
// card badge colour. "unknown" is a fourth state — nodes that heartbeat
// but don't report load (dev builds on unsupported OSes) render with
// a neutral badge rather than a fake green check.
type Severity = "ok" | "warn" | "crit" | "unknown" | "offline" | "never";

function severityFor(entry: FleetHealthEntry): Severity {
  if (entry.revoked) return "crit";
  // No heartbeat yet is a node still being set up, not an outage.
  if (!entry.received_at) return "never";
  if (!entry.is_fresh) return "offline";
  const pcts = [entry.cpu_pct, entry.mem_pct, entry.disk_pct];
  if (pcts.every((p) => p === undefined)) return "unknown";
  const defined = pcts.filter((p): p is number => p !== undefined);
  if (defined.some((p) => p >= CRITICAL_PCT)) return "crit";
  if (defined.some((p) => p >= WARNING_PCT)) return "warn";
  return "ok";
}

function SeverityBadge({ severity, entry, t }: { severity: Severity; entry: FleetHealthEntry; t: (k: string) => string }) {
  if (severity === "crit" && entry.revoked) {
    return <StatusBadge status="error" label={t("fleet.statusRevoked")} icon={ShieldOff} />;
  }
  if (severity === "offline") {
    return <StatusBadge status="error" label={t("fleet.statusOffline")} icon={AlertTriangle} />;
  }
  if (severity === "crit") {
    return <StatusBadge status="error" label={t("fleet.statusCritical")} icon={AlertTriangle} />;
  }
  if (severity === "warn") {
    return <StatusBadge status="warning" label={t("fleet.statusWarning")} icon={AlertTriangle} />;
  }
  if (severity === "never") {
    return <StatusBadge status="provisioning" label={t("fleet.statusNeverConnected")} />;
  }
  if (severity === "unknown") {
    return <StatusBadge status="unknown" label={t("fleet.statusUnknown")} />;
  }
  return <StatusBadge status="healthy" label={t("fleet.statusOK")} icon={CheckCircle2} />;
}

function LoadBar({ label, icon: Icon, pct, total }: {
  label: string;
  icon: typeof Cpu;
  pct: number | undefined;
  total?: string;
}) {
  if (pct === undefined) {
    return (
      <div className="flex items-center gap-2 text-xs text-muted-foreground">
        <Icon className="h-3.5 w-3.5" />
        <span className="w-12">{label}</span>
        <span className="italic">{NO_VALUE}</span>
      </div>
    );
  }
  const barColour =
    pct >= CRITICAL_PCT
      ? "[&>[data-slot=progress-indicator]]:bg-destructive"
      : pct >= WARNING_PCT
        ? "[&>[data-slot=progress-indicator]]:bg-amber-500"
        : "";
  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2 text-xs">
        <Icon className="h-3.5 w-3.5 text-muted-foreground" />
        <span className="text-muted-foreground w-12">{label}</span>
        <span className="font-mono tabular-nums">{formatPercent(pct)}</span>
        {total && <span className="text-muted-foreground ml-auto">{total}</span>}
      </div>
      <Progress value={Math.max(0, Math.min(100, pct))} className={`h-1.5 ${barColour}`} />
    </div>
  );
}

export function FleetHealthPage() {
  const { t } = useTranslation();
  const [rows, setRows] = useState<FleetHealthEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  // Time of the last load that succeeded; a failed poll must not move it.
  const [refreshedAt, setRefreshedAt] = useState<number | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let latest = 0;
    const load = async () => {
      const request = ++latest;
      try {
        const res = await fleet.health();
        if (request !== latest) return;
        setRows(res.data ?? []);
        setError(null);
        setRefreshedAt(Date.now());
      } catch (e) {
        if (request !== latest) return;
        setError(e instanceof Error ? e.message : "");
      } finally {
        if (request === latest) setLoading(false);
      }
    };
    void load();
    const interval = setInterval(() => void load(), POLL_INTERVAL_MS);
    return () => {
      latest++;
      clearInterval(interval);
    };
  }, [attempt]);

  if (loading) {
    return <PageLoader label={t("common.loading")} />;
  }

  // Sort: offline first (visibility), then warnings, then OK. Within a
  // group keep stable order by name so cards do not shuffle on every
  // poll when severities tie.
  const sevRank: Record<Severity, number> = { crit: 0, offline: 1, warn: 2, never: 3, unknown: 4, ok: 5 };
  const sorted = [...rows].sort((a, b) => {
    const sa = severityFor(a);
    const sb = severityFor(b);
    if (sa !== sb) return sevRank[sa] - sevRank[sb];
    return a.name.localeCompare(b.name);
  });

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("fleet.title")}</h2>
        <div className="text-xs text-muted-foreground">
          {t("fleet.autoRefresh")}
          {refreshedAt !== null && ` · ${t("fleet.lastRefreshed", { t: formatDateTime(refreshedAt, true) })}`}
        </div>
      </div>

      {error !== null && (
        <ErrorBanner
          message={error || t("common.loadFailed")}
          onRetry={() => {
            setLoading(true);
            setAttempt((n) => n + 1);
          }}
        />
      )}

      {error !== null && sorted.length === 0 ? null : sorted.length === 0 ? (
        <div className="rounded border p-8 text-center text-muted-foreground">
          {t("fleet.empty")}
        </div>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
          {sorted.map((node) => {
            const severity = severityFor(node);
            return (
              <Card key={node.node_id}>
                <CardHeader>
                  <CardTitle className="flex items-center justify-between gap-2">
                    <span className="truncate" title={node.name}>{node.name}</span>
                    <SeverityBadge severity={severity} entry={node} t={t} />
                  </CardTitle>
                  <div className="text-xs text-muted-foreground font-mono truncate">
                    {node.hostname} · {node.ip_address}
                  </div>
                </CardHeader>
                <CardContent className="space-y-3">
                  <div className="grid grid-cols-2 gap-2 text-xs">
                    <div>
                      <span className="text-muted-foreground">{t("fleet.lastHeartbeat")}</span>
                      <div className="font-mono">{formatRelativeTime(node.received_at)}</div>
                    </div>
                    <div>
                      <span className="text-muted-foreground">{t("fleet.uptime")}</span>
                      <div className="font-mono">
                        {node.received_at ? formatUptime(node.uptime_seconds, t) : NO_VALUE}
                      </div>
                    </div>
                    <div>
                      <span className="text-muted-foreground">{t("fleet.agentVersion")}</span>
                      <div className="font-mono truncate">{node.agent_version || NO_VALUE}</div>
                    </div>
                    <div>
                      <span className="text-muted-foreground flex items-center gap-1">
                        <Users className="h-3 w-3" /> {t("fleet.tenants")}
                      </span>
                      <div className="font-mono">
                        {node.received_at ? node.tenant_count : NO_VALUE}
                      </div>
                    </div>
                  </div>

                  <div className="space-y-2 pt-2 border-t">
                    <LoadBar label={t("fleet.cpu")} icon={Cpu} pct={node.cpu_pct} total={node.cpu_count ? t("fleet.coreCount", { count: node.cpu_count }) : undefined} />
                    <LoadBar label={t("fleet.mem")} icon={MemoryStick} pct={node.mem_pct} total={node.mem_total_bytes ? formatBytes(node.mem_total_bytes) : undefined} />
                    <LoadBar label={t("fleet.disk")} icon={HardDrive} pct={node.disk_pct} total={node.disk_total_bytes ? formatBytes(node.disk_total_bytes) : undefined} />
                  </div>
                </CardContent>
              </Card>
            );
          })}
        </div>
      )}
    </div>
  );
}
