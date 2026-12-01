import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { apps as appsApi, type AppCatalog } from "../../lib/api/admin";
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
import { Plus, Pencil, Trash2, AppWindow, RefreshCw } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";

export function AppsPage() {
  const { t } = useTranslation();
  const [rows, setRows] = useState<AppCatalog[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<AppCatalog | null>(null);
  // The dialog still shows its title while it animates closed, so keep the last target for it.
  const [shownDelete, setShownDelete] = useState(deleteTarget);
  if (deleteTarget && deleteTarget !== shownDelete) setShownDelete(deleteTarget);
  const [deleting, setDeleting] = useState(false);
  const [pushing, setPushing] = useState(false);
  const [lastPush, setLastPush] = useState<{ pushed: number; errors: string[] } | null>(null);

  useEffect(() => {
    setLoading(true);
    setLoadError(null);
    appsApi.list().then((r) => {
      setRows((r.data as AppCatalog[]) || []);
      setLoading(false);
    }).catch((err: unknown) => {
      setLoadError(err instanceof Error ? err.message : "");
      setLoading(false);
    });
  }, [loadAttempt]);

  async function handleDelete() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await appsApi.delete(deleteTarget.id);
      setRows((prev) => prev.filter((r) => r.id !== deleteTarget.id));
      toast.success(t("apps.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      // The dialog stays open so the delete can be retried from it.
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setDeleting(false);
    }
  }

  async function handlePush() {
    setPushing(true);
    try {
      const resp = await appsApi.push();
      const result = {
        pushed: resp.data?.pushed ?? resp.data?.succeeded ?? 0,
        errors: resp.data?.errors || [],
      };
      setLastPush(result);
      if (result.errors.length > 0) {
        toast.error(t("apps.pushPartial"));
      } else {
        toast.success(t("apps.pushSuccess"));
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setPushing(false);
    }
  }

  const columns: ColumnDef<DataTableFeatures, AppCatalog>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("common.name")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("name")}</span>,
    },
    {
      accessorKey: "slug",
      header: ({ column }) => <ColumnHeader column={column} title={t("apps.slug")} />,
      cell: ({ row }) => (
        <code className="text-xs text-muted-foreground">{row.getValue("slug")}</code>
      ),
    },
    {
      accessorKey: "version",
      header: ({ column }) => <ColumnHeader column={column} title={t("apps.version")} />,
    },
    {
      accessorKey: "enabled",
      header: t("apps.enabled"),
      cell: ({ row }) => (
        <StatusBadge
          status={row.original.enabled ? "active" : "disabled"}
          label={row.original.enabled ? t("common.yes") : t("common.no")}
          className="text-xs"
        />
      ),
      enableSorting: false,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          <IconButton tooltip={t("common.edit")} asChild>
            <Link to={`/apps/${row.original.id}`}>
              <Pencil className="h-3.5 w-3.5" />
            </Link>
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
        <h2 className="text-2xl font-bold">{t("nav.apps")}</h2>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={handlePush} disabled={pushing}>
            <RefreshCw className="h-4 w-4 mr-1" />
            {pushing ? t("common.loading") : t("apps.push")}
          </Button>
          <Button size="sm" asChild>
            <Link to="/apps/new">
              <Plus className="h-4 w-4 mr-1" />
              {t("apps.newApp")}
            </Link>
          </Button>
        </div>
      </div>

      {lastPush && (
        <div className="mb-4 rounded-md border p-3 text-sm">
          <div className="font-medium">
            {t("apps.lastPush", { count: lastPush.pushed })}
          </div>
          {lastPush.errors.length > 0 && (
            <ul className="mt-2 space-y-1 text-destructive">
              {lastPush.errors.map((err) => (
                <li key={err}>{err}</li>
              ))}
            </ul>
          )}
        </div>
      )}

      {loading ? (
        <PageLoader />
      ) : loadError !== null ? (
        <ErrorBanner
          message={loadError ? `${t("apps.loadFailed")}: ${loadError}` : t("apps.loadFailed")}
          onRetry={() => setLoadAttempt((n) => n + 1)}
        />
      ) : rows.length === 0 ? (
        <EmptyState
          icon={AppWindow}
          title={t("apps.catalogEmptyTitle")}
          description={t("apps.catalogEmptyDescription")}
          action={
            <Button asChild>
              <Link to="/apps/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("apps.newApp")}
              </Link>
            </Button>
          }
        />
      ) : (
        <DataTable columns={columns} data={rows} searchKey="name" searchPlaceholder={t("common.name")} />
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("apps.deleteTitle", { name: shownDelete?.name })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("apps.deleteDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the request ends. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void handleDelete();
              }}
            >
              {t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
