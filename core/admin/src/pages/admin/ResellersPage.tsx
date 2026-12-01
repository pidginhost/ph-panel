import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { resellers as resellersApi, users as usersApi } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { startImpersonation } from "@phpanel/core-shared/lib/api/auth";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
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
import { Plus, Pencil, Trash2, UserCheck, Users } from "lucide-react";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";

export function ResellersPage() {
  const { t } = useTranslation();
  const currentUser = useAuthStore((s) => s.user);
  const accessToken = useAuthStore((s) => s.accessToken);
  const refreshToken = useAuthStore((s) => s.refreshToken);
  const prepareImpersonationHandoff = useAuthStore((s) => s.prepareImpersonationHandoff);
  const [list, setList] = useState<User[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<User | null>(null);
  const [deleting, setDeleting] = useState(false);

  async function handleImpersonate(user: User) {
    try {
      const resp = await usersApi.impersonate(user.id);
      if (resp.data) {
        if (currentUser && accessToken && refreshToken) {
          prepareImpersonationHandoff(resp.data.account_url);
        }
        startImpersonation(resp.data.account_url, resp.data.handoff_code);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("impersonate.failed"));
    }
  }

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    fetchAllPages(resellersApi.list, controller.signal).then((rows) => {
      if (!controller.signal.aborted) setList(rows);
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
      await resellersApi.delete(deleteTarget.id);
      setList((prev) => prev.filter((u) => u.id !== deleteTarget.id));
      toast.success(t("resellers.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("resellers.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  }

  const columns: ColumnDef<DataTableFeatures, User>[] = [
    {
      accessorKey: "username",
      header: ({ column }) => <ColumnHeader column={column} title={t("resellers.username")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("username")}</span>,
    },
    {
      accessorKey: "email",
      header: ({ column }) => <ColumnHeader column={column} title={t("resellers.email")} />,
    },
    {
      accessorKey: "display_name",
      header: ({ column }) => <ColumnHeader column={column} title={t("resellers.displayName")} />,
    },
    {
      accessorKey: "status",
      header: t("resellers.status"),
      cell: ({ row }) => <StatusBadge status={row.getValue("status")} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("resellers.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1 justify-end">
          <IconButton tooltip={t("impersonate.action")} onClick={() => handleImpersonate(row.original)}>
            <UserCheck className="h-3.5 w-3.5" />
          </IconButton>
          <IconButton tooltip={t("common.edit")} asChild>
            <Link to={`/resellers/${row.original.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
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
        <h2 className="text-2xl font-bold">{t("resellers.title")}</h2>
        <Button size="sm" asChild>
          <Link to="/resellers/new">
            <Plus className="h-4 w-4 mr-1" />
            {t("resellers.newReseller")}
          </Link>
        </Button>
      </div>

      {error ? (
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      ) : loading ? (
        <PageLoader />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Users}
          title={t("resellers.emptyTitle")}
          description={t("resellers.emptyDescription")}
          action={
            <Button asChild>
              <Link to="/resellers/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("resellers.newReseller")}
              </Link>
            </Button>
          }
        />
      ) : (
        <DataTable columns={columns} data={list} searchKey="username" searchPlaceholder={t("resellers.username")} keepPage />
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("resellers.deleteTitle", { username: deleteTarget?.username })}</AlertDialogTitle>
            <AlertDialogDescription>{t("resellers.deleteDescription")}</AlertDialogDescription>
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
              {deleting ? t("resellers.deleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
