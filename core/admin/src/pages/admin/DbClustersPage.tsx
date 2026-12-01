import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { dbClusters } from "../../lib/api/admin";
import type { DbCluster, DbClusterMember } from "../../lib/api/admin";
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from "@phpanel/ui/components/card";
import { Badge } from "@phpanel/ui/components/badge";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { formatBytes, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import { Crown, Database } from "lucide-react";

// 15 s matches a sensible reconciler cadence -- fast enough to show a
// failover within a poll or two without hammering the admin API.
const POLL_INTERVAL_MS = 15_000;

// A member whose last successful poll is older than this is rendered as
// "stale": the reconciler could not reach it recently, so its cached
// role/lag may be out of date.
const STALE_AFTER_MS = 60_000;

interface ClusterView {
  cluster: DbCluster;
  members: DbClusterMember[];
}

function parseTimestampMs(iso: string | null | undefined): number | null {
  if (!iso) return null;
  const ms = new Date(iso).getTime();
  return Number.isFinite(ms) ? ms : null;
}

function isStale(ms: number, nowMs: number): boolean {
  return nowMs - ms > STALE_AFTER_MS;
}

export function DbClustersPage() {
  const { t } = useTranslation();
  const [views, setViews] = useState<ClusterView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [nowMs, setNowMs] = useState(Date.now());
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let alive = true;
    let inFlight = false;
    const load = async () => {
      if (inFlight) return;
      inFlight = true;
      try {
        const res = await dbClusters.list();
        const list = res.data ?? [];
        // Fetch each cluster's members (with cached health) in parallel.
        const detailed = await Promise.all(
          list.map(async (c) => {
            const d = await dbClusters.get(c.id);
            return { cluster: d.data?.cluster ?? c, members: d.data?.members ?? [] };
          }),
        );
        if (!alive) return;
        setViews(detailed);
        setError(null);
      } catch (e) {
        if (!alive) return;
        setError(e instanceof Error ? e.message : "");
      } finally {
        inFlight = false;
        if (alive) {
          setLoading(false);
          setNowMs(Date.now());
        }
      }
    };
    void load();
    const interval = setInterval(() => void load(), POLL_INTERVAL_MS);
    return () => {
      alive = false;
      clearInterval(interval);
    };
  }, [attempt]);

  if (loading) {
    return <PageLoader label={t("common.loading")} />;
  }

  const syncModeLabels: Record<string, string> = {
    off: t("dbcluster.syncMode.off"),
    on: t("dbcluster.syncMode.on"),
    strict: t("dbcluster.syncMode.strict"),
  };

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("dbcluster.title")}</h2>
        <div className="text-xs text-muted-foreground">{t("dbcluster.autoRefresh")}</div>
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

      {error !== null && views.length === 0 ? null : views.length === 0 ? (
        <div className="rounded border p-8 text-center text-muted-foreground">
          {t("dbcluster.empty")}
        </div>
      ) : (
        <div className="space-y-4">
          {views.map(({ cluster, members }) => (
            <Card key={cluster.id}>
              <CardHeader>
                <CardTitle className="flex items-center justify-between gap-2">
                  <span className="flex min-w-0 items-center gap-2" title={cluster.name}>
                    <Database className="h-4 w-4 shrink-0" />
                    <span className="truncate">{cluster.name}</span>
                  </span>
                  <StatusBadge status={cluster.status} className="shrink-0" />
                </CardTitle>
                <div className="break-all text-xs text-muted-foreground font-mono">
                  {cluster.engine} · {t("dbcluster.endpoint")}:{" "}
                  {cluster.endpoint_host}:{cluster.write_port} · {syncModeLabels[cluster.sync_mode] ?? cluster.sync_mode}
                </div>
              </CardHeader>
              <CardContent>
                <div className="text-xs font-medium text-muted-foreground mb-2">
                  {t("dbcluster.members")}
                </div>
                {members.length === 0 ? (
                  <div className="text-sm text-muted-foreground">{t("dbcluster.noMembers")}</div>
                ) : (
                  <div className="overflow-x-auto">
                    <table className="min-w-[720px] w-full text-sm">
                      <thead>
                        <tr className="text-left text-xs text-muted-foreground border-b">
                          <th className="py-1 pr-3 font-medium">{t("dbcluster.patroniName")}</th>
                          <th className="py-1 pr-3 font-medium">{t("dbcluster.role")}</th>
                          <th className="py-1 pr-3 font-medium">{t("dbcluster.state")}</th>
                          <th className="py-1 pr-3 font-medium">{t("dbcluster.lag")}</th>
                          <th className="py-1 pr-3 font-medium">{t("dbcluster.lastSeen")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {members.map((m) => {
                          const lastSeenMs = parseTimestampMs(m.last_seen_at);
                          const stale = lastSeenMs === null ? false : isStale(lastSeenMs, nowMs);
                          return (
                            <tr key={m.node_id} className="border-b last:border-0">
                              <td className="py-1.5 pr-3 font-mono">{m.patroni_name}</td>
                              <td className="py-1.5 pr-3">
                                {m.role === "leader" ? (
                                  <Badge variant="default" className="gap-1">
                                    <Crown className="h-3 w-3" /> {t("dbcluster.roleLeader")}
                                  </Badge>
                                ) : (
                                  <Badge variant="secondary">{t("dbcluster.roleReplica")}</Badge>
                                )}
                              </td>
                              <td className="py-1.5 pr-3 font-mono">
                                {m.state ?? <span className="italic text-muted-foreground">{t("dbcluster.unknown")}</span>}
                              </td>
                              <td className="py-1.5 pr-3 font-mono">
                                {m.lag_bytes == null ? (
                                  <span className="italic text-muted-foreground">{t("dbcluster.unknown")}</span>
                                ) : (
                                  formatBytes(m.lag_bytes)
                                )}
                              </td>
                              <td className="py-1.5 pr-3">
                                {!m.last_seen_at ? (
                                  <span className="italic text-muted-foreground">{t("dbcluster.never")}</span>
                                ) : lastSeenMs === null ? (
                                  <span className="italic text-muted-foreground">{t("dbcluster.unknown")}</span>
                                ) : (
                                  <span className={stale ? "text-amber-600 dark:text-amber-400" : "text-muted-foreground"}>
                                    {formatRelativeTime(lastSeenMs, nowMs)}
                                    {stale ? ` · ${t("dbcluster.stale")}` : ""}
                                  </span>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </CardContent>
            </Card>
          ))}
        </div>
      )}
    </div>
  );
}
