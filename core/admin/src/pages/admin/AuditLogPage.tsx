import { useEffect, useMemo, useRef, useState, useCallback } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { auditLogs as auditApi } from "../../lib/api/admin";
import type { AuditLog } from "@phpanel/core-shared/lib/types";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Input } from "@phpanel/ui/components/input";
import { ChevronLeft, ChevronRight } from "lucide-react";
import {
  Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle,
} from "@phpanel/ui/components/sheet";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { endOfLocalDay, formatDateTime } from "@phpanel/core-shared/lib/format";
import i18n from "@phpanel/core-shared/i18n";

// Every action and resource type the core passes to its audit logger.
// The API matches both exactly, so one missing here cannot be filtered.
const ACTIONS = [
  "create", "update", "delete", "suspend", "activate",
  "login", "logout", "assign", "enable", "disable",
  "service.deploy.open", "service.release.delete", "service.release.activate", "service.token.create", "service.token.delete",
  "service.site.put", "service.site.name", "service.site.delete", "service.ensure", "service.limits", "service.suspend", "service.activate", "service.remove", "service.transfer",
  "service.revisions.on", "service.revisions.off",
  "impersonate", "impersonate.handoff", "apply", "cancel",
];

const RESOURCE_TYPES = [
  "service_client", "service_account", "service_credential", "2fa", "account", "account_migration", "account_php_ini", "account_runtime",
  "alert", "alert_channel", "api_token", "app", "app_connection", "app_install",
  "app_push", "app_registry", "backup", "backup_config", "backup_restore",
  "backup_run_now", "backup_self_restore", "bootstrap", "bootstrap_token",
  "cpanel_migration", "cron_job", "csm_block", "database", "database_user",
  "db_cluster", "db_cluster_bootstrap", "db_cluster_migration", "dns_caa_issuers", "dns_import",
  "dns_nameserver_apply", "dns_nameserver_stage", "dns_nameservers", "dns_record", "dns_zone",
  "domain", "domain_custom_ssl", "domain_directory_index",
  "domain_directory_index_rule", "domain_error_page", "domain_hotlink_protection",
  "domain_ip_rule", "domain_php_version", "domain_redirect", "domain_waf_mode",
  "email_account", "email_forwarder", "git_repository", "install_command",
  "mail_queue", "mail_spam_policy", "mailbox_messages", "node", "node_labels",
  "node_provision_retry", "node_ptr", "node_service", "orphan", "plan",
  "preference", "profile", "protected_directory", "provider", "reseller",
  "reseller_whitelabel", "restore_overwrite", "restore_staging", "runtime",
  "runtime_migration", "runtime_push", "session", "static_revisions", "subdomain", "user",
  "wordpress_install",
];

const actionVariant: Record<string, "default" | "secondary" | "destructive" | "outline"> = {
  create: "default",
  update: "secondary",
  delete: "destructive",
  suspend: "destructive",
  activate: "default",
  login: "outline",
  logout: "outline",
  assign: "secondary",
  enable: "default",
  disable: "secondary",
};

// A value this build has no text for is shown as the API sent it.
function enumLabel(t: TFunction, prefix: string, value: string): string {
  const key = `${prefix}.${value}`;
  return i18n.exists(key) ? t(key) : value.replace(/_/g, " ");
}

