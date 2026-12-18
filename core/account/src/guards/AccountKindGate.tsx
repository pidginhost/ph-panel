import { useEffect, useState } from "react";
import { Link, Outlet, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { FileQuestion } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { AppShell } from "@phpanel/core-shared/components/layout/AppShell";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { AccountKindContext, hasSection, useAccountKind, type AccountKind } from "@phpanel/core-shared/lib/account-kind";
import { accountProfile } from "../lib/api/account";

export function AccountShell() {
  const user = useAuthStore(s => s.user);
  // A new login or impersonation must not inherit the previous user's menu.
  return user?.role === "account" ? <ProfileShell key={user.id} /> : <AppShell app="account" />;
}

function ProfileShell() {
  const { t } = useTranslation();
  const [kind, setKind] = useState<AccountKind>();
  const [held, setHeld] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (failed) return;
    let stale = false;
    let pending = false;
    let loaded = false;
    // Keep an open session current. Retain the last known state if a
    // background refresh fails, and never apply a previous login's response.
    const refresh = async () => {
      if (pending) return;
      pending = true;
      try {
        const { data } = await accountProfile();
        if (stale) return;
        if (data?.kind === "static" || data?.kind === "hosting") setKind(data.kind);
        else if (data?.id && data.kind === undefined) setKind("hosting");
        else {
          if (!loaded) setFailed(true);
          return;
        }
        loaded = true;
        setHeld(data.billing_hold === true);
      } catch {
        if (!stale && !loaded) setFailed(true);
      } finally {
        pending = false;
      }
    };
    void refresh();
    window.addEventListener("focus", refresh);
    const timer = window.setInterval(() => {
      if (!document.hidden) void refresh();
    }, 60000);
    return () => {
      stale = true;
      window.removeEventListener("focus", refresh);
      window.clearInterval(timer);
    };
  }, [failed]);

  if (failed) return <ErrorBanner message={t("profile.loadFailed")} onRetry={() => setFailed(false)} />;
  if (!kind) return <PageLoader />;
  const notice = held ? (
    <div role="status" className="shrink-0 border-b border-amber-300 bg-amber-50 px-4 py-2 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100">
      <strong>{t("accounts.holdNotice")}</strong>{" "}
      {t("accounts.holdGuidance")}
    </div>
  ) : null;
  return <AccountKindContext value={kind}><AppShell app="account" notice={notice} /></AccountKindContext>;
}

export function AccountKindGate() {
  const { t } = useTranslation();
  const { pathname } = useLocation();
  const kind = useAccountKind();
  if (hasSection(kind, pathname)) return <Outlet />;
  return (
    <EmptyState
      icon={FileQuestion}
      title={t("errors.not_available_on_static")}
      action={<Button asChild><Link to="/">{t("notFound.goHome")}</Link></Button>}
    />
  );
}
