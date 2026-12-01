import { useLocation, useNavigate } from "react-router";
import { useTranslation } from "react-i18next";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@phpanel/ui/components/tabs";
import { AccountMigrationsPage } from "./AccountMigrationsPage";
import { CpanelMigrationsPage } from "./CpanelMigrationsPage";

type MigrationTab = "nodes" | "cpanel";

/**
 * MigrationsPage puts both kinds of migration behind one navigation entry.
 *
 * They were two, named a word apart and sitting next to each other, which is
 * exactly where an operator stops to work out which one they want. Moving an
 * account between nodes and importing one from a foreign cPanel are different
 * jobs, but they answer the same question -- "get this account where I want
 * it" -- so one destination with two tabs fits how they are reached for.
 *
 * Each tab keeps its old path so existing links and bookmarks still land on
 * the thing they named.
 */
export function MigrationsPage() {
  const { t } = useTranslation();
  const { pathname, search } = useLocation();
  const navigate = useNavigate();
  // The address is the only source: ?job= is an open cPanel job, on any of the three paths.
  const tab: MigrationTab =
    pathname.startsWith("/cpanel-migrations") || new URLSearchParams(search).has("job") ? "cpanel" : "nodes";

  return (
    <Tabs value={tab} onValueChange={(value) => navigate(value === "cpanel" ? "/cpanel-migrations" : "/migrations")}>
      <TabsList>
        <TabsTrigger value="nodes">{t("migrations.tabNodes")}</TabsTrigger>
        <TabsTrigger value="cpanel">{t("migrations.tabCpanel")}</TabsTrigger>
      </TabsList>
      {/* Rendered only while selected: each panel polls its own listing, and
          mounting both would double the request count for a page most
          operators open to look at one of them. */}
      <TabsContent value="nodes">
        {tab === "nodes" ? <AccountMigrationsPage /> : null}
      </TabsContent>
      <TabsContent value="cpanel">
        {tab === "cpanel" ? <CpanelMigrationsPage /> : null}
      </TabsContent>
    </Tabs>
  );
}
