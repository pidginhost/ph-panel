// Settings hub.
//
// Settings is mounted at `/settings/*` (see `src/app/router.tsx`) so the
// inner <Routes> tree owns everything under that prefix. The hub renders a
// sidebar of section links beside a content pane that swaps between the
// three Phase 1 panels:
//
//   /settings           -> Identities (index)
//   /settings/identities -> Identities
//   /settings/display    -> Display
//   /settings/shortcuts  -> Shortcuts
//
// Section links use absolute paths so they keep working regardless of the
// matched route. React Router ships everything from the `react-router`
// package; there is no `react-router-dom` peer in this project.

import { NavLink, Route, Routes } from "react-router";
import clsx from "clsx";
import { Identities } from "./Identities";
import { Display } from "./Display";
import { Shortcuts } from "./Shortcuts";
import { SmimeCerts } from "./SmimeCerts";
import { OpenpgpKeys } from "./OpenpgpKeys";
import { Receipts } from "./Receipts";
import { Filters } from "./Filters";
import { LanguageSwitcher } from "./LanguageSwitcher";
import { Notifications } from "@/features/notifications/Notifications";

interface SectionLinkProps {
  to: string;
  label: string;
  end?: boolean;
}

function SectionLink({ to, label, end }: SectionLinkProps) {
  return (
    <NavLink
      to={to}
      end={end}
      className={({ isActive }) =>
        clsx(
          "block rounded-lg px-3 py-2 text-sm transition",
          isActive
            ? "bg-accent font-medium text-accent-foreground"
            : "text-foreground/80 hover:bg-muted hover:text-foreground",
        )
      }
    >
      {label}
    </NavLink>
  );
}

export default function Settings() {
  return (
    <div className="flex h-full flex-col bg-background text-foreground md:flex-row">
      <nav
        aria-label="Settings sections"
        className="w-full shrink-0 space-y-1 border-b border-border bg-card/40 p-3 md:w-60 md:border-b-0 md:border-r"
      >
        <h1 className="px-3 pb-2 pt-1 text-base font-semibold tracking-tight">
          Settings
        </h1>
        <SectionLink to="/settings/identities" label="Identities" />
        <SectionLink to="/settings/filters" label="Filters" />
        <SectionLink to="/settings/display" label="Display" />
        <SectionLink to="/settings/language" label="Language" />
        <SectionLink to="/settings/notifications" label="Notifications" />
        <SectionLink to="/settings/smime" label="S/MIME" />
        <SectionLink to="/settings/openpgp" label="OpenPGP" />
        <SectionLink to="/settings/receipts" label="Read receipts" />
        <SectionLink to="/settings/shortcuts" label="Shortcuts" />
      </nav>
      <main className="flex-1 overflow-auto p-6 md:p-8">
        <Routes>
          <Route index element={<Identities />} />
          <Route path="identities" element={<Identities />} />
          <Route path="filters" element={<Filters />} />
          <Route path="display" element={<Display />} />
          <Route path="language" element={<LanguageSwitcher />} />
          <Route path="notifications" element={<Notifications />} />
          <Route path="smime" element={<SmimeCerts />} />
          <Route path="openpgp" element={<OpenpgpKeys />} />
          <Route path="receipts" element={<Receipts />} />
          <Route path="shortcuts" element={<Shortcuts />} />
        </Routes>
      </main>
    </div>
  );
}
