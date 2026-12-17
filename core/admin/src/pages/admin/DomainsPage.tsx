import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import type { ColumnDef } from "@tanstack/react-table";
import { domains as api } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { Globe } from "lucide-react";

export function DomainsPage() {
  const { t, i18n } = useTranslation();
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

  const [verifying, setVerifying] = useState("");

  async function verifyOwnership(d: Domain) {
    setVerifying(d.id);
    try {
      const r = await api.verifyOwnership(d.id);
      if (r.data) {
        const updated = r.data;
        setList((rows) => rows.map((row) => (row.id === updated.id ? { ...row, ...updated } : row)));
        toast.success(t("domains.ownershipVerified", { name: d.name }));
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setVerifying("");
    }
  }

  // A verification method this build does not know is shown as sent.
  const viaLabel = (via: string) => (i18n.exists(`domains.ownershipVia.${via}`) ? t(`domains.ownershipVia.${via}`) : via);

  // A type this build does not know is shown as sent.
  const typeLabel = (type: string) => (i18n.exists(`domains.typeLabel.${type}`) ? t(`domains.typeLabel.${type}`) : type);

  const columns: ColumnDef<DataTableFeatures, Domain>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("domains.domain")} />,
      cell: ({ row }) => (
        <Link to={`/domains/${row.original.id}`} className="font-medium text-primary hover:underline">
          {row.getValue("name")}
        </Link>
      ),
    },
    {
      accessorKey: "type",
      header: t("domains.type"),
      cell: ({ row }) => (
        <Badge variant="outline" className="text-xs">{typeLabel(row.getValue("type"))}</Badge>
      ),
      filterFn: "equalsString",
    },
    {
      accessorKey: "ssl",
      header: t("domains.ssl"),
      cell: ({ row }) => {
        const d = row.original;
        if (!d.ssl_enabled) return <span className="text-xs text-muted-foreground">{NO_VALUE}</span>;
        if (!d.ssl_expires_at) return <Badge variant="secondary" className="text-xs">{t("domains.sslPending")}</Badge>;
        const ms = new Date(d.ssl_expires_at).getTime() - Date.now();
        const days = Math.floor(ms / (24 * 60 * 60 * 1000));
        if (days < 0) return <Badge variant="destructive" className="text-xs">{t("domains.sslExpired")}</Badge>;
        if (days < 7) return <Badge variant="destructive" className="text-xs">{t("domains.sslExpiringDays", { count: days })}</Badge>;
        return <Badge variant="default" className="text-xs">{t("domains.sslExpiringDays", { count: days })}</Badge>;
      },
    },
    {
      accessorKey: "status",
      header: t("domains.status"),
      cell: ({ row }) => <StatusBadge status={row.getValue("status")} className="text-xs" />,
      filterFn: "equalsString",
    },
    {
      id: "ownership",
      header: t("domains.ownership"),
      cell: ({ row }) => {
        const d = row.original;
        if (d.ownership_verified_at) {
          return <span className="text-xs">{viaLabel(d.ownership_verified_via ?? "")}</span>;
        }
        return (
          <span className="flex items-center gap-2">
            <Badge variant="secondary" className="text-xs">{t("domains.ownershipUnverified")}</Badge>
            <Button
              size="sm"
              variant="outline"
              aria-label={t("domains.verifyOwnershipAria", { name: d.name })}
              disabled={verifying === d.id}
              onClick={() => void verifyOwnership(d)}
            >
              {t("domains.verifyOwnership")}
            </Button>
          </span>
        );
      },
    },
    {
      accessorKey: "username",
      header: t("domains.account"),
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
        <EmptyState icon={Globe} title={t("domains.emptyTitle")} description={t("domains.emptyDescriptionAdmin")} />
      ) : (
        <DataTable
          columns={columns}
          data={list}
          searchKey="name"
          searchPlaceholder={t("domains.domain")}
          facetFilters={[
            { columnKey: "type", label: t("domains.type"), allLabel: t("domains.allTypes"), formatValue: typeLabel },
            { columnKey: "status", label: t("domains.status"), allLabel: t("domains.allStatuses"), formatValue: statusLabel },
          ]}
        />
      )}
    </div>
  );
}
