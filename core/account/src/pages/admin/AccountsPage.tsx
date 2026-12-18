import { AccountIdentityCell, matchesIdentity } from "@phpanel/core-shared/components/account-identity";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { startImpersonation } from "@phpanel/core-shared/lib/api/auth";
import { accounts as resellerAccountsApi, plans as plansApi, type ResellerAccount } from "../../lib/api/reseller";
import type { Account } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Badge } from "@phpanel/ui/components/badge";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE, formatMB } from "@phpanel/core-shared/lib/format";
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
import { Plus, Pencil, Ban, CheckCircle, Loader2, UserCheck, Users } from "lucide-react";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

// A reseller can lift only a suspension they set; the owner's, the
// system's and the bandwidth cap's stay until the provider lifts them.
function canToggleStatus(account: Account) {
  return (account.status === "active" && !account.billing_hold)
    || (account.status === "suspended" && account.suspension_reason === "reseller");
}

export function AccountsPage() {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.user);
  const accessToken = useAuthStore((s) => s.accessToken);
  const refreshToken = useAuthStore((s) => s.refreshToken);
  const prepareImpersonationHandoff = useAuthStore((s) => s.prepareImpersonationHandoff);
  const [list, setList] = useState<ResellerAccount[]>([]);
  const [planNames, setPlanNames] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [accountsAttempt, setAccountsAttempt] = useState(0);
  const [suspendTarget, setSuspendTarget] = useState<Account | null>(null);
  const [suspending, setSuspending] = useState(false);

  function fetchAccounts() {
    setAccountsAttempt((n) => n + 1);
  }

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    Promise.all([
      fetchAllPages(resellerAccountsApi.list, controller.signal),
      fetchAllPages(plansApi.list, controller.signal),
    ]).then(([rows, plans]) => {
      if (controller.signal.aborted) return;
      setList(rows);
      setPlanNames(Object.fromEntries(plans.map((p) => [p.id, p.name])));
      setLoading(false);
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      setError(err instanceof Error ? err.message : String(err));
      setLoading(false);
      controller.abort();
    });
    return () => { controller.abort(); };
  }, [accountsAttempt]);

  async function handleSuspend() {
    if (!suspendTarget) return;
    const suspend = suspendTarget.status === "active";
    const id = suspendTarget.id;
    setSuspending(true);
    try {
      if (suspend) await resellerAccountsApi.suspend(id);
      else await resellerAccountsApi.activate(id);
      // Updating the row in place keeps the table's page, sort and search.
      setList((prev) => prev.map((a) => a.id === id
        ? { ...a, status: suspend ? "suspended" : "active", suspension_reason: suspend ? "reseller" : "" }
        : a));
      toast.success(suspend ? t("accounts.suspended") : t(suspendTarget.billing_hold ? "accounts.holdRemains" : "accounts.activated"));
      setSuspendTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("accounts.actionFailed"));
    } finally {
      setSuspending(false);
    }
  }

  async function handleImpersonate(account: Account) {
    try {
      const resp = await resellerAccountsApi.impersonate(account.id);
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

  const columns: ColumnDef<DataTableFeatures, ResellerAccount>[] = [
    {
      accessorKey: "username",
      header: ({ column }) => <ColumnHeader column={column} title={t("common.username")} />,
      cell: ({ row }) => <AccountIdentityCell account={row.original} />,
      // The search box filters this column, so it also matches the customer and domain.
      filterFn: (row, _columnId, value: string) =>
        matchesIdentity(row.original, value),
    },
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
      accessorKey: "home_dir",
      header: ({ column }) => <ColumnHeader column={column} title={t("accounts.homeDir")} />,
      cell: ({ row }) => <span className="text-muted-foreground">{row.getValue("home_dir")}</span>,
    },
    {
      id: "plan",
      accessorFn: (account) => (account.plan_id && planNames[account.plan_id]) || "",
      header: ({ column }) => <ColumnHeader column={column} title={t("accounts.plan")} />,
      cell: ({ row }) => row.getValue("plan") || NO_VALUE,
    },
    {
      accessorKey: "disk_used_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("accounts.diskUsed")} />,
      cell: ({ row }) => formatMB(row.original.disk_used_mb),
    },
    {
      accessorKey: "status",
      header: t("accounts.status"),
      cell: ({ row }) => {
        const status = row.original.status;
        const reason = row.original.suspension_reason;
        return (
          <div className="flex items-center gap-1">
            <StatusBadge status={row.original.billing_hold ? "suspended" : status} />
            {row.original.billing_hold && <Badge variant="outline">{t("accounts.billingHold")}</Badge>}
            {status === "suspended" && reason !== "reseller" && (
              <Badge variant="outline" className="text-xs">
                {reason === "bandwidth" ? t("accounts.suspensionReason.bandwidth") : t("accounts.suspendedByProvider")}
              </Badge>
            )}
          </div>
        );
      },
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("accounts.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          <IconButton tooltip={t("impersonate.action")} onClick={() => handleImpersonate(row.original)}>
            <UserCheck className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton tooltip={t("common.edit")} asChild>
            <Link to={`/accounts/${row.original.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
          </IconButton>
          {canToggleStatus(row.original) && (
            <IconButton tooltip={row.original.status === "active" ? t("accounts.suspend") : t("accounts.activate")} onClick={() => setSuspendTarget(row.original)}>
              {row.original.status === "active" ? <Ban className="h-3.5 w-3.5" /> : <CheckCircle className="h-3.5 w-3.5" />}
            </IconButton>
          )}
        </div>
      ),
      enableSorting: false,
    },
  ];

  const suspendName = suspendTarget?.main_domain || suspendTarget?.home_dir;

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("accounts.title")}</h2>
        <Button size="sm" asChild>
          <Link to="/accounts/new">
            <Plus className="h-4 w-4 mr-1" />
            {t("accounts.newAccount")}
          </Link>
        </Button>
      </div>

      {error ? (
        <ErrorBanner message={error} onRetry={fetchAccounts} />
      ) : loading ? (
        <PageLoader />
      ) : list.length === 0 ? (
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
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="username"
          searchPlaceholder={t("accounts.searchPlaceholder")}
        />
      )}

      <AlertDialog open={!!suspendTarget} onOpenChange={(open) => !open && !suspending && setSuspendTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t(suspendTarget?.status === "active" ? "accounts.suspendNamedTitle" : "accounts.activateNamedTitle", { name: suspendName })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {suspendTarget?.status === "active"
                ? t("accounts.suspendNamedDescription")
                : t(suspendTarget?.billing_hold ? "accounts.holdActivation" : "accounts.activateNamedDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={suspending}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers. */}
            <AlertDialogAction
              variant={suspendTarget?.status === "active" ? "destructive" : "default"}
              disabled={suspending}
              onClick={(e) => {
                e.preventDefault();
                void handleSuspend();
              }}
            >
              {suspending && <Loader2 className="h-4 w-4 animate-spin mr-1" aria-hidden />}
              {suspendTarget?.status === "active" ? t("accounts.suspend") : t("accounts.activate")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
