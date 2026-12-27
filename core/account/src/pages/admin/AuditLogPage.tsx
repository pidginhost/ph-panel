import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import i18n from "@phpanel/core-shared/i18n";
import type { ColumnDef } from "@tanstack/react-table";
import { auditLogs as auditApi } from "../../lib/api/reseller";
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
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { endOfLocalDay, formatDateTime } from "@phpanel/core-shared/lib/format";

// Every action and resource type the reseller, account, sign-in and
// cPanel import handlers log; a value missing here cannot be filtered for.
const ACTIONS = [
  "create", "update", "delete", "suspend", "activate",
  "login", "logout", "assign", "enable", "disable",
  "impersonate", "impersonate.handoff", "apply", "cancel",
];

const RESOURCE_TYPES = [
  "account", "domain", "subdomain",
  "email_account", "email_forwarder", "app_connection",
  "app_registry", "preference", "session", "profile",
  "plan", "user", "cpanel_migration",
  "database", "database_user", "dns_record", "dns_import", "cron_job", "api_token",
  "app_install", "wordpress_install", "git_repository", "protected_directory",
  "backup_self_restore", "mailbox_messages", "mail_spam_policy",
  "account_php_ini", "account_runtime",
  "domain_custom_ssl", "domain_directory_index", "domain_directory_index_rule",
  "domain_error_page", "domain_hotlink_protection", "domain_ip_rule",
  "domain_php_version", "domain_redirect", "domain_waf_mode",
  "static_revisions",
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

function roleLabel(role: string) {
  if (role === "reseller") return i18n.t("accounts.reseller");
  if (role === "account") return i18n.t("auditLog.customer");
  return role || "-";
}

// A value this build has no name for is shown as the server sent it.
function enumLabel(kind: "action" | "resource", value: string) {
  const key = `auditLog.reseller.${kind}.${value}`;
  return i18n.exists(key) ? i18n.t(key) : value.replace(/_/g, " ");
}

function formatDetails(details: AuditLog["details"]) {
  const pairs = Object.entries(details ?? {}).map(([key, value]) =>
    `${key.replace(/_/g, " ")}: ${typeof value === "string" ? value : JSON.stringify(value)}`);
  return pairs.join(", ") || "-";
}

const columns: ColumnDef<DataTableFeatures, AuditLog>[] = [
  {
    accessorKey: "created_at",
    header: () => i18n.t("auditLog.reseller.time"),
    cell: ({ row }) => (
      <span className="text-xs whitespace-nowrap">{formatDateTime(row.original.created_at, true)}</span>
    ),
  },
  {
    id: "user",
    // A deleted user has no name or address left; the role column still says what they were.
    accessorFn: (log) => log.username || log.user_email || "",
    header: () => i18n.t("auditLog.col.user"),
    cell: ({ getValue }) => <span className="text-xs">{(getValue() as string) || "-"}</span>,
  },
  {
    accessorKey: "role",
    header: () => i18n.t("common.role"),
    cell: ({ row }) => <span className="text-xs">{roleLabel(row.getValue("role") as string)}</span>,
  },
  {
    accessorKey: "action",
    header: () => i18n.t("auditLog.reseller.actionLabel"),
    cell: ({ row }) => (
      <Badge variant={actionVariant[row.original.action] ?? "secondary"} className="text-xs">
        {enumLabel("action", row.original.action)}
      </Badge>
    ),
  },
  {
    accessorKey: "resource_type",
    header: () => i18n.t("auditLog.reseller.resourceLabel"),
    cell: ({ row }) => <span className="text-xs">{enumLabel("resource", row.original.resource_type)}</span>,
  },
  {
    accessorKey: "resource_id",
    header: () => i18n.t("auditLog.reseller.resourceId"),
    cell: ({ row }) => (
      <span className="text-xs font-mono max-w-[12rem] truncate block" title={row.getValue("resource_id") as string}>
        {(row.getValue("resource_id") as string) || "-"}
      </span>
    ),
  },
  {
    accessorKey: "ip_address",
    header: () => i18n.t("auditLog.reseller.ip"),
    cell: ({ row }) => <span className="text-xs">{(row.getValue("ip_address") as string) || "-"}</span>,
  },
  {
    id: "details",
    header: () => i18n.t("auditLog.reseller.details"),
    cell: ({ row }) => (
      <span className="text-xs max-w-[14rem] truncate block" title={row.original.details ? formatDetails(row.original.details) : ""}>
        {formatDetails(row.original.details)}
      </span>
    ),
    enableSorting: false,
  },
];

export function AuditLogPage() {
  const { t } = useTranslation();
  const [logs, setLogs] = useState<AuditLog[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [action, setAction] = useState("");
  const [resourceType, setResourceType] = useState("");
  const [since, setSince] = useState("");
  const [until, setUntil] = useState("");
  const perPage = 25;

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError("");
    const params: Record<string, string | number> = { page };
    if (action) params.action = action;
    if (resourceType) params.resource_type = resourceType;
    // A date input gives a bare day; the filter covers that whole local day.
    if (since) params.since = new Date(`${since}T00:00:00`).toISOString();
    if (until) params.until = endOfLocalDay(until);

    auditApi.list(params as Parameters<typeof auditApi.list>[0]).then((res) => {
      if (!active) return;
      setLogs((res.data as AuditLog[]) || []);
      setTotal(res.meta?.total ?? 0);
    }).catch((err: unknown) => {
      if (active) setError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [page, action, resourceType, since, until, attempt]);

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

      <div className="flex flex-wrap gap-3 mb-4 items-end">
        <div>
          <label htmlFor="audit-action" className="text-xs text-muted-foreground block mb-1">{t("auditLog.reseller.actionLabel")}</label>
          <Select value={action} onValueChange={(v) => { setAction(v === "all" ? "" : v); setPage(1); }}>
            <SelectTrigger id="audit-action" className="w-36">
              <SelectValue placeholder={t("auditLog.reseller.allActions")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("auditLog.reseller.allActions")}</SelectItem>
              {ACTIONS.map((a) => (
                <SelectItem key={a} value={a}>{enumLabel("action", a)}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div>
          <label htmlFor="audit-resource" className="text-xs text-muted-foreground block mb-1">{t("auditLog.reseller.resourceLabel")}</label>
          <Select value={resourceType} onValueChange={(v) => { setResourceType(v === "all" ? "" : v); setPage(1); }}>
            <SelectTrigger id="audit-resource" className="w-40">
              <SelectValue placeholder={t("auditLog.reseller.allResources")} />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("auditLog.reseller.allResources")}</SelectItem>
              {RESOURCE_TYPES.map((rt) => (
                <SelectItem key={rt} value={rt}>{enumLabel("resource", rt)}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div>
          <label htmlFor="audit-since" className="text-xs text-muted-foreground block mb-1">{t("auditLog.reseller.since")}</label>
          <Input id="audit-since" type="date" className="w-36" value={since} onChange={(e) => { setSince(e.target.value); setPage(1); }} />
        </div>
        <div>
          <label htmlFor="audit-until" className="text-xs text-muted-foreground block mb-1">{t("auditLog.reseller.until")}</label>
          <Input id="audit-until" type="date" className="w-36" value={until} onChange={(e) => { setUntil(e.target.value); setPage(1); }} />
        </div>
        <Button variant="ghost" size="sm" onClick={resetFilters}>
          {t("auditLog.reseller.clearFilters")}
        </Button>
      </div>

      {error ? (
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      ) : loading ? (
        <PageLoader />
      ) : (
        <DataTable columns={columns} data={logs} pageSize={perPage} />
      )}

      {!error && totalPages > 1 && (
        <div className="flex items-center justify-between mt-4 text-sm text-muted-foreground">
          <span>{t("auditLog.reseller.pagination", { page, total: totalPages, count: total })}</span>
          <div className="flex gap-1">
            <IconButton tooltip={t("auditLog.previousPage")} variant="outline" size="icon-sm" disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>
              <ChevronLeft className="h-4 w-4" />
            </IconButton>
            <IconButton tooltip={t("auditLog.nextPage")} variant="outline" size="icon-sm" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>
              <ChevronRight className="h-4 w-4" />
            </IconButton>
          </div>
        </div>
      )}
    </div>
  );
}
