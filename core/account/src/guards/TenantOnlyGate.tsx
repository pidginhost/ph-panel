import { Outlet } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Shield, ExternalLink, LogOut } from "lucide-react";

// adminPanelURL builds a best-effort URL to the admin SPA. The admin
// port defaults to 7980 in panel config; if the operator has set a
// different port via PHPANEL_ADMIN_PORT, supply it at build time via
// VITE_ADMIN_PANEL_URL — the build-time value wins. Same-host fallback
// is the common case for local + small deployments.
function adminPanelURL(): string {
  const fromEnv = (import.meta as unknown as { env?: { VITE_ADMIN_PANEL_URL?: string } })
    .env?.VITE_ADMIN_PANEL_URL;
  if (fromEnv) return fromEnv;
  if (typeof window === "undefined") return "";
  return `${window.location.protocol}//${window.location.hostname}:7980`;
}

// TenantOnlyGate blocks owner-role users from the account SPA. The
// account SPA renders tenant-self-service pages that read/write rows
// scoped to the signed-in user's `accounts` row; owner users have no
// such row by design, so every page errored or showed empty data and
// the Add Domain button surfaced a confusing "account not found".
//
// Reseller and account roles fall through to the actual routes.
// Owner users see a banner page directing them to the admin SPA URL,
// with a sign-out button so they can re-authenticate as a tenant
// without juggling browser tabs.
export function TenantOnlyGate() {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.user);
  const logout = useAuthStore((s) => s.logout);

  if (!user || user.role !== "owner") {
    return <Outlet />;
  }

  const admin = adminPanelURL();

  return (
    <div className="min-h-screen flex items-center justify-center bg-background p-6">
      <Card className="max-w-lg w-full">
        <CardHeader>
          <div className="flex items-center gap-2">
            <Shield className="h-5 w-5 text-amber-500" />
            <CardTitle>{t("tenantGate.title")}</CardTitle>
          </div>
        </CardHeader>
        <CardContent className="space-y-4">
          <p className="text-sm text-muted-foreground">{t("tenantGate.body")}</p>
          {admin && (
            <Button asChild className="w-full">
              <a href={admin}>
                <ExternalLink className="h-4 w-4 mr-2" />
                {t("tenantGate.openAdmin")}
              </a>
            </Button>
          )}
          <Button variant="outline" className="w-full" onClick={logout}>
            <LogOut className="h-4 w-4 mr-2" />
            {t("tenantGate.signOut")}
          </Button>
        </CardContent>
      </Card>
    </div>
  );
}