const buildColumns = (
  t: TFunction,
  onView: (log: AuditLog) => void,
): ColumnDef<DataTableFeatures, AuditLog>[] => [
  {
    accessorKey: "created_at",
    header: t("auditLog.col.time"),
    cell: ({ row }) => (
      <span className="text-xs whitespace-nowrap">
        {formatDateTime(row.getValue("created_at") as string, true)}
      </span>
    ),
  },
  {
    id: "user",
    // A deleted user has no name or address left; the ID still tells actors apart.
    accessorFn: (log) => log.username || log.user_email || log.user_id || "",
    header: t("auditLog.col.user"),
    cell: ({ row, getValue }) => (
      <span className="flex items-center gap-2 text-xs">
        <span className="max-w-[16rem] truncate" title={row.original.user_email || (getValue() as string)}>{(getValue() as string) || "-"}</span>
        <Badge variant="outline" className="text-xs">
          {row.original.role ? enumLabel(t, "topbar.role", row.original.role) : "-"}
          {row.original.actor_credential_id && <span className="block font-mono">{row.original.actor_type} · {row.original.actor_credential_id}</span>}
          {row.original.on_behalf_of && <span className="block">{row.original.on_behalf_of}</span>}
        </Badge>
      </span>
    ),
  },
  {
    accessorKey: "action",
    header: t("auditLog.col.action"),
    cell: ({ row }) => (
      <Badge variant={actionVariant[row.getValue("action") as string] ?? "secondary"} className="text-xs">
        {enumLabel(t, "auditLog.action", row.getValue("action") as string)}
      </Badge>
    ),
  },
  {
    accessorKey: "resource_type",
    header: t("auditLog.col.resource"),
    cell: ({ row }) => (
      <span className="text-xs">{enumLabel(t, "auditLog.resource", row.getValue("resource_type") as string)}</span>
    ),
  },
  {
    accessorKey: "resource_id",
    header: t("auditLog.col.resourceId"),
    cell: ({ row }) => (
      <span className="text-xs font-mono max-w-[12rem] truncate block" title={row.getValue("resource_id") as string}>
        {(row.getValue("resource_id") as string) || "-"}
      </span>
    ),
  },
  {
    accessorKey: "ip_address",
    header: t("auditLog.col.ip"),
    cell: ({ row }) => <span className="text-xs">{(row.getValue("ip_address") as string) || "-"}</span>,
  },
  {
    id: "details",
    header: t("auditLog.col.details"),
    cell: ({ row }) => (
      <span className="flex items-center gap-2 text-xs">
        <span className="max-w-[14rem] truncate">
          {row.original.details ? JSON.stringify(row.original.details) : "-"}
        </span>
        <Button variant="ghost" size="sm" onClick={() => onView(row.original)}>{t("auditLog.view")}</Button>
      </span>
    ),
    enableSorting: false,
  },
];

