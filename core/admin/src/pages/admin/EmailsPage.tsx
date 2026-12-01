import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { emails as api } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { formatMB } from "@phpanel/core-shared/lib/format";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { Mail } from "lucide-react";

export function EmailsPage() {
  const { t } = useTranslation();
  const [list, setList] = useState<EmailAccount[]>([]);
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

  const columns: ColumnDef<DataTableFeatures, EmailAccount>[] = [
    {
      id: "address",
      accessorFn: (row) => (row.domain_name ? `${row.local_part}@${row.domain_name}` : row.local_part),
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.address")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("address") as string}</span>,
    },
    {
      accessorKey: "quota_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.quota")} />,
      cell: ({ row }) => formatMB(row.getValue("quota_mb")),
    },
    {
      accessorKey: "used_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.used")} />,
      cell: ({ row }) => formatMB(row.getValue("used_mb")),
    },
    {
      accessorKey: "status",
      header: t("emailPage.status"),
      cell: ({ row }) => <StatusBadge status={row.getValue("status")} className="text-xs" />,
      filterFn: "equalsString",
    },
  ];

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("emailPage.title")}</h2>
      {error ? (
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      ) : loading ? (
        <PageLoader />
      ) : list.length === 0 ? (
        <EmptyState icon={Mail} title={t("email.emptyTitle")} description={t("email.emptyDescriptionAdmin")} />
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="address"
          searchPlaceholder={t("emailPage.searchAddresses")}
          facetFilters={[
            { columnKey: "status", label: t("emailPage.status"), allLabel: t("emailPage.allStatuses"), formatValue: statusLabel },
          ]}
        />
      )}
    </div>
  );
}
