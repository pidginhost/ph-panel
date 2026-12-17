import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { plans as plansApi } from "../../lib/api/reseller";
import type { Plan } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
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
import { Plus, Pencil, Trash2, Layers, Loader2 } from "lucide-react";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatMB } from "@phpanel/core-shared/lib/format";

export function PlansPage() {
  const { t } = useTranslation();
  const [planList, setPlanList] = useState<Plan[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<Plan | null>(null);
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    fetchAllPages(plansApi.list, controller.signal).then((rows) => {
      if (!controller.signal.aborted) setPlanList(rows);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => { controller.abort(); };
  }, [attempt]);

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

  // The server reads a limit of 0 as unlimited.
  const limit = (value: number) => value === 0 ? t("quota.unlimited") : String(value);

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
      accessorKey: "disk_space_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.disk")} />,
      cell: ({ row }) => row.original.disk_space_mb === 0 ? t("quota.unlimited") : formatMB(row.original.disk_space_mb),
    },
    {
      accessorKey: "max_domains",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.domains")} />,
      cell: ({ row }) => limit(row.original.max_domains),
    },
    {
      accessorKey: "max_email_accounts",
      header: ({ column }) => <ColumnHeader column={column} title={t("plans.email")} />,
      cell: ({ row }) => row.original.kind === "static" ? "-" : limit(row.original.max_email_accounts),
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
        <DataTable columns={columns} data={planList} searchKey="name" searchPlaceholder={t("plans.name")} />
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("plans.deleteTitle", { name: deleteTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t("plans.deleteDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void handleDelete();
              }}
            >
              {deleting && <Loader2 className="h-4 w-4 animate-spin mr-1" aria-hidden />}
              {t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