export function AuditLogPage() {
  const { t } = useTranslation();
  const [logs, setLogs] = useState<AuditLog[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [selected, setSelected] = useState<AuditLog | null>(null);
  const latest = useRef(0);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [action, setAction] = useState("");
  const [resourceType, setResourceType] = useState("");
  const [since, setSince] = useState("");
  const [until, setUntil] = useState("");
  const perPage = 25;

  const columns = useMemo(() => buildColumns(t, setSelected), [t]);
  // Sorted by the text the operator reads, not by the internal name.
  const resourceOptions = useMemo(
    () =>
      RESOURCE_TYPES.map((value) => ({ value, label: enumLabel(t, "auditLog.resource", value) }))
        .sort((a, b) => a.label.localeCompare(b.label, i18n.language)),
    [t],
  );

  // Only the newest request may write, so a slow answer cannot replace a fresher one.
  const fetchLogs = useCallback(async () => {
    const request = ++latest.current;
    setLoading(true);
    setError(null);
    const params: Record<string, string | number> = { page };
    if (action) params.action = action;
    if (resourceType) params.resource_type = resourceType;
    // A date with a time and no zone parses as local time, so each bound covers the day the operator picked.
    if (since) params.since = new Date(`${since}T00:00:00`).toISOString();
    if (until) params.until = endOfLocalDay(until);

    try {
      const res = await auditApi.list(params as Parameters<typeof auditApi.list>[0]);
      if (latest.current !== request) return;
      setLogs((res.data as AuditLog[]) || []);
      setTotal(res.meta?.total ?? 0);
    } catch (e) {
      if (latest.current !== request) return;
      setError(e instanceof Error && e.message ? e.message : t("common.loadFailed"));
    }
    setLoading(false);
  }, [page, action, resourceType, since, until, t]);

  useEffect(() => {
    fetchLogs();
  }, [fetchLogs]);

  function resetFilters() {
    setAction("");
    setResourceType("");
    setSince("");
    setUntil("");
    setPage(1);
  }

  const totalPages = Math.ceil(total / perPage);

  return (
    <div>
      <h2 className="text-2xl font-bold mb-4">{t("nav.auditLog")}</h2>

      {/* Filters */}
      <div className="flex flex-wrap gap-3 mb-4 items-end">
        <div>
          <label htmlFor="audit-action" className="text-xs text-muted-foreground block mb-1">{t("auditLog.col.action")}</label>
          <Select value={action} onValueChange={(v) => { setAction(v === "all" ? "" : v); setPage(1); }}>
            <SelectTrigger id="audit-action" className="w-36">
              <SelectValue placeholder={t("auditLog.allActions")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("auditLog.allActions")}</SelectItem>
              {ACTIONS.map((a) => (
                <SelectItem key={a} value={a}>{enumLabel(t, "auditLog.action", a)}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div>
          <label htmlFor="audit-resource" className="text-xs text-muted-foreground block mb-1">{t("auditLog.col.resource")}</label>
          <Select value={resourceType} onValueChange={(v) => { setResourceType(v === "all" ? "" : v); setPage(1); }}>
            <SelectTrigger id="audit-resource" className="w-40">
              <SelectValue placeholder={t("auditLog.allResources")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("auditLog.allResources")}</SelectItem>
              {resourceOptions.map(({ value, label }) => (
                <SelectItem key={value} value={value}>{label}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div>
          <label htmlFor="audit-since" className="text-xs text-muted-foreground block mb-1">{t("auditLog.since")}</label>
          <Input id="audit-since" type="date" className="w-36" value={since} onChange={(e) => { setSince(e.target.value); setPage(1); }} />
        </div>
        <div>
          <label htmlFor="audit-until" className="text-xs text-muted-foreground block mb-1">{t("auditLog.until")}</label>
          <Input id="audit-until" type="date" className="w-36" value={until} onChange={(e) => { setUntil(e.target.value); setPage(1); }} />
        </div>
        <Button variant="ghost" size="sm" onClick={resetFilters}>
          {t("auditLog.clear")}
        </Button>
      </div>

      {error ? (
        <ErrorBanner message={error} onRetry={fetchLogs} />
      ) : loading ? (
        <PageLoader />
      ) : (
        <DataTable columns={columns} data={logs} pageSize={perPage} />
      )}

      {/* Server-side pagination */}
      {totalPages > 1 && (
        <div className="flex items-center justify-between mt-4 text-sm text-muted-foreground">
          <span>{t("auditLog.pagination", { page, pages: totalPages, count: total })}</span>
          <div className="flex gap-1">
            <Button variant="outline" size="icon-sm" aria-label={t("auditLog.prevPage")} disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>
              <ChevronLeft className="h-4 w-4" />
            </Button>
            <Button variant="outline" size="icon-sm" aria-label={t("auditLog.nextPage")} disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>
              <ChevronRight className="h-4 w-4" />
            </Button>
          </div>
        </div>
      )}

      <Sheet open={!!selected} onOpenChange={(open) => !open && setSelected(null)}>
        <SheetContent className="w-full sm:max-w-xl overflow-y-auto">
          {selected ? (
            <>
              <SheetHeader>
                <SheetTitle>{t("auditLog.entryTitle")}</SheetTitle>
                <SheetDescription>{formatDateTime(selected.created_at, true)}</SheetDescription>
              </SheetHeader>
              <pre className="mx-4 mb-4 overflow-x-auto rounded bg-muted p-2 text-xs">
                {JSON.stringify(selected, null, 2)}
              </pre>
            </>
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}
