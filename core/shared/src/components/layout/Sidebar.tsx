import { hasSection, useAccountKind } from "../../lib/account-kind";
import { Fragment } from "react";
import { NavLink, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { useAuthStore } from "../../stores/auth.store";
import { usePreferencesStore } from "../../stores/preferences.store";
import { useWhitelabelStore } from "../../stores/whitelabel.store";
import type { UserRole } from "../../lib/types";
import { cn } from "@phpanel/ui";
import { Button } from "@phpanel/ui/components/button";
import { Separator } from "@phpanel/ui/components/separator";
import {
  FolderOpen,
  LayoutDashboard,
  CreditCard,
  Users,
  Globe,
  Mail,
  AppWindow,
  Settings,
  Server,
  Network,
  ScrollText,
  Radio,
  Palette,
  Activity,
  FileClock,
  TriangleAlert,
  Bell,
  Database,
  KeyRound,
  Cpu,
  Clock,
  Download,
  Archive,
  ArrowRightLeft,
  BarChart3,
  Webhook,
  GitBranch,
  ShieldAlert,
  Send,
  Signpost,
} from "lucide-react";

interface NavItem {
  labelKey: string;
  to: string;
  icon: typeof LayoutDashboard;
  // Set on the first item of a section: the heading shown above it.
  groupKey?: string;
  // Other route prefixes this entry owns (aliases and child pages).
  also?: string[];
}

// Owner sidebar groups items roughly as Tenants → Hosting → Fleet →
// Ops → Brand. Section order follows what an owner reaches for most
// often during routine operation; rarer pages (alerts, reports,
// webhooks) live further down. Labels reuse the bare nouns
// ("Accounts" / "Domains" / "Emails") rather than the "All *"
// historical prefix — every owner view is already implicitly fleet-wide.
const ownerNav: NavItem[] = [
  { labelKey: "nav.dashboard", to: "/", icon: LayoutDashboard },

  // Tenants
  { labelKey: "nav.accounts", to: "/accounts", icon: Server, groupKey: "nav.group.customers" },
  { labelKey: "nav.resellers", to: "/resellers", icon: Users },
  { labelKey: "nav.plans", to: "/plans", icon: CreditCard },
  { labelKey: "nav.migrations", to: "/migrations", icon: ArrowRightLeft, also: ["/account-migrations", "/cpanel-migrations"] },

  // Hosting (the actual customer-facing surface)
  { labelKey: "nav.allDomains", to: "/domains", icon: Globe, groupKey: "nav.group.hosting" },
  { labelKey: "nav.allEmails", to: "/emails", icon: Mail },
  { labelKey: "nav.mailOps", to: "/mail-ops", icon: Send },
  { labelKey: "nav.dns", to: "/dns", icon: Signpost },
  { labelKey: "nav.runtimes", to: "/runtimes", icon: Cpu },
  { labelKey: "nav.apps", to: "/apps", icon: AppWindow },
  { labelKey: "nav.backups", to: "/backups", icon: Archive, also: ["/tenants"] },

  // Fleet (infrastructure)
  { labelKey: "nav.nodes", to: "/nodes", icon: Network, groupKey: "nav.group.fleet", also: ["/providers"] },
  { labelKey: "nav.fleetHealth", to: "/fleet/health", icon: Activity },
  { labelKey: "nav.dbClusters", to: "/fleet/db-clusters", icon: Database },
  { labelKey: "nav.fleetEvents", to: "/fleet/events", icon: FileClock },
  { labelKey: "nav.orphans", to: "/fleet/orphans", icon: TriangleAlert },
  { labelKey: "nav.updates", to: "/fleet/updates", icon: Download },

  // Ops
  { labelKey: "nav.alerts", to: "/fleet/alerts", icon: Bell, groupKey: "nav.group.operations" },
  { labelKey: "nav.security", to: "/security", icon: ShieldAlert },
  { labelKey: "nav.reports", to: "/operational-reports", icon: BarChart3 },
  { labelKey: "nav.connLogs", to: "/connection-logs", icon: Radio },
  { labelKey: "nav.auditLog", to: "/audit-log", icon: ScrollText },
  { labelKey: "nav.serviceClients", to: "/service-clients", icon: Network },
  { labelKey: "nav.webhooks", to: "/webhooks", icon: Webhook },

  // Brand
  { labelKey: "nav.whitelabel", to: "/whitelabel", icon: Palette, groupKey: "nav.group.branding" },
];

const resellerNav: NavItem[] = [
  { labelKey: "nav.dashboard", to: "/", icon: LayoutDashboard },
  { labelKey: "nav.plans", to: "/plans", icon: CreditCard },
  { labelKey: "nav.accounts", to: "/accounts", icon: Users },
  { labelKey: "nav.domains", to: "/reseller-domains", icon: Globe },
  { labelKey: "nav.email", to: "/reseller-emails", icon: Mail },
  { labelKey: "nav.cpanelMigrations", to: "/cpanel-migrations", icon: ArrowRightLeft },
  { labelKey: "nav.auditLog", to: "/audit-log", icon: ScrollText },
  { labelKey: "nav.whitelabel", to: "/whitelabel", icon: Palette },
];

const accountNav: NavItem[] = [
  { labelKey: "nav.dashboard", to: "/", icon: LayoutDashboard },
  { labelKey: "nav.domains", to: "/domains", icon: Globe },
  { labelKey: "nav.email", to: "/email", icon: Mail },
  { labelKey: "nav.databases", to: "/databases", icon: Database },
  { labelKey: "nav.backups", to: "/backups", icon: Archive },
  { labelKey: "nav.runtime", to: "/runtime", icon: Cpu },
  { labelKey: "nav.cron", to: "/cron", icon: Clock },
  { labelKey: "nav.git", to: "/git", icon: GitBranch },
  { labelKey: "nav.webhooks", to: "/webhooks", icon: Webhook },
  { labelKey: "nav.apiTokens", to: "/api-tokens", icon: KeyRound },
  { labelKey: "nav.apps", to: "/apps", icon: AppWindow },
];

const simpleAccountNav: NavItem[] = [
  { labelKey: "nav.simple.home", to: "/", icon: LayoutDashboard },
  { labelKey: "nav.simple.websites", to: "/domains", icon: Globe },
  { labelKey: "nav.simple.email", to: "/email", icon: Mail },
  { labelKey: "nav.simple.apps", to: "/apps", icon: AppWindow },
];

const staticNav: NavItem[] = [
  ...accountNav.filter(item => hasSection("static", item.to)),
  { labelKey: "nav.files", to: "/files", icon: FolderOpen },
];

const settingsNav: NavItem = { labelKey: "nav.settings", to: "/settings", icon: Settings };

type AppName = "admin" | "account";

// The admin SPA hosts owner-only routes; the account SPA hosts both
// account and reseller routes. Owner-role users have no specific
// routes in the account SPA, so when they land there we render the
// generic account nav so every link points at a route that actually
// exists. Resellers stay on resellerNav in either SPA because the
// admin SPA is owner-gated and their work happens on the account
// SPA.
function navItemsFor(role: UserRole, app: AppName, uiMode: string): NavItem[] {
  if (role === "reseller") return resellerNav;
  if (role === "owner" && app === "admin") return ownerNav;
  return uiMode === "simple" ? simpleAccountNav : accountNav;
}

function ownsPath(item: NavItem, pathname: string): boolean {
  return [item.to, ...(item.also ?? [])].some(
    (path) => pathname === path || (path !== "/" && pathname.startsWith(`${path}/`)),
  );
}

/** Label key of the menu entry the current page belongs to, if any. */
export function navLabelKeyFor(role: UserRole, app: AppName, uiMode: string, pathname: string): string | undefined {
  if (app === "account" && pathname === "/files") return "nav.files";
  // The full menu comes second so a page that simple mode hides still gets its name.
  return [...navItemsFor(role, app, uiMode), ...navItemsFor(role, app, "advanced"), settingsNav]
    .find((item) => ownsPath(item, pathname))?.labelKey;
}

interface SidebarProps {
  onNavigate?: () => void;
  // app distinguishes the management SPA (admin, served on the admin
  // port) from the tenant-self-service SPA (account, served on the
  // account port). Owner / reseller nav is admin-only; rendering it
  // inside the account SPA produced blank pages because none of those
  // routes exist there. Defaults to "admin" so existing call sites
  // keep working.
  app?: AppName;
}

export function Sidebar({ onNavigate, app = "admin" }: SidebarProps) {
  const { t } = useTranslation();
  const { pathname } = useLocation();
  const user = useAuthStore((s) => s.user);
  const uiMode = usePreferencesStore((s) => s.uiMode);
  const setUiMode = usePreferencesStore((s) => s.setUiMode);
  const brandName = useWhitelabelStore((s) => s.settings?.brand_name);
  const kind = useAccountKind();
  if (!user) return null;

  const navItems = kind === "static" ? staticNav : navItemsFor(user.role, app, uiMode);
  // Simple mode hides pages; only the account menu has a simple variant.
  const hasSimpleMode = navItems === simpleAccountNav || navItems === accountNav;

  return (
    <aside className="scheme-dark w-56 flex flex-col h-full bg-sidebar-background text-sidebar-foreground border-r border-sidebar-border">
      <div className="px-3 py-3 border-b border-sidebar-border">
        <div className="text-base font-semibold tracking-tight text-sidebar-foreground">
          {brandName || t("nav.phpanel")}
        </div>
      </div>

      <div className="flex items-center px-3 pt-3 pb-1">
        <span className="text-xs font-medium uppercase tracking-wider text-sidebar-foreground/50">
          {t("nav.navigation")}
        </span>
      </div>

      <nav className="flex-1 px-2 py-1 space-y-0.5 overflow-y-auto">
        {navItems.map((item) => (
          <Fragment key={item.to}>
            {item.groupKey && (
              <div className="px-1 pt-3 pb-1 text-xs font-medium uppercase tracking-wider text-sidebar-foreground/50">
                {t(item.groupKey)}
              </div>
            )}
            <NavLink
              to={item.to}
              end={item.to === "/"}
              onClick={onNavigate}
              className={({ isActive }) =>
                cn(
                  "flex items-center gap-2 px-3 py-2 rounded-md text-sm transition-colors",
                  isActive || ownsPath(item, pathname)
                    ? "bg-sidebar-accent text-sidebar-accent-foreground font-medium"
                    : "text-sidebar-foreground/70 hover:text-sidebar-foreground hover:bg-sidebar-accent/50",
                )
              }
            >
              <item.icon className="h-4 w-4" />
              {t(item.labelKey)}
            </NavLink>
          </Fragment>
        ))}
        {hasSimpleMode && (
          <Button
            variant="ghost"
            size="xs"
            className="mt-2 w-full justify-start px-3 text-sidebar-foreground/70 hover:text-sidebar-foreground hover:bg-sidebar-accent/50 dark:hover:bg-sidebar-accent/50"
            onClick={() => setUiMode(uiMode === "simple" ? "advanced" : "simple")}
          >
            {t(uiMode === "simple" ? "nav.showAllFeatures" : "nav.showSimpleView")}
          </Button>
        )}
      </nav>

      <Separator className="bg-sidebar-border" />
      <div className="px-2 py-2">
        <NavLink
          to="/settings"
          onClick={onNavigate}
          className={({ isActive }) =>
            cn(
              "flex items-center gap-2 px-3 py-2 rounded-md text-sm transition-colors",
              isActive
                ? "bg-sidebar-accent text-sidebar-accent-foreground font-medium"
                : "text-sidebar-foreground/70 hover:text-sidebar-foreground hover:bg-sidebar-accent/50",
            )
          }
        >
          <Settings className="h-4 w-4" />
          {t("nav.settings")}
        </NavLink>
      </div>
    </aside>
  );
}
