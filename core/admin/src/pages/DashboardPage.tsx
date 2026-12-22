import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
// Admin dashboard — owner only
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { cn } from "@phpanel/ui/lib/utils";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatMB } from "@phpanel/core-shared/lib/format";
import { alerts, dns, stats, type AlertsListResponse } from "../lib/api/admin";
import {
  Server,
  Users,
  HardDrive,
  Activity,
  Globe,
  ChevronDown,
  CreditCard,
  ScrollText,
  Network,
} from "lucide-react";

function DashboardSection({
  title,
  icon: Icon,
  defaultOpen = true,
  children,
}: {
  title: string;
  icon: typeof Globe;
  defaultOpen?: boolean;
  children: React.ReactNode;
}) {
  const [open, setOpen] = useState(defaultOpen);
  return (
    <div className="border rounded-lg overflow-hidden">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="w-full flex items-center gap-2 px-4 py-3 text-sm font-semibold bg-muted/30 hover:bg-muted/50 transition-colors"
      >
        <Icon className="h-4 w-4 text-primary" />
        {title}
        <ChevronDown
          className={cn(
            "h-4 w-4 ml-auto transition-transform",
            open && "rotate-180",
          )}
        />
      </button>
      {/* Empty tracks collapse when every tile fits on one row. Once tiles
          wrap, the established tracks keep each row's tile widths equal. */}
      {open && (
        <div className="px-4 py-4 grid gap-3 [grid-template-columns:repeat(auto-fit,minmax(9rem,1fr))]">
          {children}
        </div>
      )}
    </div>
  );
}

function FeatureTile({
  icon: Icon,
  label,
  to,
}: {
  icon: typeof Globe;
  label: string;
  to: string;
}) {
  return (
    <Link to={to} className="no-underline">
      <div className="flex flex-col items-center gap-2 p-4 rounded-md border bg-card hover:bg-accent/50 transition-colors cursor-pointer">
        <Icon className="h-6 w-6 text-primary" />
        <span className="text-xs font-medium text-center text-foreground">
          {label}
        </span>
      </div>
    </Link>
  );
}

function InfoPanel() {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.user);

  return (
    <aside className="hidden xl:block w-72 shrink-0 space-y-4">
      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("dashboard.info.title")}</CardTitle>
        </CardHeader>
        <CardContent className="text-xs space-y-2">
          <div className="flex justify-between">
            <span className="text-muted-foreground">{t("dashboard.info.currentUser")}</span>
            <span className="font-medium">{user?.display_name || user?.username}</span>
          </div>
          <div className="flex justify-between">
            <span className="text-muted-foreground">{t("dashboard.info.role")}</span>
            <span className="font-medium">{user ? t(`topbar.role.${user.role}`) : ""}</span>
          </div>
        </CardContent>
      </Card>
    </aside>
  );
}

// NameserversUnsetBanner says that no DNS zone is made until the fleet
// nameservers are set. A failed read shows nothing.
function NameserversUnsetBanner() {
  const { t } = useTranslation();
  const [unset, setUnset] = useState(false);

  useEffect(() => {
    let active = true;
    dns
      .nameservers()
      .then((r) => {
        if (active) setUnset((r.data?.revision ?? 0) === 0);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, []);

  if (!unset) return null;
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-200"
    >
      <span>{t("dashboard.nsUnset")}</span>
      <Link to="/settings?tab=fleet" className="font-medium underline">
        {t("dashboard.nsUnsetLink")}
      </Link>
    </div>
  );
}

function StorageBanner() {
  const { t } = useTranslation();
  const [data, setData] = useState<AlertsListResponse>();
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const response = await alerts.list({ rule: "static_storage_capacity", state: "firing", limit: 1 });
        if (active && response.data) {
          setData(response.data);
          setFailed(false);
        }
      } catch {
        if (active) setFailed(true);
      } finally {
        if (active) timer = setTimeout(refresh, 60_000);
      }
    }
    void refresh();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, []);

  const alert = data?.alerts[0];
  if (!alert && !failed) return null;
  const meta = alert?.metadata;
  const node = typeof meta?.node_name === "string" ? meta.node_name : "";
  const volume = meta?.volume as { roles?: string[] } | undefined;
  const roles = Array.isArray(volume?.roles) ? volume.roles.join(", ") : "";
  const level = meta?.threshold;
  const action = meta?.unavailable ? t("dashboard.storage.unavailable")
    : meta?.telemetry_missing ? t("dashboard.storage.telemetry")
    : level === 95 ? t("dashboard.storage.paused")
    : level === 90 ? t("dashboard.storage.critical")
    : level === 80 ? t("dashboard.storage.expand")
    : level === 70 ? t("dashboard.storage.plan") : "";
  const usage = typeof meta?.space_percent === "number" && typeof meta.inode_percent === "number"
    ? t("dashboard.storage.usage", { space: meta.space_percent, inodes: meta.inode_percent }) : "";

  return (
    <div role="alert" className={cn(
      "flex flex-wrap items-center justify-between gap-3 rounded-md border p-3 text-sm",
      alert?.severity === "error"
        ? "border-destructive/50 bg-destructive/10 text-foreground"
        : "border-amber-300 bg-amber-50 text-amber-900 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-200",
    )}>
      <div className="min-w-0 break-words">
        <p className="font-semibold">{t("alerts.rule.static_storage_capacity")}</p>
        {alert && (node && action ? (
          <>
            <p>{node}{roles && ` (${roles})`} {usage}</p>
            <p>{action}</p>
          </>
        ) : <p>{alert.message}</p>)}
        {failed && <p>{t("dashboard.storage.failed")}</p>}
      </div>
      <Link to="/fleet/alerts?rule=static_storage_capacity" className="font-medium underline">
        {t("dashboard.storage.details")}{data && data.total > 1 ? ` (${data.total})` : ""}
      </Link>
    </div>
  );
}

