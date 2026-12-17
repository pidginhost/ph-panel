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
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (failed) return;
    let stale = false;
    accountProfile().then(({ data }) => {
      if (stale) return;
      if (data?.kind === "static" || data?.kind === "hosting") setKind(data.kind);
      else if (data?.id && data.kind === undefined) setKind("hosting");
      else setFailed(true);
    }).catch(() => {
      if (!stale) setFailed(true);
    });
    return () => { stale = true; };
  }, [failed]);

  if (failed) return <ErrorBanner message={t("profile.loadFailed")} onRetry={() => setFailed(false)} />;
  if (!kind) return <PageLoader />;
  return <AccountKindContext value={kind}><AppShell app="account" /></AccountKindContext>;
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
