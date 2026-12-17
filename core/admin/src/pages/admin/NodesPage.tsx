import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import type { ColumnDef } from "@tanstack/react-table";
import { nodes as nodesApi } from "../../lib/api/admin";
import { apiErrorCode, fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";
import type { Node } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Badge } from "@phpanel/ui/components/badge";
import {
  Tooltip,
  TooltipTrigger,
  TooltipContent,
} from "@phpanel/ui/components/tooltip";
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
import { Plus, Pencil, Trash2, Globe, Mail, AppWindow, Database, Container, Server, Cloud, RefreshCw, Network } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { DataTable, type DataTableFeatures } from "@phpanel/core-shared/components/ui/data-table";
import { ColumnHeader } from "@phpanel/core-shared/components/ui/column-header";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";

type NodeWithCount = Node & { account_count: number };

function CapabilityIcon({ enabled, icon: Icon, label }: { enabled: boolean; icon: typeof Globe; label: string }) {
  if (!enabled) return null;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span
          role="img"
          aria-label={label}
          tabIndex={0}
          className="inline-flex items-center justify-center h-6 w-6 rounded bg-muted text-muted-foreground hover:text-foreground transition-colors"
        >
          <Icon className="h-3.5 w-3.5" />
        </span>
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  );
}

// Refusals of a node action that have no errors.* text get this page's wording.
function nodeErrorText(err: unknown, fallback: string): string {
  const key = `nodes.errors.${apiErrorCode(err)}`;
  if (i18n.exists(key)) return i18n.t(key);
  return err instanceof Error ? err.message : fallback;
}

