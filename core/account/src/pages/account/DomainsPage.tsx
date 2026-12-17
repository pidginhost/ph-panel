import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { domains as domainsApi, runtime as runtimeApi } from "../../lib/api/account";
import { useNameservers } from "../../hooks/useNameservers";
import { DelegationStatusBadge } from "../../components/DelegationStatusBadge";
import { launchAppWindow } from "../../lib/launch-app";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { Badge } from "@phpanel/ui/components/badge";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import i18n from "@phpanel/core-shared/i18n";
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
import { Plus, Trash2, Globe } from "lucide-react";
import { Switch } from "@phpanel/ui/components/switch";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { useQuota } from "../../hooks/useQuota";

/** Customer wording for a domain type. A type this build does not know is shown as stored. */
export function domainTypeLabel(type: string): string {
  const key = `domains.typeLabel.${type}`;
  return i18n.exists(key) ? i18n.t(key) : type;
}

export function DomainsPage() {
  const { t } = useTranslation();
  const [list, setList] = useState<Domain[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<Domain | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [sslOffTarget, setSslOffTarget] = useState<Domain | null>(null);
  const [sslPending, setSslPending] = useState<Set<string>>(new Set());
  const [launchingDns, setLaunchingDns] = useState(false);
  const [runtimeName, setRuntimeName] = useState("");
  const [runtimeVersion, setRuntimeVersion] = useState("");
  const [runtimeFailed, setRuntimeFailed] = useState(false);
  // null until nameservers are configured: the column stays hidden.
  const kind = useAccountKind();
  const nameservers = useNameservers();
  const delegation = nameservers?.configured
    ? new Map(nameservers.domains.map((v) => [v.domain_id, v]))
    : null;
  const { atLimit, remainingLabel, refresh: refreshQuota, error: quotaError } = useQuota();
  const domainsAtLimit = atLimit("domains");

  async function launchDnsManager() {
    setLaunchingDns(true);
    try {
      const result = await launchAppWindow("dns-manager");
      if (result.ok) return;
      if (result.reason === "no_url") {
        toast.error(t("domains.dnsNoUrl"));
        return;
      }
      if (result.reason === "popup_blocked") {
        toast.error(t("apps.popupBlocked"));
        return;
      }
      toast.error(
        result.error instanceof Error ? result.error.message : t("domains.dnsLaunchFailed"),
      );
    } finally {
      setLaunchingDns(false);
    }
  }

  function loadDomains() {
    setLoading(true);
    setLoadError("");
    domainsApi.list()
      .then((r) => setList((r.data as Domain[]) || []))
      .catch((err: unknown) => setLoadError(err instanceof Error && err.message ? err.message : t("domains.loadFailed")))
      .finally(() => setLoading(false));
  }

  function loadRuntime() {
    setRuntimeFailed(false);
    runtimeApi.get().then((r) => {
      setRuntimeName(r.data?.name || "");
      setRuntimeVersion(r.data?.version || "");
    }).catch(() => setRuntimeFailed(true));
  }

  useEffect(() => {
    loadDomains();
    if (kind === "hosting") loadRuntime();
  }, [kind]);

  async function handleDelete() {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    try {
      const r = await domainsApi.remove(deleteTarget.id);
      setList((prev) => prev.filter((d) => d.id !== deleteTarget.id));
      const files = r.data?.files;
      // An alias never owns files, so "shared" is the normal outcome for it.
      if (files === "failed") toast.warning(t("domains.removedFilesFailed"));
      else if (files === "shared" && deleteTarget.type !== "parked") toast.success(t("domains.removedFilesShared"));
      else toast.success(t("domains.removed"));
      refreshQuota();
      setDeleteTarget(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domains.removeFailed"));
    } finally {
      setDeleting(false);
    }
  }

  /** Resolves to false when the change failed and was reported. */
  async function handleSSLToggle(domain: Domain, next: boolean): Promise<boolean> {
    setSslPending((prev) => new Set(prev).add(domain.id));
    // Optimistic update so the switch feels responsive; revert on error.
    setList((prev) => prev.map((d) => (d.id === domain.id ? { ...d, ssl_enabled: next } : d)));
    try {
      await domainsApi.setSSL(domain.id, next);
      toast.success(next ? t("domains.sslEnabled") : t("domains.sslDisabled"));
      return true;
    } catch (err) {
      setList((prev) => prev.map((d) => (d.id === domain.id ? { ...d, ssl_enabled: !next } : d)));
      toast.error(err instanceof Error ? err.message : t("domains.sslToggleFailed"));
      return false;
    } finally {
      setSslPending((prev) => {
        const rest = new Set(prev);
        rest.delete(domain.id);
        return rest;
      });
    }
  }

  const sslOffPending = !!sslOffTarget && sslPending.has(sslOffTarget.id);

  async function confirmSSLOff() {
    if (!sslOffTarget || sslOffPending) return;
    if (await handleSSLToggle(sslOffTarget, false)) setSslOffTarget(null);
  }

  return (
    <div>
      <div className="mb-4">
        <div className="flex items-center justify-between gap-3">
          <h2 className="text-2xl font-bold">{t("domains.title")}</h2>
          <div className="flex gap-2">
            {kind === "hosting" && <Button size="sm" variant="outline" onClick={launchDnsManager} disabled={launchingDns}>
              <Globe className="h-4 w-4 mr-1" />
              {launchingDns ? t("domains.dnsLaunching") : t("domains.manageDns")}
            </Button>}
            {domainsAtLimit ? (
              <Button size="sm" disabled title={remainingLabel("domains")}>
                <Plus className="h-4 w-4 mr-1" />
                {t("domains.addDomain")}
              </Button>
            ) : (
              <Button size="sm" asChild>
                <Link to="/domains/new">
                  <Plus className="h-4 w-4 mr-1" />
                  {t("domains.addDomain")}
                </Link>
              </Button>
            )}
          </div>
        </div>
        {domainsAtLimit && (
          <p className="mt-1.5 text-sm text-muted-foreground">
            {t("domains.limitReached")}: {remainingLabel("domains")}
          </p>
        )}
        {quotaError && <p className="mt-1.5 text-sm text-muted-foreground">{quotaError}</p>}
      </div>
      {runtimeFailed && !loading && !loadError && list.length > 0 && (
        <ErrorBanner message={t("domains.phpLoadFailed")} onRetry={loadRuntime} />
      )}
      {loading ? (
        <PageLoader />
      ) : loadError ? (
        <ErrorBanner message={loadError} onRetry={loadDomains} />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Globe}
          title={t("domains.emptyTitle")}
          description={t("domains.emptyDescription")}
          action={
            <Button asChild>
              <Link to="/domains/new">
                <Plus className="h-4 w-4 mr-1" />
                {t("domains.addDomain")}
              </Link>
            </Button>
          }
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t("domains.domain")}</TableHead>
              <TableHead>{t("domains.type")}</TableHead>
              {runtimeName === "php" && <TableHead>{t("domains.php")}</TableHead>}
              <TableHead>{t("domains.ssl")}</TableHead>
              {delegation && <TableHead>{t("nameservers.column")}</TableHead>}
              <TableHead>{t("domains.status")}</TableHead>
              <TableHead className="w-16">{t("domains.actions")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.map((d) => {
              const ns = delegation?.get(d.id);
              return (
                <TableRow key={d.id}>
                  <TableCell className="font-medium">
                    <Link to={`/domains/${d.id}`} className="hover:underline">{d.name}</Link>
                  </TableCell>
                  <TableCell><Badge variant="secondary">{domainTypeLabel(d.type)}</Badge></TableCell>
                  {runtimeName === "php" && (
                    <TableCell>
                      {d.php_version || t("domains.phpDefault", { version: runtimeVersion })}
                    </TableCell>
                  )}
                  <TableCell>
                    <Switch
                      checked={d.ssl_enabled}
                      onCheckedChange={(v) => (v ? void handleSSLToggle(d, true) : setSslOffTarget(d))}
                      disabled={sslPending.has(d.id)}
                      aria-label={t("domains.sslToggleAria", { name: d.name })}
                    />
                  </TableCell>
                  {delegation && (
                    <TableCell>
                      {ns && <DelegationStatusBadge status={ns.status} checkedAt={ns.checked_at} stale={ns.stale} />}
                    </TableCell>
                  )}
                  <TableCell><StatusBadge status={d.status} /></TableCell>
                  <TableCell>
                    <IconButton tooltip={t("common.delete")} onClick={() => setDeleteTarget(d)}>
                      <Trash2 className="h-3.5 w-3.5" />
                    </IconButton>
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}

      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => { if (!open && !deleting) setDeleteTarget(null); }}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("domains.removeTitle", { name: deleteTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t(kind === "static" ? "static.removeDomain" : "domains.removeCascadeWarning", { name: deleteTarget?.name })}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the request has ended. */}
            <AlertDialogAction variant="destructive" disabled={deleting} onClick={(e) => { e.preventDefault(); void handleDelete(); }}>
              {deleting ? t("domains.removePending") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!sslOffTarget} onOpenChange={(open) => { if (!open && !sslOffPending) setSslOffTarget(null); }}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("domains.sslOffTitle", { name: sslOffTarget?.name })}</AlertDialogTitle>
            <AlertDialogDescription>{t("domains.sslOffDescription", { name: sslOffTarget?.name })}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={sslOffPending}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={sslOffPending} onClick={(e) => { e.preventDefault(); void confirmSSLOff(); }}>
              {sslOffPending ? t("domains.sslOffPending") : t("domains.sslOffConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
