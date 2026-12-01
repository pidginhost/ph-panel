import { useState } from "react";
import { useTranslation } from "react-i18next";
import { apps as appsApi } from "../../lib/api/account";
import { launchAppWindow } from "../../lib/launch-app";
import { toast } from "sonner";
import { Card } from "@phpanel/ui/components/card";
import { FolderOpen, Database, Globe, Mail } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";

const appIcons: Record<string, typeof FolderOpen> = {
  "file-manager": FolderOpen,
  "db-manager": Database,
  "dns-manager": Globe,
  "webmail": Mail,
};

export function AppsPage() {
  const { t, i18n } = useTranslation();
  const { items: appList, loading, error, reload } = useLoadedList(appsApi.list, t("errors.apps_list_failed"));
  const [launching, setLaunching] = useState<string | null>(null);

  async function launchApp(appName: string) {
    setLaunching(appName);
    try {
      const result = await launchAppWindow(appName);
      if (result.ok) return;
      switch (result.reason) {
        case "no_url":
          toast.error(t("apps.noUrl"));
          break;
        case "popup_blocked":
          toast.error(t("apps.popupBlocked"));
          break;
        default: {
          // A code with no translation is not shown.
          const err = result.error;
          toast.error(
            err instanceof Error && err.message && err.message !== apiErrorCode(err)
              ? err.message
              : t("apps.launchFailed"),
          );
        }
      }
    } finally {
      setLaunching(null);
    }
  }

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("apps.title")}</h2>
      {error ? (
        <ErrorBanner message={error} onRetry={reload} />
      ) : loading ? (
        <PageLoader label={t("common.loading")} />
      ) : appList.length === 0 ? (
        <EmptyState title={t("apps.noApps")} />
      ) : (
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-4">
          {appList.map((app) => {
            const Icon = appIcons[app.app] || FolderOpen;
            const nameKey = `apps.name.${app.app}`;
            return (
              <Card
                key={app.app}
                className={!app.enabled ? "py-0 opacity-50" : "py-0 hover:border-primary transition-colors"}
              >
                <button
                  type="button"
                  disabled={!app.enabled || launching !== null}
                  onClick={() => launchApp(app.app)}
                  className="flex w-full flex-col items-center gap-2 rounded-xl px-6 py-6 enabled:cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                >
                  <Icon className="h-10 w-10 text-primary" aria-hidden="true" />
                  {i18n.exists(nameKey) ? (
                    <span className="text-sm font-semibold leading-none">{t(nameKey)}</span>
                  ) : (
                    <span className="text-sm font-semibold leading-none capitalize">{app.app.replace(/-/g, " ")}</span>
                  )}
                  <StatusBadge
                    status={app.enabled ? "active" : "disabled"}
                    label={launching === app.app ? t("apps.launching") : app.enabled ? t("apps.enabled") : t("apps.disabled")}
                    className="mt-4"
                  />
                </button>
              </Card>
            );
          })}
        </div>
      )}
    </div>
  );
}
