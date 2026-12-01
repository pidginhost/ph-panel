import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { resellerEmails as api } from "../../lib/api/reseller";
import type { EmailAccount } from "@phpanel/core-shared/lib/types";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { formatMB } from "@phpanel/core-shared/lib/format";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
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
      // Search and sort run on the accessor value, so it is the whole address.
      id: "address",
      accessorFn: (r) => r.domain_name ? `${r.local_part}@${r.domain_name}` : r.local_part,
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.address")} />,
      cell: ({ row }) => <span className="font-medium">{row.getValue("address")}</span>,
    },
    {
      accessorKey: "quota_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.quota")} />,
      cell: ({ row }) => formatMB(row.original.quota_mb),
    },
    {
      accessorKey: "used_mb",
      header: ({ column }) => <ColumnHeader column={column} title={t("emailPage.used")} />,
      cell: ({ row }) => formatMB(row.original.used_mb),
    },
    {
      accessorKey: "status",
      header: t("emailPage.status"),
      cell: ({ row }) => <StatusBadge status={row.original.status} className="text-xs" />,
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
        <EmptyState
          icon={Mail}
          title={t("emailPage.noMailboxes")}
          description={t("emailPage.resellerEmptyDescription")}
        />
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="address"
          searchPlaceholder={t("emailPage.address")}
          facetFilters={[
            { columnKey: "status", label: t("emailPage.status"), formatValue: statusLabel },
          ]}
        />
      )}
    </div>
  );
}
