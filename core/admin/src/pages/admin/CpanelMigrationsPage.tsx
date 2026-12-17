import { useCallback } from "react";
import { CpanelMigrationsScreen } from "@phpanel/core-shared/components/cpanel/CpanelMigrationsScreen";
import type { CpanelMigrationTargets } from "@phpanel/core-shared/components/cpanel/CpanelMigrationWizard";
import { cpanelMigrations, nodes, plans, resellers } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";

/**
 * The owner mount of the cPanel import screen. It supplies the owner API base
 * and the operators an owner may import on behalf of; the reseller mount
 * supplies neither, because the server forces a reseller's job to the caller.
 */
export function CpanelMigrationsPage() {
  const loadTargets = useCallback(async (signal: AbortSignal): Promise<CpanelMigrationTargets> => {
    const [nodeList, planList, ownerList] = await Promise.all([
      fetchAllPages(nodes.list, signal),
      fetchAllPages(plans.list, signal),
      fetchAllPages(resellers.list, signal),
    ]);
    return {
      nodes: nodeList.filter(n => (n.node_type ?? "hosting") === "hosting").map((n) => ({ id: n.id, name: n.name })),
      plans: planList.filter(p => (p.kind ?? "hosting") === "hosting").map((p) => ({ id: p.id, name: p.name })),
      owners: ownerList.map((r) => ({ id: r.id, name: r.username })),
    };
  }, []);

  return <CpanelMigrationsScreen api={cpanelMigrations} loadTargets={loadTargets} />;
}