export function NodesPage() {
  const { t } = useTranslation();
  const [nodeList, setNodeList] = useState<NodeWithCount[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [deleteTarget, setDeleteTarget] = useState<NodeWithCount | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [retryingId, setRetryingId] = useState("");

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | null = null;
    setLoading(true);
    setError("");
    async function refresh() {
      try {
        const list = await fetchAllPages(nodesApi.list, controller.signal);
        if (controller.signal.aborted) return;
        setNodeList(list);
        // Provisioning can take minutes; keep its status current.
        const inFlight = list.some(
          (n) => n.provision_state && n.provision_state !== "ready" && n.provision_state !== "error",
        );
        if (inFlight) timer = setTimeout(refresh, 5000);
      } catch (err) {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
      } finally {
        if (!controller.signal.aborted) setLoading(false);
      }
    }
    void refresh();
    return () => {
      controller.abort();
      if (timer) clearTimeout(timer);
    };
  }, [attempt]);

  async function handleDelete() {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await nodesApi.delete(deleteTarget.id);
      setNodeList((prev) => prev.filter((n) => n.id !== deleteTarget.id));
      toast.success(t("nodes.deleted"));
      setDeleteTarget(null);
    } catch (err) {
      toast.error(nodeErrorText(err, t("nodes.deleteFailed")));
    } finally {
      setDeleting(false);
    }
  }

  const provisionLabels: Record<string, string> = {
    pending: t("nodes.provisionPending"),
    creating: t("nodes.provisionCreating"),
    cloud_init: t("nodes.provisionCloudInit"),
    registering: t("nodes.provisionRegistering"),
    error: t("nodes.provisionError"),
  };

  async function handleRetry(node: NodeWithCount) {
    setRetryingId(node.id);
    try {
      await nodesApi.retryProvision(node.id);
      toast.success(t("nodes.provisionRetryQueued"));
      // The node left the error state; reload and resume status polling.
      setAttempt((n) => n + 1);
    } catch (err) {
      toast.error(nodeErrorText(err, t("nodes.provisionRetryFailed")));
    } finally {
      setRetryingId("");
    }
  }

  async function handlePTR(node: NodeWithCount) {
    try {
      const r = await nodesApi.setPTR(node.id);
      toast.success(
        t("nodes.ptrUpdated", {
          ip: r.data?.ip,
          hostname: r.data?.hostname,
        }),
      );
    } catch (err) {
      toast.error(nodeErrorText(err, t("nodes.ptrFailed")));
    }
  }

  const columns: ColumnDef<DataTableFeatures, NodeWithCount>[] = [
    {
      accessorKey: "name",
      header: ({ column }) => <ColumnHeader column={column} title={t("nodes.name")} />,
      cell: ({ row }) => (
        <span className="font-medium">{row.getValue("name") || <span className="text-muted-foreground italic">{t("nodes.unnamed")}</span>}</span>
      ),
    },
    {
      accessorKey: "hostname",
      header: ({ column }) => <ColumnHeader column={column} title={t("nodes.hostname")} />,
      cell: ({ row }) => (
        <span className="text-xs font-mono">{row.getValue("hostname") || NO_VALUE}</span>
      ),
    },
    {
      accessorKey: "node_type",
      header: t("nodes.type"),
      cell: ({ row }) => (
        <Badge variant="outline" className="text-xs">
          {row.original.node_type === "static" ? t("nodeForm.nodeTypeStatic") : row.original.node_type === "dns_only" ? t("nodeForm.nodeTypeDnsOnly") : t("nodeForm.nodeTypeHosting")}
        </Badge>
      ),
      filterFn: "equals",
    },
    {
      id: "capabilities",
      header: t("nodes.capabilities"),
      cell: ({ row }) => {
        const n = row.original;
        const hasCap = n.dns_enabled || n.mail_enabled || n.apps_enabled || n.mysql_enabled || n.postgresql_enabled || n.redis_enabled;
        if (!hasCap) return <span className="text-xs text-muted-foreground">{NO_VALUE}</span>;
        return (
          <div className="flex gap-1">
            <CapabilityIcon enabled={n.dns_enabled} icon={Globe} label={t("nodeForm.dnsEnabled")} />
            <CapabilityIcon enabled={n.mail_enabled} icon={Mail} label={t("nodeForm.mailEnabled")} />
            <CapabilityIcon enabled={n.apps_enabled} icon={AppWindow} label={t("nodeForm.appsEnabled")} />
            <CapabilityIcon enabled={n.mysql_enabled} icon={Database} label={t("nodeForm.mysqlEnabled")} />
            <CapabilityIcon enabled={n.postgresql_enabled} icon={Database} label={t("nodeForm.postgresqlEnabled")} />
            <CapabilityIcon enabled={n.redis_enabled} icon={Container} label={t("nodeForm.redisEnabled")} />
          </div>
        );
      },
      enableSorting: false,
    },
    {
      accessorKey: "status",
      header: t("nodes.status"),
      cell: ({ row }) => {
        const node = row.original;
        const ps = node.provision_state;
        const showProvision = ps && ps !== "ready";
        return (
          <div className="flex items-center gap-1">
            <StatusBadge status={node.status} className="text-xs" />
            {showProvision && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <span tabIndex={0} className="inline-flex rounded">
                    {/* Shared colours: a failed or waiting step keeps its own, a running step reads as in progress. */}
                    <StatusBadge
                      status={ps === "error" || ps === "pending" ? ps : "provisioning"}
                      label={provisionLabels[ps] ?? statusLabel(ps)}
                      className="text-xs"
                    />
                  </span>
                </TooltipTrigger>
                <TooltipContent>
                  {node.provision_error ? node.provision_error : t("nodes.provisionInProgress")}
                </TooltipContent>
              </Tooltip>
            )}
            {node.provider_id && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <span
                    role="img"
                    aria-label={t("nodes.providerNode")}
                    tabIndex={0}
                    className="inline-flex items-center justify-center h-5 w-5 rounded text-muted-foreground"
                  >
                    <Cloud className="h-3 w-3" />
                  </span>
                </TooltipTrigger>
                <TooltipContent>{t("nodes.providerNode")}</TooltipContent>
              </Tooltip>
            )}
          </div>
        );
      },
    },
    {
      accessorKey: "account_count",
      header: ({ column }) => <ColumnHeader column={column} title={t("nodes.accounts")} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("nodes.actions")}</span>,
      cell: ({ row }) => {
        const node = row.original;
        const inFlight = node.provision_state && node.provision_state !== "ready";
        const isError = node.provision_state === "error";
        return (
          <div className="flex gap-1 justify-end">
            {isError && (
              <IconButton
                tooltip={t("nodes.provisionRetry")}
                onClick={() => handleRetry(node)}
                disabled={retryingId === node.id || loading}
              >
                <RefreshCw className="h-3.5 w-3.5" />
              </IconButton>
            )}
            {node.provider_id && node.ip_address && !inFlight && (
              <IconButton
                tooltip={t("nodes.setPTR")}
                onClick={() => handlePTR(node)}
              >
                <Network className="h-3.5 w-3.5" />
              </IconButton>
            )}
            <IconButton tooltip={t("common.edit")} asChild>
              <Link to={`/nodes/${node.id}`}><Pencil className="h-3.5 w-3.5" /></Link>
            </IconButton>
            <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget(node)}>
              <Trash2 className="h-3.5 w-3.5" />
            </IconButton>
          </div>
        );
      },
      enableSorting: false,
    },
  ];

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("nodes.title")}</h2>
        <div className="flex gap-2">
          <Button size="sm" variant="outline" asChild>
            <Link to="/providers">
              <Cloud className="h-4 w-4 mr-1" />
              {t("nodes.fromProvider")}
            </Link>
          </Button>
          <Button size="sm" asChild>
            <Link to="/nodes/new">
              <Plus className="h-4 w-4 mr-1" />
              {t("nodes.newNode")}
            </Link>
          </Button>
        </div>
      </div>

      {error && <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />}
      {error && nodeList.length === 0 ? null : loading && nodeList.length === 0 ? (
        <PageLoader />
      ) : nodeList.length === 0 ? (
        <EmptyState
          icon={Server}
          title={t("nodes.emptyTitle")}
          description={t("nodes.emptyDescription")}
          action={
            <Button asChild>
              <Link to="/nodes/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("nodes.newNode")}
              </Link>
            </Button>
          }
        />
      ) : (
        <DataTable
          columns={columns}
          data={nodeList}
          searchKey="name"
          searchPlaceholder={t("nodes.name")}
          facetFilters={[{
            columnKey: "node_type",
            label: t("nodes.type"),
            allLabel: t("nodes.allTypes"),
            formatValue: (v) => (v === "static" ? t("nodeForm.nodeTypeStatic") : v === "dns_only" ? t("nodeForm.nodeTypeDnsOnly") : t("nodeForm.nodeTypeHosting")),
          }]}
          keepPage
        />
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("nodes.deleteTitle", { name: deleteTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("nodes.deleteDescription")}
              {deleteTarget?.provider_id && deleteTarget.provider_vm_id && (
                <span className="mt-2 block font-medium text-destructive">
                  {t("nodes.deleteDestroysVM", { vmId: deleteTarget.provider_vm_id })}
                </span>
              )}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void handleDelete();
              }}
            >
              {deleting ? t("nodes.deleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
