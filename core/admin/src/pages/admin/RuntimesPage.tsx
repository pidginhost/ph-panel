import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { runtimes as runtimesApi, type Runtime, type RuntimeMigrationAccount, type RuntimeMigrationResponse } from "../../lib/api/admin";
import { buildRuntimeChoices } from "../../lib/runtime-choices";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Badge } from "@phpanel/ui/components/badge";
import { Label } from "@phpanel/ui/components/label";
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
import { Plus, Pencil, Trash2, Cpu, RefreshCw, ArrowRightLeft } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { apiErrorCode, type ApiError } from "@phpanel/core-shared/lib/api/client";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";

export function RuntimesPage() {
  const { t, i18n } = useTranslation();
  const [rows, setRows] = useState<Runtime[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<Runtime | null>(null);
  // The dialog still shows its title while it animates closed, so keep the last target for it.
  const [shownDelete, setShownDelete] = useState(deleteTarget);
  if (deleteTarget && deleteTarget !== shownDelete) setShownDelete(deleteTarget);
  const [deleting, setDeleting] = useState(false);
  const [migrationTarget, setMigrationTarget] = useState<Runtime | null>(null);
  const [migrationName, setMigrationName] = useState("php");
  const [migrationVersion, setMigrationVersion] = useState("8.5");
  const [migrating, setMigrating] = useState(false);
  const [migrationBlocked, setMigrationBlocked] = useState<RuntimeMigrationAccount[]>([]);
  const [pushing, setPushing] = useState(false);
  const [lastPush, setLastPush] = useState<{ succeeded: number; errors: string[] } | null>(null);

  useEffect(() => {
    setLoading(true);
    setLoadError(null);
    runtimesApi.list().then((r) => {
      setRows((r.data as Runtime[]) || []);
      setLoading(false);
    }).catch((err: unknown) => {
      setLoadError(err instanceof Error ? err.message : "");
      setLoading(false);
    });
  }, [loadAttempt]);

  const runtimeChoices = useMemo(() => buildRuntimeChoices(rows), [rows]);

  // Versions of a runtime that accounts can move to, lowest first.
  function targetVersions(name: string, source: Runtime | null): string[] {
    return (runtimeChoices[name] ?? []).filter((version) => name !== source?.name || version !== source?.version);
  }

  function openMigrationDialog(runtime: Runtime) {
    setMigrationTarget(runtime);
    setMigrationBlocked([]);
    const sameRuntime = targetVersions(runtime.name, runtime);
    const otherRuntime = Object.keys(runtimeChoices).find((name) => name !== runtime.name);
    // Another runtime is a different language, so its version is left for the operator to pick.
    setMigrationName(sameRuntime.length > 0 ? runtime.name : otherRuntime ?? runtime.name);
    setMigrationVersion(sameRuntime.at(-1) ?? "");
  }

  async function handleDelete() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await runtimesApi.delete(deleteTarget.id);
      setRows((prev) => prev.filter((r) => r.id !== deleteTarget.id));
      toast.success(t("runtimes.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      // The dialog stays open: the operator moves the accounts and domains, then retries.
      if (apiErrorCode(err) === "runtime_in_use") {
        toast.error(t("runtimes.inUse"));
      } else {
        toast.error(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setDeleting(false);
    }
  }

  async function handleMigrate() {
    if (!migrationTarget || !migrationName || !migrationVersion) return;
    const request = { target_name: migrationName, target_version: migrationVersion, mode: "all" as const };
    setMigrating(true);
    try {
      // Preview the move before applying it. Account placement can still change between calls.
      const preview = await runtimesApi.migrate(migrationTarget.id, { ...request, dry_run: true });
      const blocked = preview.data?.blocked ?? [];
      setMigrationBlocked(blocked);
      if (blocked.length > 0) return;
      const resp = await runtimesApi.migrate(migrationTarget.id, request);
      toast.success(
        t("runtimes.migratedAccounts", { count: resp.data?.migrated ?? 0 }),
      );
      setMigrationTarget(null);
    } catch (err) {
      if (apiErrorCode(err) === "runtime_migration_blocked") {
        const result = (err as ApiError).data as RuntimeMigrationResponse | undefined;
        if (Array.isArray(result?.blocked) && result.blocked.length > 0) {
          setMigrationBlocked(result.blocked);
          return;
        }
      }
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setMigrating(false);
    }
  }

  async function handlePush() {
    setPushing(true);
    try {
      const resp = await runtimesApi.push();
      const result = {
        succeeded: resp.data?.succeeded || 0,
        errors: resp.data?.errors || [],
      };
      setLastPush(result);
      if (result.errors.length > 0) {
        toast.error(t("runtimes.pushPartial"));
      } else {
        toast.success(t("runtimes.pushSuccess"));
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setPushing(false);
    }
  }

  const columns: ColumnDef<DataTableFeatures, Runtime>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("common.name")} />,
      cell: ({ row }) => (
        <span className="font-medium inline-flex items-center gap-2">
          {row.getValue("name")}
          {row.original.built_in && (
            <Badge variant="outline" className="text-xs font-normal text-muted-foreground">
              {t("runtimes.builtIn")}
            </Badge>
          )}
        </span>
      ),
    },
    {
      accessorKey: "version",
      header: ({ column }) => <ColumnHeader column={column} title={t("runtimes.version")} />,
    },
    {
      accessorKey: "binary",
      header: t("runtimes.binary"),
      cell: ({ row }) => (
        <code className="text-xs text-muted-foreground">{row.getValue("binary") || NO_VALUE}</code>
      ),
      enableSorting: false,
    },
    {
      accessorKey: "nsjail_profile",
      header: t("runtimes.nsjailProfile"),
      cell: ({ row }) => row.getValue("nsjail_profile") || NO_VALUE,
      enableSorting: false,
    },
    {
      id: "scope",
      header: t("runtimes.scope"),
      cell: ({ row }) => {
        const scope = row.original.scope ?? [];
        if (scope.length === 0) {
          return <span className="text-xs text-muted-foreground">{t("runtimes.fleetWide")}</span>;
        }
        return (
          <div className="flex flex-wrap gap-1">
            {scope.map((s) => (
              <Badge key={s} variant="secondary" className="text-xs">{s}</Badge>
            ))}
          </div>
        );
      },
      enableSorting: false,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common.actions")}</span>,
      cell: ({ row }) =>
        // Built-in runtimes are read-only (synthesized, zero id): the agent
        // ships them embedded, so there is nothing to edit, migrate, or
        // delete in the panel catalog.
        row.original.built_in ? (
          <div className="flex justify-end">
            <span className="text-xs text-muted-foreground">{t("runtimes.builtIn")}</span>
          </div>
        ) : (
          <div className="flex gap-1 justify-end">
            <IconButton tooltip={t("common.edit")} asChild>
              <Link to={`/runtimes/${row.original.id}`}>
                <Pencil className="h-3.5 w-3.5" />
              </Link>
            </IconButton>
            <IconButton tooltip={t("runtimes.migrateAccounts")} onClick={() => openMigrationDialog(row.original)}>
              <ArrowRightLeft className="h-3.5 w-3.5" />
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
        <h2 className="text-2xl font-bold">{t("nav.runtimes")}</h2>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={handlePush} disabled={pushing}>
            <RefreshCw className="h-4 w-4 mr-1" />
            {pushing ? t("common.loading") : t("runtimes.push")}
          </Button>
          <Button size="sm" asChild>
            <Link to="/runtimes/new">
              <Plus className="h-4 w-4 mr-1" />
              {t("runtimes.newRuntime")}
            </Link>
          </Button>
        </div>
      </div>

      {lastPush && (
        <div className="mb-4 rounded-md border p-3 text-sm">
          <div className="font-medium">
            {t("runtimes.lastPush", { count: lastPush.succeeded })}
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
          message={loadError ? `${t("runtimes.loadFailed")}: ${loadError}` : t("runtimes.loadFailed")}
          onRetry={() => setLoadAttempt((n) => n + 1)}
        />
      ) : rows.length === 0 ? (
        <EmptyState
          icon={Cpu}
          title={t("runtimes.emptyTitle")}
          description={t("runtimes.emptyDescription")}
          action={
            <Button asChild>
              <Link to="/runtimes/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("runtimes.newRuntime")}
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
              {t("runtimes.deleteTitle", { name: shownDelete?.name, version: shownDelete?.version })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("runtimes.deleteDescription")}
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

      <AlertDialog open={!!migrationTarget} onOpenChange={(open) => !open && !migrating && setMigrationTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("runtimes.migrateTitle", { name: migrationTarget?.name, version: migrationTarget?.version })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("runtimes.migrateDescription")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <div className="grid grid-cols-2 gap-3 py-2">
            <div className="space-y-1.5">
              <Label htmlFor="migration-name">{t("runtimes.migrateTargetName")}</Label>
              <Select
                value={migrationName}
                onValueChange={(value) => {
                  setMigrationName(value);
                  setMigrationVersion(targetVersions(value, migrationTarget).at(-1) ?? "");
                  setMigrationBlocked([]);
                }}
              >
                <SelectTrigger id="migration-name">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {Object.keys(runtimeChoices).map((name) => (
                    <SelectItem key={name} value={name}>
                      {name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="migration-version">{t("runtimes.migrateTargetVersion")}</Label>
              <Select
                value={migrationVersion}
                onValueChange={(value) => {
                  setMigrationVersion(value);
                  setMigrationBlocked([]);
                }}
              >
                <SelectTrigger id="migration-version">
                  <SelectValue placeholder={t("runtimes.migratePickVersion")} />
                </SelectTrigger>
                <SelectContent>
                  {targetVersions(migrationName, migrationTarget).map((version) => (
                    <SelectItem key={version} value={version}>
                      {version}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          {migrationBlocked.length > 0 && (
            <div role="alert" className="rounded-md border border-destructive bg-destructive/10 p-3 text-sm text-destructive">
              <p>
                {t("runtimes.migrateBlocked", {
                  count: migrationBlocked.length,
                  name: migrationName,
                  version: migrationVersion,
                })}
              </p>
              <ul className="mt-2 max-h-40 space-y-1 overflow-y-auto">
                {migrationBlocked.map((account) => (
                  <li key={account.id}>
                    <span className="font-medium">{account.username}</span>
                    {account.node_name ? ` (${account.node_name})` : ""}:{" "}
                    {/* A reason this build does not know is shown as sent. */}
                    {i18n.exists(`runtimes.blockReason.${account.block_reason}`)
                      ? t(`runtimes.blockReason.${account.block_reason}`)
                      : account.block_reason}
                  </li>
                ))}
              </ul>
            </div>
          )}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={migrating}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the migration ends. */}
            <AlertDialogAction
              disabled={migrating || !migrationVersion}
              onClick={(e) => {
                e.preventDefault();
                void handleMigrate();
              }}
            >
              {migrating ? t("common.loading") : t("runtimes.migrate")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
