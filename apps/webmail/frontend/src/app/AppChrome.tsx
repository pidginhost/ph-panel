// AppChrome — the persistent shell around every authenticated route.
//
// Phase 1 design pass: an icon-only vertical navigation rail on the left
// edge carries the brand mark, the primary section nav (Mail / Calendar /
// Contacts) as icons with tooltips, and the account controls
// (Settings + signed-in avatar + Sign out) pinned to the bottom.
// No text labels under the icons -- each control is an icon with a
// title tooltip and an aria-label, the way a polished reference mail
// client renders its rail.
//
// Every protected screen renders into the <Outlet/> beside the rail. The
// shell owns the viewport height (h-screen flex-row); inner screens fill
// the remaining space with h-full so they sit next to the rail instead of
// overflowing past it.

import type { ComponentType, SVGProps } from "react";
import { NavLink, Outlet, useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import clsx from "clsx";
import { call } from "@/lib/rpc";
import { clearThemeManifestQueries, invalidateThemeQueries } from "@/app/theme";
import { invalidateDisplayDensityQuery } from "@/app/displayDensity";
import { useAuth } from "@/features/auth/authStore";
import { useBootstrapIdentity } from "@/features/auth/useBootstrapIdentity";
import { clearCollapsedFoldersQuery } from "@/features/inbox/collapsedFolders";
import {
  CalendarIcon,
  ContactsIcon,
  LogOutIcon,
  MailIcon,
  SettingsIcon,
} from "@/components/icons";

type IconComponent = ComponentType<SVGProps<SVGSVGElement>>;

// railIconClass styles a single icon-only rail control. Active section
// gets a filled accent surface; the rest are muted with a hover wash.
function railIconClass({ isActive }: { isActive: boolean }): string {
  return clsx(
    "flex size-11 items-center justify-center rounded-xl transition",
    "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-card",
    isActive
      ? "bg-primary text-primary-foreground shadow-sm"
      : "text-muted-foreground hover:bg-muted hover:text-foreground",
  );
}

function RailLink({
  to,
  label,
  icon: Icon,
}: {
  to: string;
  label: string;
  icon: IconComponent;
}) {
  return (
    <NavLink to={to} title={label} aria-label={label} className={railIconClass}>
      <Icon className="size-5" />
    </NavLink>
  );
}

// railInitials derives a two-letter avatar label from the address local
// part, falling back to "?" so the badge is never blank.
function railInitials(email: string): string {
  const local = email.split("@")[0]?.trim() ?? "";
  return local ? local.slice(0, 2).toUpperCase() : "?";
}

export function AppChrome() {
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const ownerEmail = useAuth((s) => s.ownerEmail);
  const setOwnerEmail = useAuth((s) => s.setOwnerEmail);

  // Seed a default sender identity on first authenticated load so compose
  // + inline quick-reply work on a freshly provisioned mailbox.
  useBootstrapIdentity();

  function onLogout() {
    setOwnerEmail(null);
    void (async () => {
      try {
        await call("Session/logout");
      } catch (err) {
        console.warn("logout failed", err);
      } finally {
        clearCollapsedFoldersQuery(queryClient);
        clearThemeManifestQueries(queryClient);
        invalidateThemeQueries(queryClient);
        invalidateDisplayDensityQuery(queryClient);
        nav("/login");
      }
    })();
  }

  return (
    <div className="flex h-screen bg-background text-foreground">
      <aside className="flex w-16 shrink-0 flex-col items-center gap-2 border-r border-border bg-card py-3">
        <nav
          aria-label="Sections"
          className="flex flex-col items-center gap-1"
        >
          <RailLink to="/inbox" label="Mail" icon={MailIcon} />
          <RailLink to="/calendar" label="Calendar" icon={CalendarIcon} />
          <RailLink to="/contacts" label="Contacts" icon={ContactsIcon} />
        </nav>

        <div className="mt-auto flex flex-col items-center gap-2">
          <RailLink to="/settings" label="Settings" icon={SettingsIcon} />
          {ownerEmail && (
            <span
              className="flex size-9 items-center justify-center rounded-full bg-secondary text-xs font-semibold text-secondary-foreground ring-1 ring-border"
              title={ownerEmail}
              aria-label={`Signed in as ${ownerEmail}`}
            >
              {railInitials(ownerEmail)}
            </span>
          )}
          <button
            type="button"
            onClick={onLogout}
            title="Sign out"
            aria-label="Sign out"
            className="flex size-11 items-center justify-center rounded-xl text-muted-foreground transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-card"
          >
            <LogOutIcon className="size-5" />
          </button>
        </div>
      </aside>

      <div className="min-h-0 min-w-0 flex-1">
        <Outlet />
      </div>
    </div>
  );
}