function OwnerDashboard() {
  const isOwner = useAuthStore((s) => s.user?.role === "owner");
  const { t } = useTranslation();
  const [data, setData] = useState<Record<string, number> | null>(null);
  const [failed, setFailed] = useState(false);
  const [loadAttempt, setLoadAttempt] = useState(0);

  useEffect(() => {
    let active = true;
    setFailed(false);
    stats
      .get()
      .then((r) => {
        if (active) setData(r.data as Record<string, number>);
      })
      .catch(() => {
        if (active) setFailed(true);
      });
    return () => {
      active = false;
    };
  }, [loadAttempt]);

  if (failed) return <ErrorBanner message={t("dashboard.loadError")} onRetry={() => setLoadAttempt((n) => n + 1)} />;
  if (!data) return <PageLoader />;

  const statCards = [
    { label: t("dashboard.accounts"), value: data.total_accounts, icon: Server },
    { label: t("dashboard.resellers"), value: data.total_resellers, icon: Users },
    { label: t("dashboard.diskUsedMb"), value: formatMB(data.total_disk_used_mb), icon: HardDrive },
    { label: t("dashboard.bandwidthMb"), value: formatMB(data.total_bandwidth_used_mb), icon: Activity },
  ];

  return (
    <div className="flex gap-6">
      <div className="flex-1 min-w-0 space-y-4">
        <h2 className="text-2xl font-bold">{t("dashboard.serverOverview")}</h2>
        {isOwner && <StorageBanner />}
        <NameserversUnsetBanner />

        <div className="grid grid-cols-2 lg:grid-cols-4 gap-4">
          {statCards.map((card) => (
            <Card key={card.label}>
              <CardHeader className="flex flex-row items-center justify-between pb-2">
                <CardTitle className="text-sm font-medium text-muted-foreground">
                  {card.label}
                </CardTitle>
                <card.icon className="h-4 w-4 text-muted-foreground" />
              </CardHeader>
              <CardContent>
                <div className="text-2xl font-bold">{card.value}</div>
              </CardContent>
            </Card>
          ))}
        </div>

        <DashboardSection title={t("dashboard.section.admin")} icon={Server}>
          <FeatureTile icon={CreditCard} label={t("dashboard.tile.plans")} to="/plans" />
          <FeatureTile icon={Users} label={t("dashboard.tile.resellers")} to="/resellers" />
          <FeatureTile icon={Server} label={t("dashboard.tile.allAccounts")} to="/accounts" />
          <FeatureTile icon={Network} label={t("dashboard.tile.nodes")} to="/nodes" />
          <FeatureTile icon={ScrollText} label={t("dashboard.tile.auditLog")} to="/audit-log" />
        </DashboardSection>
      </div>

      <InfoPanel />
    </div>
  );
}

export function DashboardPage() {
  return <OwnerDashboard />;
}
