import { AccountIdentityCell, matchesIdentity } from "@phpanel/core-shared/components/account-identity";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { startImpersonation } from "@phpanel/core-shared/lib/api/auth";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { NO_VALUE, formatMB, formatPercent } from "@phpanel/core-shared/lib/format";
import { type MoveDNS, accounts as adminAccountsApi, plans as adminPlansApi, nodes as nodesApi, users as usersApi } from "../../lib/api/admin";
import { accounts as resellerAccountsApi, plans as resellerPlansApi } from "../../lib/api/reseller";
import type { Account, Node, Plan } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Badge } from "@phpanel/ui/components/badge";
import { Label } from "@phpanel/ui/components/label";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@phpanel/ui/components/dialog";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Plus, Pencil, Ban, CheckCircle, UserCheck, Users, Trash2, CreditCard, ArrowRightLeft, FolderOpen } from "lucide-react";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";

type EnrichedAccount = Account & {
  username?: string;
  email?: string;
  role?: string;
  reseller_username?: string;
  plan_name?: string;
  node_name?: string;
};

export function AccountsPage() {
  const { t, i18n } = useTranslation();
  const user = useAuthStore((s) => s.user);
  const accessToken = useAuthStore((s) => s.accessToken);
  const refreshToken = useAuthStore((s) => s.refreshToken);
  const prepareImpersonationHandoff = useAuthStore((s) => s.prepareImpersonationHandoff);
  const isOwner = user?.role === "owner";
  const isReseller = user?.role === "reseller";
  const [list, setList] = useState<EnrichedAccount[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [accountsAttempt, setAccountsAttempt] = useState(0);
  const [plansList, setPlansList] = useState<Plan[]>([]);
  const [plansLoading, setPlansLoading] = useState(true);
  const [plansError, setPlansError] = useState("");
  const [plansAttempt, setPlansAttempt] = useState(0);
  const [suspendTarget, setSuspendTarget] = useState<EnrichedAccount | null>(null);
  const [suspending, setSuspending] = useState(false);
  const [terminateTarget, setTerminateTarget] = useState<EnrichedAccount | null>(null);
  const [terminating, setTerminating] = useState(false);
  const [planTarget, setPlanTarget] = useState<EnrichedAccount | null>(null);
  const [selectedPlanId, setSelectedPlanId] = useState("");
  const [changingPlan, setChangingPlan] = useState(false);
  const [migrateTarget, setMigrateTarget] = useState<EnrichedAccount | null>(null);
  const [moveDNS, setMoveDNS] = useState<MoveDNS>();
  const [migrateNodeId, setMigrateNodeId] = useState("");
  const [migrating, setMigrating] = useState(false);
  const [nodesList, setNodesList] = useState<Node[]>([]);
  const [nodesLoading, setNodesLoading] = useState(false);
  const [nodesError, setNodesError] = useState("");
  const [nodesAttempt, setNodesAttempt] = useState(0);

  function fetchAccounts() {
    setAccountsAttempt((n) => n + 1);
  }

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    fetchAllPages(isReseller ? resellerAccountsApi.list : adminAccountsApi.listAll, controller.signal).then((rows) => {
      if (!controller.signal.aborted) setList(rows as EnrichedAccount[]);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => { controller.abort(); };
  }, [isReseller, accountsAttempt]);

  useEffect(() => {
    const controller = new AbortController();
    setPlansLoading(true);
    setPlansError("");
    setPlansList([]);
    fetchAllPages(isReseller ? resellerPlansApi.list : adminPlansApi.list, controller.signal).then((rows) => {
      if (!controller.signal.aborted) setPlansList(rows);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setPlansError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setPlansLoading(false);
    });
    return () => { controller.abort(); };
  }, [isReseller, plansAttempt]);

  // Nodes are only needed for a move, so they load when its dialog opens.
  useEffect(() => {
    if (!migrateTarget) return;
    const controller = new AbortController();
    setNodesLoading(true);
    setNodesError("");
    setNodesList([]);
    Promise.all([
      fetchAllPages(nodesApi.list, controller.signal),
      migrateTarget.kind === "static" ? adminAccountsApi.moveDNS(migrateTarget.id) : null,
    ]).then(([rows, dns]) => {
      if (controller.signal.aborted) return;
      setNodesList(rows);
      setMoveDNS(dns?.data);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setNodesError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setNodesLoading(false);
    });
    return () => { controller.abort(); };
  }, [migrateTarget, nodesAttempt]);

  async function handleSuspend() {
    if (!suspendTarget) return;
    // Owners hit the admin endpoints; resellers stay on the
    // reseller-scoped path. Both call the same AccountService
    // method server-side, so the agent push fires either way.
    const api = isOwner ? adminAccountsApi : resellerAccountsApi;
    setSuspending(true);
    try {
      if (suspendTarget.status === "active") {
        await api.suspend(suspendTarget.id);
        toast.success(t("accounts.suspended"));
      } else {
        await api.activate(suspendTarget.id);
        toast.success(t(suspendTarget.billing_hold ? "accounts.holdRemains" : "accounts.activated"));
      }
      fetchAccounts();
      setSuspendTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("accounts.actionFailed"));
    } finally {
      setSuspending(false);
    }
  }

  async function handleTerminate() {
    if (!terminateTarget) return;
    setTerminating(true);
    try {
      await adminAccountsApi.terminate(terminateTarget.id);
      toast.success(t("accounts.terminated"));
      fetchAccounts();
      setTerminateTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("accounts.actionFailed"));
    } finally {
      setTerminating(false);
    }
  }

  function openPlanDialog(account: EnrichedAccount) {
    setPlanTarget(account);
    setSelectedPlanId(account.plan_id || "");
  }

  async function handleChangePlan() {
    if (!planTarget || !selectedPlanId || plansLoading || plansError) return;
    setChangingPlan(true);
    try {
      const api = isOwner ? adminAccountsApi : resellerAccountsApi;
      await api.changePlan(planTarget.id, selectedPlanId);
      toast.success(t("accounts.planChanged"));
      fetchAccounts();
      setPlanTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("accounts.planChangeFailed"));
    } finally {
      setChangingPlan(false);
    }
  }

  function openMigrateDialog(account: EnrichedAccount) {
    setMoveDNS(undefined);
    setMigrateTarget(account);
    setMigrateNodeId("");
  }

  async function handleMigrate() {
    if (!migrateTarget || !migrateNodes.some(n => n.id === migrateNodeId)) return;
    setMigrating(true);
    try {
      await adminAccountsApi.migrate(migrateTarget.id, migrateNodeId);
      toast.success(t("accounts.migrateStarted"));
      fetchAccounts();
      setMigrateTarget(null);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : t("accounts.migrateFailed"));
    } finally {
      setMigrating(false);
    }
  }

  // A move needs another active node that hosts accounts.
  const migrateNodes = nodesList.filter((n) =>
    n.node_type === (migrateTarget?.kind ?? "hosting") && n.status === "active" && n.id !== migrateTarget?.node_id);

  async function handleImpersonate(account: EnrichedAccount) {
    try {
      const resp = isOwner
        ? await usersApi.impersonate(account.user_id)
        : await resellerAccountsApi.impersonate(account.id);
      if (resp.data) {
        if (user && accessToken && refreshToken) {
          prepareImpersonationHandoff(resp.data.account_url);
        }
        startImpersonation(resp.data.account_url, resp.data.handoff_code);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("impersonate.failed"));
    }
  }

  const columns: ColumnDef<DataTableFeatures, EnrichedAccount>[] = [
    ...(isOwner
      ? [
          {
            accessorKey: "username",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("common.username")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => (
              <AccountIdentityCell account={row.original} />
            ),
            // The search box filters this column, so it also matches the customer and domain.
            filterFn: (row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount>, _columnId: string, value: string) =>
              matchesIdentity(row.original, value),
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
        ]
      : []),
    {
      accessorKey: "main_domain",
      header: ({ column }) => <ColumnHeader column={column} title={t("accounts.mainDomain")} />,
      cell: ({ row }) => (
        <span className="inline-flex items-center gap-2">
          {row.getValue("main_domain") || NO_VALUE}
          {row.original.kind === "static" && <Badge variant="outline">{t("nodeForm.nodeTypeStatic")}</Badge>}
        </span>
      ),
    },
    {
      id: "dedicated_ips",
      header: t("accounts.dedicatedIp"),
      cell: ({ row }) => row.original.dedicated_ips?.join(", ") || NO_VALUE,
    },
    ...(isOwner
      ? [
          {
            accessorKey: "role",
            header: t("common.role"),
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => {
              const role = (row.getValue("role") as string) || "account";
              return (
                <Badge variant="outline" className="text-xs">
                  {i18n.exists(`topbar.role.${role}`) ? t(`topbar.role.${role}`) : role}
                </Badge>
              );
            },
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "reseller_username",
            header: t("accounts.reseller"),
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => (
              <span className="text-muted-foreground text-xs">{row.getValue("reseller_username") || NO_VALUE}</span>
            ),
            filterFn: "equalsString",
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "plan_name",
            header: t("accounts.plan"),
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) =>
              row.getValue("plan_name") || NO_VALUE,
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "node_name",
            header: t("accounts.node"),
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) =>
              row.getValue("node_name") || NO_VALUE,
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
        ]
      : [
          {
            accessorKey: "home_dir",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.homeDir")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => (
              <span className="text-muted-foreground">{row.getValue("home_dir")}</span>
            ),
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "disk_used_mb",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.diskUsed")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) =>
              formatMB(row.getValue("disk_used_mb")),
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "redis_used_mb",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.redisUsed")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => {
              const used = (row.getValue("redis_used_mb") as number) ?? 0;
              const account = row.original;
              if (account.override_redis_max_memory_mb == null && (plansLoading || plansError)) {
                return <span className="text-muted-foreground">{formatMB(used)} / ?</span>;
              }
              const quota = account.override_redis_max_memory_mb != null
                ? account.override_redis_max_memory_mb
                : (plansList.find((p) => p.id === account.plan_id)?.redis_max_memory_mb ?? 0);
              if (quota === 0) return <span className="text-muted-foreground">{t("common.disabled")}</span>;
              return `${formatMB(used)} / ${formatMB(quota)}`;
            },
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "bandwidth_used_mb",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.bandwidthUsed")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) =>
              formatMB((row.getValue("bandwidth_used_mb") as number) ?? 0),
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "cpu_pct_5min",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.cpu")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => {
              const pct = (row.getValue("cpu_pct_5min") as number) ?? 0;
              return formatPercent(pct);
            },
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "concurrent_procs",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.procs")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) =>
              `${(row.getValue("concurrent_procs") as number) ?? 0}`,
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
          {
            accessorKey: "error_count_5min",
            header: ({ column }: { column: import("@tanstack/react-table").Column<DataTableFeatures, EnrichedAccount> }) =>
              <ColumnHeader column={column} title={t("accounts.errors5m")} />,
            cell: ({ row }: { row: import("@tanstack/react-table").Row<DataTableFeatures, EnrichedAccount> }) => {
              const count = (row.getValue("error_count_5min") as number) ?? 0;
              return count > 0
                ? <Badge variant="destructive">{count}</Badge>
                : <span className="text-muted-foreground">0</span>;
            },
          } as ColumnDef<DataTableFeatures, EnrichedAccount>,
        ]),
    {
      id: "status",
      accessorFn: (account) => account.billing_hold ? "suspended" : account.status,
      header: t("accounts.status"),
      cell: ({ row }) => {
        const status = row.original.status;
        const reason = row.original.suspension_reason;
        return (
          <div className="flex items-center gap-1">
            <StatusBadge status={row.original.billing_hold ? "suspended" : status} />
            {row.original.billing_hold && (
              <div className="whitespace-normal text-xs">
                <Badge variant="outline">{t("accounts.billingHold")}</Badge>
                <p>{t("accounts.holdOperator")}</p>
              </div>
            )}
            {status === "suspended" && reason && (
              <Badge variant="outline" className="text-xs">
                {i18n.exists(`accounts.suspensionReason.${reason}`) ? t(`accounts.suspensionReason.${reason}`) : reason}
              </Badge>
            )}
          </div>
        );
      },
      filterFn: "equalsString",
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("accounts.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          {isOwner && (
            <>
              <IconButton tooltip={t("common.edit")} asChild>
                <Link to={`/accounts/${row.original.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
              </IconButton>
              <IconButton tooltip={t("backups.restoreItems")} asChild>
                <Link to={`/tenants/${row.original.id}/restore`}><FolderOpen className="h-3.5 w-3.5" /></Link>
              </IconButton>
              <IconButton
                tooltip={t("impersonate.action")}
                onClick={() => handleImpersonate(row.original)}
              >
                <UserCheck className="h-3.5 w-3.5" />
              </IconButton>
              <IconButton
                tooltip={t("accounts.changePlan")}
                onClick={() => openPlanDialog(row.original)}
              >
                <CreditCard className="h-3.5 w-3.5" />
              </IconButton>
              {row.original.node_id && (
                <IconButton tooltip={t("accounts.migrate")} onClick={() => openMigrateDialog(row.original)}>
                  <ArrowRightLeft className="h-3.5 w-3.5" />
                </IconButton>
              )}
              {(!row.original.billing_hold || row.original.status === "suspended") && (
                <IconButton
                  tooltip={row.original.status === "active" ? t("accounts.suspend") : t("accounts.activate")}
                  onClick={() => setSuspendTarget(row.original)}
                >
                  {row.original.status === "active" ? <Ban className="h-3.5 w-3.5" /> : <CheckCircle className="h-3.5 w-3.5" />}
                </IconButton>
              )}
              <IconButton
                tooltip={t("accounts.terminate")}
                onClick={() => setTerminateTarget(row.original)}
              >
                <Trash2 className="h-3.5 w-3.5" />
              </IconButton>
            </>
          )}
          {isReseller && (
            <>
              <IconButton tooltip={t("impersonate.action")} onClick={() => handleImpersonate(row.original)}>
                <UserCheck className="h-3.5 w-3.5" />
              </IconButton>
              <IconButton tooltip={t("common.edit")} asChild>
                <Link to={`/accounts/${row.original.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
              </IconButton>
              <IconButton tooltip={t("accounts.changePlan")} onClick={() => openPlanDialog(row.original)}>
                <CreditCard className="h-3.5 w-3.5" />
              </IconButton>
              {(!row.original.billing_hold || row.original.status === "suspended") && (
                <IconButton tooltip={row.original.status === "active" ? t("accounts.suspend") : t("accounts.activate")} onClick={() => setSuspendTarget(row.original)}>
                  {row.original.status === "active" ? <Ban className="h-3.5 w-3.5" /> : <CheckCircle className="h-3.5 w-3.5" />}
                </IconButton>
              )}
            </>
          )}
        </div>
      ),
      enableSorting: false,
    },
  ];

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{isReseller ? t("accounts.title") : t("accounts.allAccounts")}</h2>
        {(isReseller || isOwner) && (
          <Button size="sm" asChild>
            <Link to="/accounts/new">
              <Plus className="h-4 w-4 mr-1" />
              {t("accounts.newAccount")}
            </Link>
          </Button>
        )}
      </div>

      {plansError && !planTarget ? (
        <ErrorBanner message={plansError} onRetry={() => setPlansAttempt((n) => n + 1)} />
      ) : null}

      {error ? <ErrorBanner message={error} onRetry={fetchAccounts} /> : null}

      {/* A reload after an action keeps the table, and with it the page being read. */}
      {loading && list.length === 0 ? (
        <PageLoader />
      ) : list.length === 0 ? (
        // A failed load is not an empty one.
        error ? null : (
          <EmptyState
            icon={Users}
            title={t("accounts.emptyTitle")}
            description={t("accounts.emptyDescription")}
            action={
              <Button asChild>
                <Link to="/accounts/new">
                  <Plus className="h-4 w-4 mr-1" />
                  {t("accounts.newAccount")}
                </Link>
              </Button>
            }
          />
        )
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey={isOwner ? "username" : "main_domain"}
          searchPlaceholder={isOwner ? t("accounts.searchPlaceholder") : t("accounts.mainDomain")}
          keepPage
          facetFilters={isOwner ? [
            { columnKey: "reseller_username", label: t("accounts.reseller"), allLabel: t("accounts.allResellers") },
            { columnKey: "status", label: t("accounts.status"), allLabel: t("accounts.allStatuses"), formatValue: statusLabel },
          ] : undefined}
        />
      )}

      <Dialog open={!!planTarget} onOpenChange={(open) => !open && setPlanTarget(null)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>
              {t("accounts.changePlanTitle", { username: planTarget?.username || planTarget?.main_domain })}
            </DialogTitle>
          </DialogHeader>
          {plansError ? (
            <ErrorBanner message={plansError} onRetry={() => setPlansAttempt((n) => n + 1)} />
          ) : plansLoading ? <PageLoader /> : null}
          <div className="space-y-2">
            <Label htmlFor="account-plan">{t("accounts.plan")}</Label>
            <Select value={selectedPlanId} onValueChange={setSelectedPlanId} disabled={plansLoading || !!plansError}>
              <SelectTrigger id="account-plan">
                <SelectValue placeholder={t("accounts.selectPlan")} />
              </SelectTrigger>
              <SelectContent>
                {plansList.filter((p) => (p.kind ?? "hosting") === (planTarget?.kind ?? "hosting")).map((plan) => (
                  <SelectItem key={plan.id} value={plan.id}>
                    {plan.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setPlanTarget(null)}>
              {t("common.cancel")}
            </Button>
            <Button onClick={handleChangePlan} disabled={changingPlan || plansLoading || !!plansError || !selectedPlanId}>
              {changingPlan ? t("common.saving") : t("accounts.changePlan")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!migrateTarget} onOpenChange={(open) => !open && setMigrateTarget(null)}>
        <DialogContent className="max-w-md max-h-[90dvh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>
              {t("accounts.migrateTitle", { account: migrateTarget?.username || migrateTarget?.main_domain })}
            </DialogTitle>
            <DialogDescription>{t("accounts.migrateDescription")}</DialogDescription>
            {migrateTarget?.kind === "static" && (
              <div className="rounded-md border p-3 text-sm text-left">
                <p>{t("accounts.moveStatic")}</p>
                {!!moveDNS?.names?.length && <>
                  <p className="mt-2">{t("accounts.moveDNS")}</p>
                  <ul className="max-h-32 overflow-y-auto font-mono text-xs break-all">
                    {moveDNS.names.map(name => <li key={name}>{name}</li>)}
                  </ul>
                </>}
                {!!moveDNS?.unresolved?.length && <>
                  <p className="mt-2">{t("accounts.unresolvedDNS")}</p>
                  <ul className="max-h-32 overflow-y-auto font-mono text-xs break-all">
                    {moveDNS.unresolved.map(name => <li key={name}>{name}</li>)}
                  </ul>
                </>}
              </div>
            )}
          </DialogHeader>
          {nodesError ? (
            <ErrorBanner message={nodesError} onRetry={() => setNodesAttempt((n) => n + 1)} />
          ) : nodesLoading ? (
            <PageLoader />
          ) : migrateNodes.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("accounts.migrateNoNodes")}</p>
          ) : (
            <div className="space-y-2">
              <Label htmlFor="account-migrate-node">{t("accounts.migrateNode")}</Label>
              <Select value={migrateNodeId} onValueChange={setMigrateNodeId}>
                <SelectTrigger id="account-migrate-node">
                  <SelectValue placeholder={t("accounts.migrateSelectNode")} />
                </SelectTrigger>
                <SelectContent>
                  {migrateNodes.map((n) => (
                    <SelectItem key={n.id} value={n.id}>
                      {n.name} ({n.hostname})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setMigrateTarget(null)}>
              {t("common.cancel")}
            </Button>
            <Button onClick={handleMigrate} disabled={migrating || !migrateNodes.some((n) => n.id === migrateNodeId)}>
              {migrating ? t("accounts.migrateStarting") : t("accounts.migrateConfirm")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog open={!!suspendTarget} onOpenChange={(open) => !open && !suspending && setSuspendTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t(suspendTarget?.status === "active" ? "accounts.suspendTitleNamed" : "accounts.activateTitleNamed", {
                username: suspendTarget?.username || suspendTarget?.main_domain,
              })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {suspendTarget?.status === "active"
                ? t("accounts.suspendDescription")
                : t(suspendTarget?.billing_hold ? "accounts.holdActivation" : "accounts.activateDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={suspending}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant={suspendTarget?.status === "active" ? "destructive" : "default"}
              disabled={suspending}
              onClick={(e) => {
                e.preventDefault();
                void handleSuspend();
              }}
            >
              {suspendTarget?.status === "active"
                ? (suspending ? t("accounts.suspending") : t("accounts.suspend"))
                : (suspending ? t("accounts.activating") : t("accounts.activate"))}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!terminateTarget} onOpenChange={(open) => !open && !terminating && setTerminateTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("accounts.terminateTitle", { username: terminateTarget?.username || terminateTarget?.main_domain })}</AlertDialogTitle>
            <AlertDialogDescription>{t("accounts.terminateDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={terminating}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={terminating}
              onClick={(e) => {
                e.preventDefault();
                void handleTerminate();
              }}
            >
              {terminating ? t("accounts.terminating") : t("accounts.terminate")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
