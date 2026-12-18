import { useEffect, useState } from "react";
import { Outlet, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { Sidebar, navLabelKeyFor } from "./Sidebar";
import { TopBar } from "./TopBar";
import { StatusBar } from "./StatusBar";
import { Toaster } from "sonner";
import { CloseLabelContext } from "@phpanel/ui/components/dialog";
import { Sheet, SheetContent, SheetTitle } from "@phpanel/ui/components/sheet";
import { useMediaQuery } from "@phpanel/ui/lib/hooks";
import { useAuthStore } from "../../stores/auth.store";
import { usePreferencesStore } from "../../stores/preferences.store";
import { useWhitelabelStore } from "../../stores/whitelabel.store";
import { Button } from "@phpanel/ui/components/button";

interface AppShellProps {
  // Identifies which SPA is mounting the shell. Plumbed straight to
  // Sidebar so owner/reseller navigation only appears in the admin
  // SPA, never inside the account SPA where those routes don't exist.
  // Defaults to "admin" for backward compatibility with existing
  // callers.
  app?: "admin" | "account";
  notice?: React.ReactNode;
}

export function AppShell({ app = "admin", notice }: AppShellProps) {
  const { t } = useTranslation();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const isDesktop = useMediaQuery("(min-width: 768px)");
  const user = useAuthStore((s) => s.user);
  const isImpersonating = useAuthStore((s) => s.isImpersonating);
  const impersonatedUser = useAuthStore((s) => s.user);
  const stopImpersonating = useAuthStore((s) => s.stopImpersonating);
  const impersonationReturnUrl = useAuthStore((s) => s.impersonationReturnUrl);
  const uiMode = usePreferencesStore((s) => s.uiMode);
  const theme = usePreferencesStore((s) => s.theme);
  const brandName = useWhitelabelStore((s) => s.settings?.brand_name);
  const { pathname } = useLocation();
  const [stopping, setStopping] = useState(false);

  // Pages outside the shell (sign-in) keep the title from index.html.
  useEffect(() => {
    const initial = document.title;
    return () => {
      document.title = initial;
    };
  }, []);

  const role = user?.role;
  useEffect(() => {
    if (!role) return;
    const brand = brandName || t("nav.phpanel");
    const labelKey = navLabelKeyFor(role, app, uiMode, pathname);
    document.title = labelKey ? `${t(labelKey)} - ${brand}` : brand;
  }, [role, app, uiMode, pathname, brandName, t]);

  // Stop impersonating: drop the tenant session, then send the operator
  // back to their own management UI (a different origin), where their
  // session is still live. window.location, not router navigation,
  // because it is cross-origin. Falls back to a same-origin reload when
  // no return URL was supplied (the AuthGuard then bounces to /login).
  const handleStopImpersonating = async () => {
    // A second call would find the saved operator session already taken and sign out.
    setStopping(true);
    const target = impersonationReturnUrl || "/";
    await stopImpersonating();
    window.location.href = target;
  };
  // The amber strip across the top of the admin SPA flags "you are
  // operating with elevated privileges". It belongs in the management
  // SPA only — the account SPA renders even for owner-role users when
  // they sign in to their tenant view, and the strip would be
  // misleading there.
  const isAdmin = app === "admin" && user?.role === "owner";

  return (
    <div className="flex h-screen overflow-hidden bg-background text-foreground">
      {isDesktop && <Sidebar app={app} />}

      {!isDesktop && (
        <Sheet open={mobileNavOpen} onOpenChange={setMobileNavOpen}>
          <SheetContent side="left" className="p-0 w-56" showCloseButton={false} aria-describedby={undefined}>
            <SheetTitle className="sr-only">{t("nav.navigation")}</SheetTitle>
            <Sidebar app={app} onNavigate={() => setMobileNavOpen(false)} />
          </SheetContent>
        </Sheet>
      )}

      <div className="flex flex-col flex-1 min-w-0">
        {isAdmin && !isImpersonating && (
          <div className="h-1 w-full bg-amber-500/80 shrink-0" />
        )}
        {isImpersonating && (
          <div className="flex items-center justify-between px-4 py-1.5 bg-amber-500 text-amber-950 text-xs font-medium shrink-0">
            <span>
              {t("impersonate.banner", { username: impersonatedUser?.username })}
            </span>
            <Button
              variant="ghost"
              size="xs"
              className="border border-amber-950/40 text-amber-950 hover:text-amber-900 hover:bg-amber-400 dark:hover:bg-amber-400"
              onClick={handleStopImpersonating}
              disabled={stopping}
            >
              {stopping ? t("impersonate.stopping") : t("impersonate.stop")}
            </Button>
          </div>
        )}
        <TopBar
          onMenuClick={() => setMobileNavOpen(true)}
          showMenuButton={!isDesktop}
        />
        {notice}
        <main className="relative flex-1 overflow-auto p-4 md:p-6">
          <CloseLabelContext value={t("common.close")}>
            <Outlet />
          </CloseLabelContext>
        </main>
        <StatusBar />
      </div>
      <Toaster position="bottom-right" richColors theme={theme} />
    </div>
  );
}
