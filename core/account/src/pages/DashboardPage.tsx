import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import i18n from "@phpanel/core-shared/i18n";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { cn } from "@phpanel/ui/lib/utils";
import { toast } from "sonner";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { onboarding as onboardingApi, usage as usageApi } from "../lib/api/account";
import type { AccountUsageResponse, OnboardingResponse } from "../lib/api/account";
import { useNameservers } from "../hooks/useNameservers";
import { NameserversCard } from "../components/NameserversCard";
import { QuotaWarnings } from "../components/QuotaWarnings";
import { QuotaOverview } from "../components/QuotaOverview";
import { ResourceUsageCard } from "../components/ResourceUsageCard";
import {
  HardDrive,
  Globe,
  Mail,
  FolderOpen,
  Database,
  AppWindow,
  ChevronDown,
  Compass,
  PlusCircle,
  Forward,
  CheckCircle2,
  Users,
  UserPlus,
  CreditCard,
  ArrowRightLeft,
  ScrollText,
  Palette,
} from "lucide-react";
import { SimpleDashboardPage } from "./SimpleDashboardPage";

// useLoadedList wants a list; the usage answer is a single object.
const loadUsage = () => usageApi.get().then((r) => ({ data: r.data ? [r.data] : [] }));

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
        onClick={() => setOpen(!open)}
        aria-expanded={open}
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
      {open && (
        <div className="px-4 py-4 grid grid-cols-2 sm:grid-cols-3 gap-3">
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

function InfoPanel({ data }: { data: AccountUsageResponse | null }) {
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
            <span className="font-medium">{user && t(`topbar.role.${user.role}`)}</span>
          </div>
        </CardContent>
      </Card>

      {data && (
        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-sm">{t("dashboard.stats.title")}</CardTitle>
          </CardHeader>
          <CardContent className="text-xs space-y-2">
            <StatRow label={t("dashboard.domains")} value={data.domain_count} />
            <StatRow label={t("dashboard.subdomains")} value={data.subdomain_count} />
            <StatRow label={t("dashboard.emailAccounts")} value={data.email_count} />
            <StatRow label={t("dashboard.forwarders")} value={data.forwarder_count} />
            <StatRow label={t("quota.databases")} value={data.database_count} />
          </CardContent>
        </Card>
      )}
    </aside>
  );
}

function StatRow({ label, value }: { label: string; value: unknown }) {
  return (
    <div className="flex justify-between">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-medium">{String(value ?? 0)}</span>
    </div>
  );
}

function AccountDashboard() {
  const { t } = useTranslation();
  const [onboarding, setOnboarding] = useState<OnboardingResponse | null>(null);
  const [onboardingBusy, setOnboardingBusy] = useState(false);
  const [onboardingFailed, setOnboardingFailed] = useState(false);
  const usage = useLoadedList<AccountUsageResponse>(loadUsage, t("dashboard.loadError"));
  const usageData = usage.items[0] ?? null;
  const nameserversData = useNameservers();

  function fetchOnboarding() {
    setOnboardingFailed(false);
    onboardingApi.get().then((r) => setOnboarding(r.data || null)).catch(() => setOnboardingFailed(true));
  }

  useEffect(() => {
    fetchOnboarding();
  }, []);

  async function updateOnboarding(action: "skip" | "resume" | "complete") {
    setOnboardingBusy(true);
    try {
      const res = await onboardingApi[action]();
      setOnboarding(res.data || null);
    } catch {
      toast.error(t("dashboard.setup.updateFailed"));
    } finally {
      setOnboardingBusy(false);
    }
  }

  // A step this build has no name for keeps the server's label.
  const stepLabel = (step: OnboardingResponse["steps"][number]) =>
    i18n.exists(`dashboard.setup.step.${step.key}`) ? t(`dashboard.setup.step.${step.key}`) : step.label;

  return (
    <div className="flex gap-6">
      <div className="flex-1 min-w-0 space-y-4">
        <h2 className="text-2xl font-bold">{t("dashboard.accountOverview")}</h2>

        {usage.error && <ErrorBanner message={t("dashboard.loadError")} onRetry={usage.reload} />}
        {usage.loading && !usageData && <PageLoader label={t("common.loading")} />}
        <QuotaWarnings data={usageData} />
        <QuotaOverview data={usageData} />
        <ResourceUsageCard data={usageData} />

        {onboardingFailed && <ErrorBanner message={t("dashboard.setup.loadFailed")} onRetry={fetchOnboarding} />}
        {onboarding && !onboarding.completed && !onboarding.skipped && (
          <div className="border rounded-lg p-4">
            <div className="flex items-center justify-between gap-3 mb-3">
              <div className="text-sm font-semibold">{t("dashboard.setup.title")}</div>
              <div className="flex items-center gap-3">
                <button className="text-xs text-primary hover:underline" disabled={onboardingBusy} onClick={() => void updateOnboarding("complete")}>{t("dashboard.setup.complete")}</button>
                <button className="text-xs text-muted-foreground hover:text-foreground" disabled={onboardingBusy} onClick={() => void updateOnboarding("skip")}>{t("dashboard.setup.hide")}</button>
              </div>
            </div>
            <div className="grid sm:grid-cols-2 lg:grid-cols-3 gap-2">
              {onboarding.steps.map((step) => (
                <Link key={step.key} to={step.href} className="flex items-center gap-2 rounded-md border px-3 py-2 text-sm no-underline hover:bg-accent/50">
                  <CheckCircle2 className={cn("h-4 w-4", step.complete ? "text-green-600" : "text-muted-foreground")} />
                  <span className={step.complete ? "text-muted-foreground line-through" : ""}>{stepLabel(step)}</span>
                </Link>
              ))}
            </div>
          </div>
        )}

        {onboarding?.skipped && !onboarding.completed && (
          <div className="border rounded-lg p-3 flex items-center justify-between gap-3 text-sm">
            <span className="text-muted-foreground">{t("dashboard.setup.hidden")}</span>
            <div className="flex items-center gap-3">
              <button className="text-primary hover:underline" disabled={onboardingBusy} onClick={() => void updateOnboarding("resume")}>{t("dashboard.setup.show")}</button>
              <button className="text-muted-foreground hover:text-foreground" disabled={onboardingBusy} onClick={() => void updateOnboarding("complete")}>{t("dashboard.setup.complete")}</button>
            </div>
          </div>
        )}

        <DashboardSection title={t("dashboard.section.domains")} icon={Globe}>
          <FeatureTile icon={Globe} label={t("dashboard.tile.domains")} to="/domains" />
          <FeatureTile icon={PlusCircle} label={t("dashboard.tile.addDomain")} to="/domains/new" />
          <FeatureTile icon={Compass} label={t("dashboard.tile.dnsManager")} to="/apps" />
        </DashboardSection>

        <DashboardSection title={t("dashboard.section.email")} icon={Mail}>
          <FeatureTile icon={Mail} label={t("dashboard.tile.emailAccounts")} to="/email" />
          <FeatureTile icon={Forward} label={t("dashboard.tile.forwarders")} to="/email?tab=forwarders" />
        </DashboardSection>

        <DashboardSection title={t("dashboard.section.filesDb")} icon={FolderOpen}>
          <FeatureTile icon={FolderOpen} label={t("dashboard.tile.fileManager")} to="/apps" />
          <FeatureTile icon={Database} label={t("dashboard.tile.dbManager")} to="/apps" />
          <FeatureTile icon={HardDrive} label={t("dashboard.tile.databases")} to="/databases" />
        </DashboardSection>

        <DashboardSection title={t("dashboard.section.apps")} icon={AppWindow}>
          <FeatureTile icon={AppWindow} label={t("dashboard.tile.manageApps")} to="/apps" />
        </DashboardSection>

        <NameserversCard data={nameserversData} />
      </div>

      <InfoPanel data={usageData} />
    </div>
  );
}

// Resellers manage accounts; the account pages and their API refuse them.
function ResellerDashboard() {
  const { t } = useTranslation();
  return (
    <div className="space-y-4">
      <h2 className="text-2xl font-bold">{t("nav.dashboard")}</h2>

      <DashboardSection title={t("accounts.title")} icon={Users}>
        <FeatureTile icon={Users} label={t("dashboard.tile.allAccounts")} to="/accounts" />
        <FeatureTile icon={UserPlus} label={t("accounts.newAccount")} to="/accounts/new" />
        <FeatureTile icon={CreditCard} label={t("dashboard.tile.plans")} to="/plans" />
        <FeatureTile icon={ArrowRightLeft} label={t("nav.cpanelMigrations")} to="/cpanel-migrations" />
      </DashboardSection>

      <DashboardSection title={t("dashboard.section.admin")} icon={ScrollText}>
        <FeatureTile icon={Globe} label={t("nav.domains")} to="/reseller-domains" />
        <FeatureTile icon={Mail} label={t("nav.email")} to="/reseller-emails" />
        <FeatureTile icon={ScrollText} label={t("dashboard.tile.auditLog")} to="/audit-log" />
        <FeatureTile icon={Palette} label={t("nav.whitelabel")} to="/whitelabel" />
      </DashboardSection>
    </div>
  );
}

export function DashboardPage() {
  const user = useAuthStore((s) => s.user);
  const kind = useAccountKind();
  const uiMode = usePreferencesStore((s) => s.uiMode);
  const loaded = usePreferencesStore((s) => s.loaded);
  const waitingForMode = !!user && user.role !== "reseller" && !loaded;

  // A tab that got its session from another tab never loaded preferences.
  useEffect(() => {
    if (waitingForMode) void usePreferencesStore.getState().load();
  }, [waitingForMode]);

  if (!user) return null;
  if (user.role === "reseller") return <ResellerDashboard />;
  // Drawing before the saved mode is known flashes the wrong dashboard.
  if (waitingForMode) return <PageLoader />;

  if (kind === "static" || uiMode === "simple") return <SimpleDashboardPage />;
  return <AccountDashboard />;
}
