import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { ArrowRight, ArrowRightLeft, Clock3, RefreshCw } from "lucide-react";
import { accountMigrations, type AccountMigration } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { formatDateTime, NO_VALUE } from "@phpanel/core-shared/lib/format";
import { Button } from "@phpanel/ui/components/button";
import { Progress } from "@phpanel/ui/components/progress";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";

function nodeLabel(name: string | undefined, id: string) {
  return name || id.slice(0, 8);
}

const PHASE_ORDER = [
  "validating",
  "suspending",
  "backing_up",
  "moving_panel_pointer",
  "provisioning_destination",
  "restoring_destination",
  "activating_destination",
  "deprovisioning_source",
  "completed",
];

function migrationProgress(row: AccountMigration) {
  if (row.status === "success") return 100;
  const idx = Math.max(0, PHASE_ORDER.indexOf(row.phase));
  if (row.status === "failed") return Math.max(8, Math.round((idx / Math.max(1, PHASE_ORDER.length - 1)) * 100));
  return Math.max(5, Math.round(((idx + 0.35) / Math.max(1, PHASE_ORDER.length)) * 100));
}

export function AccountMigrationsPage() {
  const { t, i18n } = useTranslation();
  const [rows, setRows] = useState<AccountMigration[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState("");

  async function refresh(showSpinner = false) {
    if (showSpinner) setRefreshing(true);
    try {
      setRows(await fetchAllPages((page) => accountMigrations.list({ page })));
      setError("");
    } catch (err) {
      // Rows from the last good load stay on screen under the error.
      setError(err instanceof Error && err.message ? err.message : t("migrations.loadFailed"));
    } finally {
      if (showSpinner) setRefreshing(false);
    }
  }

  useEffect(() => {
    setLoading(true);
    refresh().finally(() => setLoading(false));
  }, []);

  useEffect(() => {
    const id = window.setInterval(() => {
      refresh().catch(() => undefined);
    }, 15000);
    return () => window.clearInterval(id);
  }, []);

  // A phase this build does not know is shown as sent, with spaces.
  const phaseLabel = (phase: string) =>
    i18n.exists(`migrations.phase.${phase}`) ? t(`migrations.phase.${phase}`) : phase.replace(/_/g, " ");

  const columns: ColumnDef<DataTableFeatures, AccountMigration>[] = [
    {
      accessorKey: "started_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("migrations.started")} />,
      cell: ({ row }) => formatDateTime(row.original.started_at),
    },
    {
      accessorKey: "username",
      header: t("migrations.account"),
      cell: ({ row }) => (
        <div className="min-w-0">
          <div className="font-medium">{row.original.username || row.original.account_id.slice(0, 8)}</div>
          <div className="text-xs text-muted-foreground">{row.original.main_domain || row.original.account_id}</div>
        </div>
      ),
    },
    {
      id: "nodes",
      header: t("migrations.nodes"),
      cell: ({ row }) => (
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate">{nodeLabel(row.original.source_node_name, row.original.source_node_id)}</span>
          <ArrowRight className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span className="truncate">{nodeLabel(row.original.dest_node_name, row.original.dest_node_id)}</span>
        </div>
      ),
    },
    {
      accessorKey: "status",
      header: t("migrations.status"),
      cell: ({ row }) => <StatusBadge status={row.original.status} />,
    },
    {
      accessorKey: "phase",
      header: t("migrations.progress"),
      cell: ({ row }) => (
        <div className="min-w-[220px] space-y-1.5">
          <div className="flex items-center justify-between gap-2">
            <span className="truncate text-xs font-medium">{phaseLabel(row.original.phase)}</span>
            <span className="text-xs tabular-nums text-muted-foreground">{migrationProgress(row.original)}%</span>
          </div>
          <Progress value={migrationProgress(row.original)} className="h-1.5" />
          <div className="flex items-center gap-1 text-[11px] text-muted-foreground">
            <Clock3 className="h-3 w-3" />
            {t("migrations.updated", { time: formatDateTime(row.original.updated_at) })}
          </div>
        </div>
      ),
    },
    {
      accessorKey: "backup_id",
      header: t("migrations.backup"),
      cell: ({ row }) =>
        row.original.backup_id ? (
          <code className="text-xs">{row.original.backup_id.slice(0, 8)}</code>
        ) : (
          <span className="text-muted-foreground">{NO_VALUE}</span>
        ),
    },
    {
      accessorKey: "finished_at",
      header: ({ column }) => <ColumnHeader column={column} title={t("migrations.finished")} />,
      cell: ({ row }) => formatDateTime(row.original.finished_at),
    },
    {
      accessorKey: "error",
      header: t("migrations.error"),
      cell: ({ row }) =>
        row.original.error ? (
          <span className="line-clamp-2 text-sm text-destructive" title={row.original.error}>{row.original.error}</span>
        ) : (
          <span className="text-muted-foreground">{NO_VALUE}</span>
        ),
    },
  ];

  if (loading) return <PageLoader />;

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <ArrowRightLeft className="h-5 w-5" />
          <h2 className="text-2xl font-bold">{t("migrations.title")}</h2>
        </div>
        <Button variant="outline" onClick={() => refresh(true)} disabled={refreshing}>
          <RefreshCw className="mr-2 h-4 w-4" />
          {t("common.refresh")}
        </Button>
      </div>

      {error ? <ErrorBanner message={error} onRetry={() => refresh(true)} /> : null}

      {rows.length === 0 && error ? null : rows.length === 0 ? (
        <EmptyState
          icon={ArrowRightLeft}
          title={t("migrations.empty")}
          description={t("migrations.emptyDesc")}
        />
      ) : (
        <DataTable
          columns={columns}
          data={rows}
          searchKey="username"
          searchPlaceholder={t("common.username")}
          keepPage
          facetFilters={[
            { columnKey: "status", label: t("migrations.status"), allLabel: t("migrations.allStatuses"), formatValue: statusLabel },
            { columnKey: "phase", label: t("migrations.phase"), allLabel: t("migrations.allPhases"), formatValue: phaseLabel },
          ]}
        />
      )}
    </div>
  );
}
