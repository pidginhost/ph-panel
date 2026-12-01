import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import i18n from "@phpanel/core-shared/i18n";
import type { ColumnDef } from "@tanstack/react-table";
import { resellerDomains as api } from "../../lib/api/reseller";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { Badge } from "@phpanel/ui/components/badge";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { Globe } from "lucide-react";

export function DomainsPage() {
  const { t } = useTranslation();
  const [list, setList] = useState<Domain[]>([]);
  const [loading, setLoading] = useState(true);

  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError("");
    fetchAllPages(api.list, controller.signal).then((rows) => {
      if (!controller.signal.aborted) setList(rows);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => { controller.abort(); };
  }, [attempt]);

  // A type this build has no name for is shown as the server sent it.
  const typeLabel = (type: string) => i18n.exists(`domains.typeLabel.${type}`) ? t(`domains.typeLabel.${type}`) : type;

  const columns: ColumnDef<DataTableFeatures, Domain>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("domains.domain")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("name")}</span>,
    },
    {
      accessorKey: "type",
      header: t("domains.type"),
      cell: ({ row }) => (
        <Badge variant="outline" className="text-xs">{typeLabel(row.original.type)}</Badge>
      ),
    },
    {
      accessorKey: "ssl",
      header: t("domains.ssl"),
      cell: ({ row }) => (
        row.original.ssl_enabled
          ? <Badge variant="default" className="text-xs">{t("domains.ssl")}</Badge>
          : <span className="text-xs text-muted-foreground">{NO_VALUE}</span>
      ),
    },
    {
      accessorKey: "status",
      header: t("domains.status"),
      cell: ({ row }) => <StatusBadge status={row.original.status} className="text-xs" />,
    },
    {
      accessorKey: "username",
      header: t("domains.resellerAccount"),
      cell: ({ row }) => (
        <span className="text-xs">{row.original.username || NO_VALUE}</span>
      ),
    },
  ];

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("domains.title")}</h2>
      {error ? (
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      ) : loading ? (
        <PageLoader />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Globe}
          title={t("domains.emptyTitle")}
          description={t("domains.resellerEmptyDescription")}
        />
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="name"
          searchPlaceholder={t("domains.domain")}
          facetFilters={[
            { columnKey: "type", label: t("domains.type"), formatValue: typeLabel },
            { columnKey: "status", label: t("domains.status"), formatValue: statusLabel },
          ]}
        />
      )}
    </div>
  );
}
