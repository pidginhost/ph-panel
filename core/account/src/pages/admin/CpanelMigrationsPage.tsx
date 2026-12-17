import { useCallback } from "react";
import { CpanelMigrationsScreen } from "@phpanel/core-shared/components/cpanel/CpanelMigrationsScreen";
import type { CpanelMigrationTargets } from "@phpanel/core-shared/components/cpanel/CpanelMigrationWizard";
import { cpanelMigrations, plans } from "../../lib/api/reseller";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";

/**
 * The reseller mount of the cPanel import screen.
 *
 * No owner list and no node list: a reseller may not name another operator,
 * and placement is left to the panel within the reseller's own node
 * allocation, which the server resolves rather than the browser.
 */
export function CpanelMigrationsPage() {
  const loadTargets = useCallback(async (signal: AbortSignal): Promise<CpanelMigrationTargets> => {
    const planList = await fetchAllPages(plans.list, signal);
    return {
      nodes: [],
      plans: planList.filter(p => (p.kind ?? "hosting") === "hosting").map((p) => ({ id: p.id, name: p.name })),
      // The server refuses a reseller migration that names no plan.
      planRequired: true,
    };
  }, []);

  return <CpanelMigrationsScreen api={cpanelMigrations} loadTargets={loadTargets} />;
}
