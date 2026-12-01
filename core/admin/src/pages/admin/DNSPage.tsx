import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { apiErrorDetail, dns as dnsApi, type DnsClusterHealth, type DnsNodeHealth, type DnsZoneHealth, type DnssecStatus } from "../../lib/api/admin";
import { formatSeconds, zoneStateStatus } from "../../lib/dns-format";
import { Button } from "@phpanel/ui/components/button";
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
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@phpanel/ui/components/dialog";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  KeyRound,
  Loader2,
  RefreshCw,
  Server,
  Shield,
  ShieldCheck,
  ShieldOff,
} from "lucide-react";

type DNSSECTarget = {
  nodeID: string;
  nodeName: string;
  zone: string;
};

export function DNSPage() {
  const { t, i18n } = useTranslation();
  const [health, setHealth] = useState<DnsClusterHealth | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [dnssecTarget, setDNSSECTarget] = useState<DNSSECTarget | null>(null);
  const [dnssecStatus, setDNSSECStatus] = useState<DnssecStatus | null>(null);
  const [dnssecPolicy, setDNSSECPolicy] = useState("");
  const [dnssecKSKTTL, setDNSSECKSKTTL] = useState("86400");
  const [dnssecLoading, setDNSSECLoading] = useState(false);
  const [dnssecSubmitting, setDNSSECSubmitting] = useState(false);
  const [dnssecError, setDNSSECError] = useState("");
  // The kind outlives open so the text does not swap while the dialog fades out.
  const [dnssecConfirm, setDNSSECConfirm] = useState<{ kind: "disable" | "ksk"; open: boolean }>({ kind: "disable", open: false });
  // Counts status requests so a late answer for an earlier zone is dropped.
  const dnssecRequest = useRef(0);

  const load = useCallback(async () => {
    setRefreshing(true);
    setLoadError("");
    try {
      const resp = await dnsApi.health();
      setHealth(resp.data || { checked_at: new Date().toISOString(), last_poll_at: null, next_poll_at: null, nodes: [], publications: [] });
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  const dnsNodes = health?.nodes || [];
  // The report says whether two or more nodes publish now; a node that
  // left keeps its last apply record.
  const clustered = !!health?.clustered;
  const errorCount = dnsNodes.filter((n) => n.status === "error").length;
  // Every node of a cluster holds a copy of the same zone.
  const zoneCount = new Set(dnsNodes.flatMap((n) => n.zones.map((z) => z.zone))).size;
  const allHealthy = !loadError && !health?.poll_error && !health?.cluster_error &&
    dnsNodes.length > 0 && dnsNodes.every((n) => n.status === "healthy" || n.status === "empty");
  const publications = health?.publications ?? [];
  const loadBanner = loadError && (
    <ErrorBanner message={`${t("dns.loadFailed")}: ${loadError}`} onRetry={() => void load()} />
  );

  const reportDetails = (
    <>
      {[health?.poll_error, health?.cluster_error].filter(Boolean).map((msg) => (
        <div key={msg} role="alert" className="flex items-center gap-2 rounded-lg border border-amber-500/20 bg-amber-500/5 px-4 py-3 mb-4 text-sm">
          <AlertTriangle className="h-4 w-4 shrink-0 text-amber-500" />
          {msg}
        </div>
      ))}

      {publications.length > 0 && (
        <div className="rounded-lg border px-4 py-3 mb-4 text-sm">
          <p className="font-medium mb-1">{t("dns.publications")}</p>
          <ul className="text-xs space-y-0.5">
            {publications.map((p) => (
              <li key={p.zone}>
                <span className="font-mono">{p.zone}</span>
                <span className="text-muted-foreground">: {[p.wait_reason, p.last_error].filter(Boolean).join("; ")}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </>
  );

  function toggle(nodeID: string) {
    setExpanded((prev) => ({ ...prev, [nodeID]: !prev[nodeID] }));
  }

  async function loadDNSSECStatus(target: DNSSECTarget) {
    const request = ++dnssecRequest.current;
    setDNSSECLoading(true);
    setDNSSECError("");
    try {
      const resp = await dnsApi.dnssecStatus(target.nodeID, target.zone);
      if (request !== dnssecRequest.current) return;
      const status = resp.data || null;
      setDNSSECStatus(status);
      setDNSSECPolicy(status?.policy || "");
    } catch (err) {
      if (request !== dnssecRequest.current) return;
      setDNSSECError(apiErrorDetail(err) || "");
      setDNSSECStatus(null);
    } finally {
      if (request === dnssecRequest.current) setDNSSECLoading(false);
    }
  }

  function closeDNSSEC() {
    dnssecRequest.current++;
    setDNSSECTarget(null);
  }

  function openDNSSEC(node: DnsNodeHealth, zone: DnsZoneHealth) {
    const target = { nodeID: node.node.id, nodeName: node.node.name, zone: zone.zone };
    setDNSSECTarget(target);
    setDNSSECStatus(null);
    setDNSSECPolicy("");
    setDNSSECKSKTTL("86400");
    void loadDNSSECStatus(target);
  }

  async function setDNSSECEnabled(enabled: boolean) {
    if (!dnssecTarget) return false;
    setDNSSECSubmitting(true);
    try {
      const resp = await dnsApi.setDnssec({
        node_id: dnssecTarget.nodeID,
        zone: dnssecTarget.zone,
        enabled,
        policy: dnssecPolicy.trim() || undefined,
      });
      setDNSSECStatus(resp.data || null);
      toast.success(enabled ? t("dns.dnssecEnabled") : t("dns.dnssecDisabled"));
      await load();
      return true;
    } catch (err) {
      toast.error(t("dns.dnssecUpdateFailed"), { description: apiErrorDetail(err) });
      return false;
    } finally {
      setDNSSECSubmitting(false);
    }
  }

  async function rotateDNSSECKey(keyType: "ksk" | "zsk") {
    if (!dnssecTarget) return false;
    setDNSSECSubmitting(true);
    try {
      await dnsApi.rotateDnssecKey({
        node_id: dnssecTarget.nodeID,
        zone: dnssecTarget.zone,
        key_type: keyType,
      });
      toast.success(t("dns.dnssecRolloverStarted", { keyType: keyType.toUpperCase() }));
      await loadDNSSECStatus(dnssecTarget);
      return true;
    } catch (err) {
      toast.error(t("dns.dnssecRolloverFailed"), { description: apiErrorDetail(err) });
      return false;
    } finally {
      setDNSSECSubmitting(false);
    }
  }

  async function runDNSSECConfirm() {
    const ok = dnssecConfirm.kind === "ksk" ? await rotateDNSSECKey("ksk") : await setDNSSECEnabled(false);
    if (ok) setDNSSECConfirm((c) => ({ ...c, open: false }));
  }

  async function confirmKSKSubmitted() {
    if (!dnssecTarget) return;
    const ttl = Number.parseInt(dnssecKSKTTL, 10);
    setDNSSECSubmitting(true);
    try {
      await dnsApi.confirmDnssecKskSubmitted({
        node_id: dnssecTarget.nodeID,
        zone: dnssecTarget.zone,
        parent_ds_ttl_seconds: Number.isFinite(ttl) && ttl > 0 ? ttl : undefined,
      });
      toast.success(t("dns.dnssecKSKSubmitted"));
      await loadDNSSECStatus(dnssecTarget);
    } catch (err) {
      toast.error(t("dns.dnssecKSKSubmitFailed"), { description: apiErrorDetail(err) });
    } finally {
      setDNSSECSubmitting(false);
    }
  }

  async function copyDSRecords() {
    const lines = dnssecStatus?.ds_records || [];
    if (lines.length === 0) return;
    try {
      await navigator.clipboard.writeText(lines.join("\n"));
      toast.success(t("dns.dsCopied"));
    } catch {
      toast.error(t("dns.dsCopyFailed"));
    }
  }

  function statusBadge(node: DnsNodeHealth) {
    if (node.status === "error") {
      return <StatusBadge status="error" label={t("dns.error")} />;
    }
    if (node.status === "degraded") {
      return <StatusBadge status="degraded" label={t("dns.degraded")} />;
    }
    if (node.status === "configuring") {
      return <StatusBadge status="configuring" label={t("dns.configuring")} />;
    }
    if (node.status === "empty") {
      return <StatusBadge status="inactive" label={t("dns.empty")} />;
    }
    return <StatusBadge status="healthy" label={t("dns.healthy")} />;
  }

  if (loading) {
    return (
      <div>
        <h2 className="text-2xl font-bold mb-4">{t("dns.title")}</h2>
        <PageLoader />
      </div>
    );
  }

  if (dnsNodes.length === 0) {
    return (
      <div>
        <div className="flex items-center justify-between gap-3 mb-4">
          <h2 className="text-2xl font-bold">{t("dns.title")}</h2>
          <Button variant="outline" size="sm" onClick={load} disabled={refreshing}>
            {refreshing ? <Loader2 className="h-3.5 w-3.5 animate-spin mr-1" /> : <RefreshCw className="h-3.5 w-3.5 mr-1" />}
            {t("dns.refresh")}
          </Button>
        </div>
        {reportDetails}
        {loadBanner || (
          <EmptyState icon={Server} title={t("dns.noDnsNodesTitle")} description={t("dns.noDnsNodesDescription")} />
        )}
      </div>
    );
  }

  return (
    <div>
      <div className="flex items-center justify-between gap-3 mb-4">
        <div>
          <h2 className="text-2xl font-bold">{t("dns.title")}</h2>
          <p className="text-xs text-muted-foreground">
            {t("dns.lastPoll")}: {health?.last_poll_at ? formatDateTime(health.last_poll_at) : t("dns.notPolled")}
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={load} disabled={refreshing}>
          {refreshing ? <Loader2 className="h-3.5 w-3.5 animate-spin mr-1" /> : <RefreshCw className="h-3.5 w-3.5 mr-1" />}
          {t("dns.refresh")}
        </Button>
      </div>

      {loadBanner}

      <div
        className={`flex items-center gap-3 rounded-lg border px-4 py-3 mb-4 ${
          allHealthy ? "border-emerald-500/20 bg-emerald-500/5" : "border-amber-500/20 bg-amber-500/5"
        }`}
      >
        {allHealthy ? (
          <CheckCircle2 className="h-5 w-5 text-emerald-600 dark:text-emerald-400 shrink-0" />
        ) : (
          <AlertTriangle className="h-5 w-5 text-amber-500 shrink-0" />
        )}
        <div>
          <p className="text-sm font-medium">
            {t("dns.clusterHealth")}: {allHealthy ? t("dns.healthy") : t("dns.degraded")}
          </p>
          <p className="text-xs text-muted-foreground">
            {t("dns.nodeCount", { count: dnsNodes.length })} · {t("dns.zoneCount", { count: zoneCount })} · {t("dns.errorCount", { count: errorCount })}
          </p>
        </div>
        {clustered && (
          <StatusBadge status={allHealthy ? "healthy" : "degraded"} label={t("dns.clustered")} icon={Shield} className="ml-auto" />
        )}
      </div>

      {reportDetails}

      <div className="border rounded-lg overflow-x-auto">
        <table className="w-full text-sm">
          <thead className="bg-muted/50">
            <tr>
              <th className="w-9 px-2 py-2.5" />
              <th className="text-left px-4 py-2.5 font-medium">{t("dns.node")}</th>
              <th className="text-left px-4 py-2.5 font-medium">{t("dns.hostname")}</th>
              <th className="text-left px-4 py-2.5 font-medium">{t("dns.status")}</th>
              <th className="text-left px-4 py-2.5 font-medium">{t("dns.zones")}</th>
              <th className="text-left px-4 py-2.5 font-medium">{t("dns.error")}</th>
            </tr>
          </thead>
          <tbody>
            {dnsNodes.map((node) => {
              const open = !!expanded[node.node.id];
              return (
                <Fragment key={node.node.id}>
                  <tr className="border-t hover:bg-muted/30">
                    <td className="px-2 py-3 text-center">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("dns.showZones", { node: node.node.name })}
                        aria-expanded={open}
                        onClick={() => toggle(node.node.id)}
                        disabled={node.zones.length === 0}
                      >
                        {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                      </Button>
                    </td>
                    <td className="px-4 py-3 font-medium">{node.node.name}</td>
                    <td className="px-4 py-3 text-xs font-mono text-muted-foreground">{node.node.hostname}</td>
                    <td className="px-4 py-3">{statusBadge(node)}</td>
                    <td className="px-4 py-3 tabular-nums">{node.zones.length}</td>
                    <td className="px-4 py-3 text-xs text-muted-foreground max-w-md break-words">{node.error || "-"}</td>
                  </tr>
                  {open && (
                    <tr className="border-t bg-muted/20">
                      <td />
                      <td colSpan={5} className="px-4 py-3">
                        <table className="w-full text-xs">
                          <thead>
                            <tr className="text-muted-foreground">
                              <th className="text-left py-1 font-medium">{t("dns.zone")}</th>
                              <th className="text-left py-1 font-medium">{t("dns.role")}</th>
                              <th className="text-left py-1 font-medium">{t("dns.state")}</th>
                              <th className="text-left py-1 font-medium">{t("dns.serial")}</th>
                              <th className="text-left py-1 font-medium">{t("dns.expiresIn")}</th>
                              <th className="text-left py-1 font-medium">{t("dns.reason")}</th>
                              <th className="text-right py-1 font-medium">{t("dns.actions")}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {node.zones.map((zone) => {
                              // A role or state this build has no text for is shown as the node sent it.
                              const roleKey = `dns.zoneRole.${zone.type}`;
                              const stateKey = `dns.zoneState.${zone.state}`;
                              return (
                                <tr key={`${node.node.id}-${zone.zone}`} className="border-t">
                                  <td className="py-1.5 font-mono">{zone.zone}</td>
                                  <td className="py-1.5">{zone.type ? (i18n.exists(roleKey) ? t(roleKey) : zone.type) : "-"}</td>
                                  <td className="py-1.5">
                                    <StatusBadge status={zoneStateStatus(zone.state)} label={i18n.exists(stateKey) ? t(stateKey) : zone.state} />
                                  </td>
                                  <td className="py-1.5 tabular-nums">
                                    {zone.serial ?? "-"}
                                    {zone.primary_serial !== null && zone.primary_serial !== zone.serial && ` / ${zone.primary_serial}`}
                                  </td>
                                  <td className="py-1.5 tabular-nums">{formatSeconds(zone.expires_in)}</td>
                                  <td className="py-1.5 text-muted-foreground">{zone.reason || "-"}</td>
                                  <td className="py-1.5 text-right">
                                    {/* Copies follow their primary: DNSSEC and promotion act on the primary only. */}
                                    {zone.type === "master" ? (
                                      <Button size="sm" variant="outline" onClick={() => openDNSSEC(node, zone)}>
                                        <Shield className="h-3.5 w-3.5 mr-1" />
                                        {t("dns.dnssec")}
                                      </Button>
                                    ) : (
                                      <span className="text-muted-foreground" title={t("dns.clusterCopyHint")}>
                                        {t("dns.clusterCopy")}
                                      </span>
                                    )}
                                  </td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </table>
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
      </div>

      <Dialog open={!!dnssecTarget} onOpenChange={(open) => !open && !dnssecSubmitting && closeDNSSEC()}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>
              {t("dns.dnssecTitle", { zone: dnssecTarget?.zone, node: dnssecTarget?.nodeName })}
            </DialogTitle>
          </DialogHeader>
          {dnssecLoading ? (
            <PageLoader />
          ) : !dnssecStatus ? (
            <ErrorBanner
              message={dnssecError ? `${t("dns.dnssecStatusFailed")}: ${dnssecError}` : t("dns.dnssecStatusFailed")}
              onRetry={() => dnssecTarget && void loadDNSSECStatus(dnssecTarget)}
            />
          ) : (
            <div className="space-y-4">
              <div className="flex items-center justify-between gap-3">
                <div className="space-y-1">
                  <div className="flex items-center gap-2">
                    <StatusBadge
                      status={dnssecStatus.enabled ? "active" : "disabled"}
                      label={dnssecStatus.enabled ? t("common.enabled") : t("common.disabled")}
                    />
                    {dnssecStatus?.policy && <span className="text-xs font-mono text-muted-foreground">{dnssecStatus.policy}</span>}
                  </div>
                  <p className="text-xs text-muted-foreground">{dnssecTarget?.zone}</p>
                </div>
                <Button size="sm" variant="outline" onClick={() => dnssecTarget && loadDNSSECStatus(dnssecTarget)} disabled={dnssecSubmitting}>
                  <RefreshCw className="h-3.5 w-3.5 mr-1" />
                  {t("dns.refresh")}
                </Button>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-[1fr_auto_auto] gap-2 items-end">
                <div className="space-y-1.5">
                  <Label htmlFor="dnssec-policy">{t("dns.dnssecPolicy")}</Label>
                  <Input
                    id="dnssec-policy"
                    value={dnssecPolicy}
                    onChange={(event) => setDNSSECPolicy(event.target.value)}
                    placeholder={t("dns.dnssecPolicyPlaceholder")}
                    aria-describedby="dnssec-policy-hint"
                    autoComplete="off"
                    disabled={dnssecSubmitting}
                  />
                </div>
                <Button type="button" onClick={() => setDNSSECEnabled(true)} disabled={dnssecSubmitting}>
                  {dnssecSubmitting ? <Loader2 className="h-3.5 w-3.5 animate-spin mr-1" /> : <ShieldCheck className="h-3.5 w-3.5 mr-1" />}
                  {t("dns.enableDnssec")}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => setDNSSECConfirm({ kind: "disable", open: true })}
                  disabled={dnssecSubmitting || !dnssecStatus.enabled}
                >
                  <ShieldOff className="h-3.5 w-3.5 mr-1" />
                  {t("dns.disableDnssec")}
                </Button>
              </div>
              <p id="dnssec-policy-hint" className="text-xs text-muted-foreground">{t("dns.dnssecPolicyHint")}</p>

              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <Label>{t("dns.dsRecords")}</Label>
                  <Button type="button" size="sm" variant="outline" onClick={copyDSRecords} disabled={!dnssecStatus?.ds_records?.length}>
                    <Copy className="h-3.5 w-3.5 mr-1" />
                    {t("common.copy")}
                  </Button>
                </div>
                <div className="rounded border bg-muted/30 p-3 font-mono text-xs whitespace-pre-wrap break-all min-h-16">
                  {(dnssecStatus?.ds_records || []).length > 0 ? dnssecStatus?.ds_records.join("\n") : t("dns.noDsRecords")}
                </div>
              </div>

              <div className="space-y-2">
                <Label>{t("dns.dnssecKeys")}</Label>
                <div className="rounded border bg-muted/30 p-3 font-mono text-xs whitespace-pre-wrap break-all min-h-16">
                  {(dnssecStatus?.key_summary || []).length > 0 ? dnssecStatus?.key_summary.join("\n") : t("dns.noDnssecKeys")}
                </div>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-[auto_auto_1fr_auto] gap-2 items-end">
                <Button type="button" variant="outline" onClick={() => setDNSSECConfirm({ kind: "ksk", open: true })} disabled={dnssecSubmitting || !dnssecStatus?.enabled}>
                  <KeyRound className="h-3.5 w-3.5 mr-1" />
                  {t("dns.rollKSK")}
                </Button>
                <Button type="button" variant="outline" onClick={() => rotateDNSSECKey("zsk")} disabled={dnssecSubmitting || !dnssecStatus?.enabled}>
                  <KeyRound className="h-3.5 w-3.5 mr-1" />
                  {t("dns.rollZSK")}
                </Button>
                <div className="space-y-1.5">
                  <Label htmlFor="dnssec-ksk-ttl">{t("dns.parentDSTTL")}</Label>
                  <Input
                    id="dnssec-ksk-ttl"
                    type="number"
                    min={0}
                    value={dnssecKSKTTL}
                    onChange={(event) => setDNSSECKSKTTL(event.target.value)}
                    disabled={dnssecSubmitting || !dnssecStatus?.enabled}
                  />
                </div>
                <Button type="button" onClick={confirmKSKSubmitted} disabled={dnssecSubmitting || !dnssecStatus?.enabled}>
                  {t("dns.confirmKSK")}
                </Button>
              </div>
              <p className="text-xs text-muted-foreground">{t("dns.confirmKSKHint")}</p>
            </div>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={closeDNSSEC} disabled={dnssecSubmitting}>
              {t("common.close")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={dnssecConfirm.open}
        onOpenChange={(open) => !open && !dnssecSubmitting && setDNSSECConfirm((c) => ({ ...c, open: false }))}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t(dnssecConfirm.kind === "ksk" ? "dns.rollKSKConfirmTitle" : "dns.disableDnssecConfirmTitle", { zone: dnssecTarget?.zone })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {t(dnssecConfirm.kind === "ksk" ? "dns.rollKSKConfirmDesc" : "dns.disableDnssecConfirmDesc", {
                zone: dnssecTarget?.zone,
                node: dnssecTarget?.nodeName,
              })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={dnssecSubmitting}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the node answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant={dnssecConfirm.kind === "ksk" ? "default" : "destructive"}
              disabled={dnssecSubmitting}
              onClick={(e) => {
                e.preventDefault();
                void runDNSSECConfirm();
              }}
            >
              {dnssecSubmitting ? t("common.loading") : t(dnssecConfirm.kind === "ksk" ? "dns.rollKSK" : "dns.disableDnssec")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
