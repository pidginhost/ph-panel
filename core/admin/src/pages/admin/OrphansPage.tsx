import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { accounts as accountsApi, fleet, nodes as nodesApi } from "../../lib/api/admin";
import type { OrphanEntry } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { NO_VALUE, formatDateTime, formatRelativeTime } from "@phpanel/core-shared/lib/format";
import type { Account, Node } from "@phpanel/core-shared/lib/types";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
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
import { toast } from "sonner";
import { RefreshCw, Trash2, AlertTriangle, FileQuestion, FilePlus2 } from "lucide-react";

function KindBadge({ kind, t }: { kind: string; t: (k: string) => string }) {
  if (kind === "orphan_detected") {
    return (
      <Badge variant="destructive" className="gap-1">
        <AlertTriangle className="h-3.5 w-3.5" />
        {t("orphans.kindOrphan")}
      </Badge>
    );
  }
  if (kind === "resource_missing") {
    return (
      <Badge variant="secondary" className="gap-1">
        <FileQuestion className="h-3.5 w-3.5" />
        {t("orphans.kindMissing")}
      </Badge>
    );
  }
  return <Badge variant="secondary">{kind}</Badge>;
}

export function OrphansPage() {
  const { t, i18n } = useTranslation();
  const [orphans, setOrphans] = useState<OrphanEntry[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [nodeList, setNodeList] = useState<Node[]>([]);
  const [accountList, setAccountList] = useState<(Account & { username?: string })[]>([]);
  const [deleteTarget, setDeleteTarget] = useState<OrphanEntry | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [adoptTarget, setAdoptTarget] = useState<OrphanEntry | null>(null);
  const [adopting, setAdopting] = useState(false);
  const [adoptDomainType, setAdoptDomainType] = useState<string>("addon");
  const [adoptDocRoot, setAdoptDocRoot] = useState<string>("");

  const load = async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await fleet.orphans();
      setOrphans(res.data?.orphans || []);
      setTotal(res.data?.total ?? 0);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void load();
    // Names only label the rows; a row whose name is unknown shows the short id.
    fetchAllPages(nodesApi.list).then(setNodeList).catch(() => {});
    fetchAllPages(accountsApi.listAll).then(setAccountList).catch(() => {});
  }, []);

  const nodeName = (id: string) => nodeList.find((n) => n.id === id)?.name || id.slice(0, 8);
  // Orphans often belong to accounts the panel no longer lists.
  const accountName = (id: string) => {
    const account = accountList.find((a) => a.id === id);
    return account?.username || account?.main_domain || id.slice(0, 8);
  };

  // A type this build does not know is shown as sent.
  const typeLabel = (type: string) => (i18n.exists(`orphans.type.${type}`) ? t(`orphans.type.${type}`) : type);

  const canDelete = (o: OrphanEntry) => {
    // Tenant-level deletes aren't supported via this endpoint yet
    // (see the backend: they need a full tenant teardown, not a
    // single ChangeRequest). The UI also hides Delete for resource_missing
    // entries since the agent already doesn't have the resource —
    // pushing DELETE would be a no-op that produces a confusing agent error.
    if (o.kind !== "orphan_detected") return false;
    if (o.resource_type === "tenant") return false;
    return true;
  };

  // Adoption supports every resource-bearing type. Tenant adoption
  // stays out of scope (full account creation isn't this endpoint's
  // job); resource_missing rows have nothing to mirror agent-side.
  const canAdopt = (o: OrphanEntry) => {
    if (o.kind !== "orphan_detected") return false;
    return ["domain", "subdomain", "database", "email", "email_forwarder"].includes(o.resource_type);
  };

  const openAdopt = (o: OrphanEntry) => {
    setAdoptDomainType("addon");
    setAdoptDocRoot("");
    setAdoptTarget(o);
  };

  const confirmDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await fleet.deleteOrphan({
        node_id: deleteTarget.node_id,
        tenant_id: deleteTarget.tenant_id,
        resource_type: deleteTarget.resource_type,
        resource_id: deleteTarget.resource_id,
      });
      toast.success(t("orphans.deleteSuccess"));
      setDeleteTarget(null);
      // Not awaited: the pending flag would keep the next dialog locked until the list is back.
      void load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("orphans.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  };

  const confirmAdopt = async () => {
    if (!adoptTarget) return;
    setAdopting(true);
    try {
      // Domain-only fields. Non-domain types fetch every field from
      // the agent via GetResource; sending domain_type/document_root
      // for them would be silently ignored by the backend, but
      // omitting keeps the wire payload honest about what mattered.
      const isDomain = adoptTarget.resource_type === "domain";
      const res = await fleet.adoptOrphan({
        node_id: adoptTarget.node_id,
        tenant_id: adoptTarget.tenant_id,
        resource_type: adoptTarget.resource_type,
        resource_id: adoptTarget.resource_id,
        domain_type: isDomain ? adoptDomainType || undefined : undefined,
        document_root: isDomain ? adoptDocRoot.trim() || undefined : undefined,
      });
      const path = (res.data as { document_root?: string })?.document_root || adoptTarget.resource_id;
      toast.success(t("orphans.adoptSuccess", { path }));
      setAdoptTarget(null);
      // Not awaited: the pending flag would keep the next dialog locked until the list is back.
      void load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("orphans.adoptFailed"));
    } finally {
      setAdopting(false);
    }
  };

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h2 className="text-2xl font-bold">{t("orphans.title")}</h2>
        <Button size="sm" variant="ghost" onClick={load} disabled={loading}>
          <RefreshCw className="h-4 w-4 mr-1" />
          {t("orphans.refresh")}
        </Button>
      </div>

      <p className="text-sm text-muted-foreground mb-4">
        {t("orphans.intro")}
      </p>

      {error && <ErrorBanner message={error} onRetry={load} />}

      {loading && orphans.length === 0 ? (
        <PageLoader />
      ) : orphans.length === 0 ? (
        // A failed load is not an empty one.
        error ? null : (
          <EmptyState icon={FileQuestion} title={t("orphans.emptyTitle")} description={t("orphans.emptyDescription")} />
        )
      ) : (
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("orphans.col.when")}</th>
                <th className="p-2 font-medium">{t("orphans.col.kind")}</th>
                <th className="p-2 font-medium">{t("orphans.col.node")}</th>
                <th className="p-2 font-medium">{t("orphans.col.tenant")}</th>
                <th className="p-2 font-medium">{t("orphans.col.resource")}</th>
                <th className="p-2 font-medium">{t("orphans.col.message")}</th>
                <th className="p-2 font-medium text-right">{t("orphans.col.actions")}</th>
              </tr>
            </thead>
            <tbody>
              {orphans.map((o) => (
                <tr key={`${o.node_id}-${o.event_id}`} className="border-t align-top">
                  <td className="p-2 whitespace-nowrap text-muted-foreground">
                    <span title={formatDateTime(o.received_at, true)}>{formatRelativeTime(o.received_at)}</span>
                  </td>
                  <td className="p-2"><KindBadge kind={o.kind} t={t} /></td>
                  <td className="p-2 font-mono text-xs">{nodeName(o.node_id)}</td>
                  <td className="p-2 font-mono text-xs">
                    {o.tenant_id ? <span title={o.tenant_id}>{accountName(o.tenant_id)}</span> : NO_VALUE}
                  </td>
                  <td className="p-2 text-xs">
                    <div>{typeLabel(o.resource_type).replace(/^./, (c) => c.toUpperCase())}</div>
                    <div className="font-mono break-all text-muted-foreground">{o.resource_id}</div>
                  </td>
                  <td className="p-2 text-sm">{o.message}</td>
                  <td className="p-2 text-right">
                    <div className="inline-flex gap-1 justify-end">
                      {canAdopt(o) && (
                        <IconButton tooltip={t("orphans.adoptTooltip")} onClick={() => openAdopt(o)}>
                          <FilePlus2 className="h-3.5 w-3.5" />
                        </IconButton>
                      )}
                      {canDelete(o) && (
                        <IconButton tooltip={t("orphans.deleteTooltip")} onClick={() => setDeleteTarget(o)}>
                          <Trash2 className="h-3.5 w-3.5" />
                        </IconButton>
                      )}
                      {!canAdopt(o) && !canDelete(o) && (
                        <span className="text-xs text-muted-foreground">{NO_VALUE}</span>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {total > orphans.length && orphans.length > 0 && (
        <p className="mt-2 text-sm text-muted-foreground">{t("orphans.truncated", { shown: orphans.length, total })}</p>
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("orphans.confirmTitle", {
                type: deleteTarget ? typeLabel(deleteTarget.resource_type) : "",
                node: deleteTarget ? nodeName(deleteTarget.node_id) : "",
              })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t("orphans.confirmDesc", { id: deleteTarget?.resource_id })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the node answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                e.preventDefault();
                void confirmDelete();
              }}
            >
              {deleting ? t("common.loading") : t("orphans.deleteAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!adoptTarget} onOpenChange={(open) => !open && !adopting && setAdoptTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("orphans.adoptTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("orphans.adoptDesc", {
                type: adoptTarget ? typeLabel(adoptTarget.resource_type) : "",
                id: adoptTarget?.resource_id,
                node: adoptTarget ? nodeName(adoptTarget.node_id) : "",
              })}
            </AlertDialogDescription>
          </AlertDialogHeader>

          {adoptTarget?.resource_type === "domain" ? (
            <div className="grid gap-3 py-2">
              <label className="grid gap-1 text-sm">
                <span className="text-muted-foreground">{t("orphans.adoptDomainTypeLabel")}</span>
                <Select value={adoptDomainType} onValueChange={setAdoptDomainType}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="addon">{t("domains.typeLabel.addon")}</SelectItem>
                    <SelectItem value="main">{t("domains.typeLabel.main")}</SelectItem>
                    <SelectItem value="parked">{t("domains.typeLabel.parked")}</SelectItem>
                    <SelectItem value="subdomain">{t("domains.typeLabel.subdomain")}</SelectItem>
                  </SelectContent>
                </Select>
              </label>

              <label className="grid gap-1 text-sm">
                <span className="text-muted-foreground">{t("orphans.adoptDocumentRootLabel")}</span>
                <Input
                  value={adoptDocRoot}
                  onChange={(e) => setAdoptDocRoot(e.target.value)}
                  placeholder={t("orphans.adoptDocumentRootPlaceholder", { name: adoptTarget?.resource_id || "" })}
                />
                <span className="text-xs text-muted-foreground">
                  {t("orphans.adoptDocumentRootHint", { name: adoptTarget?.resource_id || "" })}
                </span>
              </label>
            </div>
          ) : (
            <p className="text-xs text-muted-foreground py-2">
              {t("orphans.adoptAgentFillsFields")}
            </p>
          )}

          <AlertDialogFooter>
            <AlertDialogCancel disabled={adopting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              disabled={adopting}
              onClick={(e) => {
                e.preventDefault();
                void confirmAdopt();
              }}
            >
              {adopting ? t("common.loading") : t("orphans.adoptAction")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
