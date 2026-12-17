import { hasSection, useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { usage as usageApi } from "../lib/api/account";
import { useNameservers } from "../hooks/useNameservers";
import { launchAppWindow } from "../lib/launch-app";
import type { AccountUsageResponse } from "../lib/api/account";
import { toast } from "sonner";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { Card, CardContent } from "@phpanel/ui/components/card";
import { AppWindow, ChevronRight, FolderOpen, Globe, Mail, Settings } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import { QuotaWarnings } from "../components/QuotaWarnings";
import { QuotaOverview } from "../components/QuotaOverview";
import { ResourceUsageCard } from "../components/ResourceUsageCard";
import { NameserversCard } from "../components/NameserversCard";

interface SimpleAction {
  labelKey: string;
  icon: LucideIcon;
  to?: string;
  onClick?: () => void | Promise<void>;
  primary?: boolean;
}

// useLoadedList wants a list; the usage answer is a single object.
const loadUsage = () => usageApi.get().then((r) => ({ data: r.data ? [r.data] : [] }));

export function SimpleDashboardPage() {
  const { t } = useTranslation();
  const kind = useAccountKind();
  const user = useAuthStore((s) => s.user);
  const usage = useLoadedList<AccountUsageResponse>(loadUsage, t("dashboard.loadError"));
  const usageData = usage.items[0] ?? null;
  const nameserversData = useNameservers();

  async function launchFileManager() {
    const result = await launchAppWindow("file-manager");
    if (result.ok) return;
    if (result.reason === "popup_blocked") toast.error(t("apps.popupBlocked"));
    else toast.error(result.reason === "no_url" ? t("apps.noUrl") : t("apps.launchFailed"));
  }

  // primary marks the single action we want to draw the eye on a fresh
  // account — "Add a website" is the first thing a tenant should do.
  // Every other action stays neutral so the accent budget is one place
  // in the viewport (per the ui-craft accent-budget rule).
  const actions: SimpleAction[] = [
    { labelKey: "simple.addWebsite", icon: Globe, to: "/domains/new", primary: true },
    ...(kind === "static" ? [{ labelKey: "nav.domains", icon: Globe, to: "/domains" }] : []),
    { labelKey: "simple.createEmail", icon: Mail, to: "/email" },
    { labelKey: "simple.manageFiles", icon: FolderOpen, onClick: launchFileManager },
    { labelKey: "simple.myApps", icon: AppWindow, to: "/apps" },
    { labelKey: "simple.accountSettings", icon: Settings, to: "/settings" },
  ];

  return (
    <div>
      <h2 className="text-2xl font-bold tracking-tight mb-1">
        {t("simple.welcome", { name: user?.display_name || user?.username })}
      </h2>
      <p className="text-muted-foreground mb-6">{t("simple.welcomeDesc")}</p>

      {usage.error && <ErrorBanner message={t("dashboard.loadError")} onRetry={usage.reload} />}
      {usage.loading && !usageData && <PageLoader label={t("common.loading")} />}
      <QuotaWarnings data={usageData} className="mb-6" />
      <QuotaOverview data={usageData} className="mb-6" />
      {kind === "hosting" && <ResourceUsageCard data={usageData} className="mb-8" />}
      <NameserversCard data={nameserversData} className="mb-8" />

      <h3 className="text-sm font-medium uppercase tracking-wider text-muted-foreground mb-3">
        {t("simple.actionsLabel")}
      </h3>
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
        {actions.filter(action => !action.to || hasSection(kind, action.to)).map((action) => {
          const Icon = action.icon;
          const card = (
            <Card
              key={action.labelKey}
              className={
                "group cursor-pointer border-border bg-card transition-all duration-200 ease-out " +
                "hover:-translate-y-px hover:border-primary/40 hover:shadow-md " +
                (action.primary ? "ring-1 ring-primary/30" : "") +
                (action.to ? "" : " focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring")
              }
              onClick={action.onClick}
              // A card without a link is the control itself; a div cannot sit inside a <button>.
              role={action.to ? undefined : "button"}
              tabIndex={action.to ? undefined : 0}
              onKeyDown={action.to ? undefined : (e) => {
                if (e.key !== "Enter" && e.key !== " ") return;
                e.preventDefault();
                void action.onClick?.();
              }}
            >
              <CardContent className="flex items-center justify-between gap-3 p-4">
                <div className="flex items-center gap-3">
                  <span
                    className={
                      "flex h-9 w-9 items-center justify-center rounded-md " +
                      (action.primary
                        ? "bg-primary text-primary-foreground"
                        : "bg-muted text-foreground/70 group-hover:bg-primary/10 group-hover:text-primary")
                    }
                  >
                    <Icon className="h-4 w-4" aria-hidden />
                  </span>
                  <span className="text-sm font-medium">{t(action.labelKey)}</span>
                </div>
                <ChevronRight className="h-4 w-4 text-muted-foreground/60 transition-transform duration-200 ease-out group-hover:translate-x-0.5 group-hover:text-foreground" aria-hidden />
              </CardContent>
            </Card>
          );

          if (action.to) {
            return (
              <Link key={action.labelKey} to={action.to} className="no-underline">
                {card}
              </Link>
            );
          }
          return card;
        })}
      </div>
    </div>
  );
}
