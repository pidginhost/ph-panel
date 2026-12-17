import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { plans as plansApi, resellers as resellersApi } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { formatMB } from "@phpanel/core-shared/lib/format";
import type { Plan, User } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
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
import { Plus, Pencil, Trash2, Layers } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";

export function PlansPage() {
  const { t } = useTranslation();
  const [planList, setPlanList] = useState<Plan[]>([]);
  const [resellersList, setResellersList] = useState<User[]>([]);
  const [createdByFilter, setCreatedByFilter] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<Plan | null>(null);
  const [deleting, setDeleting] = useState(false);

  // Resellers load with the plans: without them every reseller plan would be labelled a system plan.
  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    Promise.all([
      fetchAllPages(plansApi.list, controller.signal),
      fetchAllPages(resellersApi.list, controller.signal),
    ]).then(([plans, resellers]) => {
      if (controller.signal.aborted) return;
      setPlanList(plans);
      setResellersList(resellers);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => { controller.abort(); };
  }, [attempt]);

  // Owner-made plans carry the owner's id, so only plans of a listed reseller are excluded (deleted resellers are not listed).
  const resellerIds = new Set(resellersList.map((r) => r.id));
  const visiblePlans = planList.filter((p) => {
    if (createdByFilter === "system") return !resellerIds.has(p.created_by ?? "");
    if (createdByFilter && createdByFilter !== "all") return p.created_by === createdByFilter;
    return true;
  });

  async function handleDelete() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await plansApi.delete(deleteTarget.id);
      setPlanList((prev) => prev.filter((p) => p.id !== deleteTarget.id));
      toast.success(t("plans.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("plans.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  }

  function getCreatorName(createdBy?: string) {
    const reseller = resellersList.find((r) => r.id === createdBy);
    return reseller ? reseller.display_name || reseller.username : t("plans.systemPlan");
  }

  const columns: ColumnDef<DataTableFeatures, Plan>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.name")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("name")}</span>,
    },
    {
      accessorKey: "kind",
      header: t("planForm.kind"),
      cell: ({ row }) => t(row.original.kind === "static" ? "nodeForm.nodeTypeStatic" : "nodeForm.nodeTypeHosting"),
    },
    {
      id: "owner",
      header: t("plans.createdBy"),
      cell: ({ row }) => (
        <span className="text-xs text-muted-foreground">
          {getCreatorName(row.original.created_by ?? undefined)}
        </span>
      ),
      enableSorting: false,
    },
    {
      accessorKey: "disk_space_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.disk")} />,
      cell: ({ row }) => formatMB(row.getValue("disk_space_mb")),
    },
    {
      accessorKey: "max_domains",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.domains")} />,
    },
    {
      accessorKey: "max_email_accounts",
      cell: ({ row }) => row.original.kind === "static" ? "-" : row.original.max_email_accounts,
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.email")} />,
    },
    {
      accessorKey: "is_default",
      header: t("plans.default"),
      cell: ({ row }) => row.getValue("is_default") ? t("common.yes") : "",
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("plans.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          <IconButton tooltip={t("common.edit")} asChild>
            <Link to={`/plans/${row.original.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
          </IconButton>
          <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget(row.original)}>
            <Trash2 className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      ),
      enableSorting: false,
    },
  ];

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("plans.title")}</h2>
        <Button size="sm" asChild>
          <Link to="/plans/new">
            <Plus className="h-4 w-4 mr-1" />
            {t("plans.newPlan")}
          </Link>
        </Button>
      </div>

      {/* Filter by creator */}
      <div className="flex gap-3 mb-4">
        <div>
          <label htmlFor="plans-created-by" className="text-xs text-muted-foreground block mb-1">{t("plans.createdBy")}</label>
          <Select value={createdByFilter} onValueChange={setCreatedByFilter}>
            <SelectTrigger id="plans-created-by" className="w-48">
              <SelectValue placeholder={t("plans.allPlans")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("plans.allPlans")}</SelectItem>
              <SelectItem value="system">{t("plans.systemPlans")}</SelectItem>
              {resellersList.map((r) => (
                <SelectItem key={r.id} value={r.id}>
                  {r.display_name || r.username}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>

      {error ? (
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      ) : loading ? (
        <PageLoader />
      ) : planList.length === 0 ? (
        <EmptyState
          icon={Layers}
          title={t("plans.emptyTitle")}
          description={t("plans.emptyDescription")}
          action={
            <Button asChild>
              <Link to="/plans/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("plans.newPlan")}
              </Link>
            </Button>
          }
        />
      ) : (
        <DataTable columns={columns} data={visiblePlans} searchKey="name" searchPlaceholder={t("plans.name")} keepPage />
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("plans.deleteTitle", { name: deleteTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t("plans.deleteDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a refusal can be read from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void handleDelete();
              }}
            >
              {deleting ? t("plans.deleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
