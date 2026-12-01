import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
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
import i18n from "@phpanel/core-shared/i18n";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge, statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { dns as dnsApi, nodes as nodesApi, type DnsClusterHealth, type NodeDnsClusterStatus } from "../lib/api/admin";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { formatSeconds, zoneStateStatus } from "../lib/dns-format";

const errorText = (err: unknown) => (err instanceof Error ? err.message : String(err));

function Item({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="font-medium">{children}</dd>
    </div>
  );
}

// A state this build has no wording for is shown in words, not as a raw value.
function stateLabel(prefix: string, state: string): string {
  const key = `${prefix}.${state}`;
  return i18n.exists(key) ? i18n.t(key) : statusLabel(state);
}

// The shared status an identity state is coloured as; anything else is still in progress.
function stateStatus(state: string): "healthy" | "error" | "configuring" {
  if (state === "ready") return "healthy";
  if (state === "blocked" || state === "prerequisites_missing" || state === "invalid_identity") return "error";
  return "configuring";
}

// NodeDNSClusterCard shows what the node reported for DNS clustering, its
// transfer key approval and the last health sample of its zone copies.
export function NodeDNSClusterCard({ nodeId }: { nodeId: string }) {
  const { t } = useTranslation();
  const [status, setStatus] = useState<NodeDnsClusterStatus | null>(null);
  const [loadError, setLoadError] = useState("");
  const [health, setHealth] = useState<DnsClusterHealth | null>(null);
  const [healthError, setHealthError] = useState("");
  // The pin shown in the confirmation, so approval sends exactly what was reviewed.
  const [confirmPin, setConfirmPin] = useState<string | null>(null);
  const [approveError, setApproveError] = useState("");
  const [approving, setApproving] = useState(false);
  // Reads in flight, counted because the two requests overlap.
  const [reading, setReading] = useState(0);
  const statusRead = useRef(0);
  const healthRead = useRef(0);

  const load = useCallback(async () => {
    const read = ++statusRead.current;
    setLoadError("");
    setReading((n) => n + 1);
    try {
      const r = await nodesApi.dnsCluster(nodeId);
      if (read === statusRead.current) setStatus(r.data ?? null);
    } catch (err) {
      if (read === statusRead.current) setLoadError(errorText(err));
    } finally {
      setReading((n) => n - 1);
    }
  }, [nodeId]);

  const loadHealth = useCallback(async () => {
    const read = ++healthRead.current;
    setHealthError("");
    setReading((n) => n + 1);
    try {
      const r = await dnsApi.health();
      if (read === healthRead.current) setHealth(r.data ?? null);
    } catch (err) {
      if (read === healthRead.current) setHealthError(errorText(err));
    } finally {
      setReading((n) => n - 1);
    }
  }, []);

  useEffect(() => {
    void load();
    void loadHealth();
  }, [load, loadHealth]);

  async function approve(pin: string) {
    setApproving(true);
    setApproveError("");
    try {
      const r = await nodesApi.approveDnsPin(nodeId, pin);
      // Reads started before approval may still contain the pending identity.
      statusRead.current++;
      setLoadError("");
      if (r.data) setStatus(r.data);
      setConfirmPin(null);
      toast.success(t("nodeDns.approved"));
      await loadHealth();
    } catch (err) {
      setApproveError(errorText(err));
      await load();
    } finally {
      setApproving(false);
    }
  }

  const id = status?.identity ?? null;
  const node = health?.nodes.find((n) => n.node.id === nodeId) ?? null;
  const apply = node?.apply ?? null;
  const nodeName = (peer: string) => health?.nodes.find((n) => n.node.id === peer)?.node.name || peer;
  const reasons = status?.prerequisites.reasons ?? [];
  const warnings = id?.csm_warnings ?? [];

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("nodeDns.title")}</CardTitle>
        <CardDescription>{t("nodeDns.description")}</CardDescription>
        <Button type="button" variant="outline" size="sm" disabled={approving || reading > 0} onClick={() => { void load(); void loadHealth(); }}>
          {reading > 0 ? t("dns.refreshing") : t("dns.refresh")}
        </Button>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        {loadError && <ErrorBanner message={`${t("nodeDns.loadFailed")}: ${loadError}`} onRetry={() => void load()} />}
        {!status && !loadError && <PageLoader label={t("common.loading")} />}
        {status && (
          <>
            {!id && <p className="text-muted-foreground">{t("nodeDns.notReported")}</p>}
            <dl className="grid grid-cols-2 sm:grid-cols-3 gap-3">
              {id && (
                <>
                  <Item label={t("nodeDns.state")}>
                    <StatusBadge status={stateStatus(id.state)} label={stateLabel("nodeDns.identityState", id.state)} />
                  </Item>
                  <Item label={t("nodeDns.knotVersion")}>{id.knot_version || "-"}</Item>
                  <Item label={t("nodeDns.generation")}>
                    {t("nodeDns.generationValue", { applied: id.applied_generation, desired: id.desired_generation })}
                  </Item>
                </>
              )}
              <Item label={t("nodeDns.conflicts")}>{apply ? apply.conflict_count : "-"}</Item>
              <Item label={t("nodeDns.pendingDeletions")}>{status.pending_deletions}</Item>
              {health && (
                <Item label={t("nodeDns.lastSample")}>
                  {health.last_poll_at ? formatDateTime(health.last_poll_at) : t("nodeDns.noSample")}
                </Item>
              )}
              {health && (
                <Item label={t("nodeDns.lastApply")}>
                  {apply ? (
                    <>
                      {stateLabel("dns.applyState", apply.state)}
                      {apply.last_result_at && ` (${formatDateTime(apply.last_result_at)})`}
                      {apply.reason && <span className="block text-xs font-normal text-muted-foreground">{apply.reason}</span>}
                    </>
                  ) : (
                    t("nodeDns.noApply")
                  )}
                </Item>
              )}
            </dl>
            {id?.reason && <p className="text-muted-foreground">{id.reason}</p>}

            {status.prerequisites.met ? (
              <p>{t("nodeDns.prerequisitesMet")}</p>
            ) : (
              <div className="space-y-1">
                <p className="font-medium">{t("nodeDns.prerequisitesMissing")}</p>
                <ul aria-label={t("nodeDns.prerequisitesMissing")} className="list-disc pl-5 text-destructive">
                  {reasons.map((r) => <li key={r}>{r}</li>)}
                </ul>
              </div>
            )}

            {warnings.length > 0 && (
              <div className="space-y-1">
                <p className="font-medium">{t("nodeDns.csmWarnings")}</p>
                <p className="text-xs text-muted-foreground">{t("nodeDns.csmWarningsHelp")}</p>
                <ul aria-label={t("nodeDns.csmWarnings")} className="list-disc pl-5 text-amber-700 dark:text-amber-300">
                  {warnings.map((w) => <li key={w}>{w}</li>)}
                </ul>
              </div>
            )}

            {id && (id.approved_pin || id.pending_pin) && (
              <div className="space-y-2">
                <dl className="space-y-2">
                  <Item label={t("nodeDns.currentKey")}>
                    <code className="font-mono text-xs break-all">{id.approved_pin ?? "-"}</code>
                  </Item>
                  {id.pending_pin && (
                    <Item label={t("nodeDns.newKey")}>
                      <code className="font-mono text-xs break-all">{id.pending_pin}</code>
                    </Item>
                  )}
                </dl>
                {id.pending_pin && (
                  <div className="space-y-2 rounded-md bg-amber-50 dark:bg-amber-950/40 p-2 text-amber-800 dark:text-amber-200">
                    <p>{t("nodeDns.newKeyHelp")}</p>
                    <Button type="button" size="sm" variant="outline" disabled={approving} onClick={() => setConfirmPin(id.pending_pin)}>
                      {t("nodeDns.approve")}
                    </Button>
                  </div>
                )}
              </div>
            )}
          </>
        )}

        {healthError && (
          <ErrorBanner message={`${t("nodeDns.healthLoadFailed")}: ${healthError}`} onRetry={() => void loadHealth()} />
        )}
        {[health?.poll_error, health?.cluster_error].filter(Boolean).map((message) => (
          <div key={message} role="alert" className="text-amber-700 dark:text-amber-300">{message}</div>
        ))}
        {node && node.transfers_interrupted_by.length > 0 && (
          <p className="text-amber-700 dark:text-amber-300">
            {t("nodeDns.interrupted", { nodes: node.transfers_interrupted_by.map(nodeName).join(", ") })}
          </p>
        )}
        {node && node.zones.length > 0 && (
          <table aria-label={t("nodeDns.zones")} className="w-full text-xs">
            <thead>
              <tr className="text-muted-foreground">
                <th className="text-left py-1 font-medium">{t("dns.zone")}</th>
                <th className="text-left py-1 font-medium">{t("dns.state")}</th>
                <th className="text-left py-1 font-medium">{t("dns.serial")}</th>
                <th className="text-left py-1 font-medium">{t("nodeDns.lastOk")}</th>
                <th className="text-left py-1 font-medium">{t("dns.expiresIn")}</th>
              </tr>
            </thead>
            <tbody>
              {node.zones.map((z) => (
                <tr key={z.zone} className="border-t align-top">
                  <td className="py-1.5 font-mono">{z.zone}</td>
                  <td className="py-1.5">
                    <StatusBadge status={zoneStateStatus(z.state)} label={stateLabel("dns.zoneState", z.state)} />
                    {z.reason && <span className="block text-muted-foreground">{z.reason}</span>}
                  </td>
                  <td className="py-1.5 tabular-nums">{z.serial ?? "-"}</td>
                  <td className="py-1.5">
                    {z.last_ok_serial !== null ? t("nodeDns.lastOkValue", { serial: z.last_ok_serial, at: formatDateTime(z.last_ok_at) }) : "-"}
                  </td>
                  <td className="py-1.5 tabular-nums">{formatSeconds(z.expires_in)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {node && node.pending_deletions.length > 0 && (
          <div className="space-y-1">
            <p className="font-medium">{t("nodeDns.deletions")}</p>
            <ul className="text-xs font-mono space-y-0.5">
              {node.pending_deletions.map((d) => (
                <li key={d.zone}>{d.last_error ? `${d.zone}: ${d.last_error}` : d.zone}</li>
              ))}
            </ul>
          </div>
        )}
      </CardContent>

      <AlertDialog
        open={confirmPin !== null}
        onOpenChange={(open) => {
          if (open || approving) return;
          setConfirmPin(null);
          setApproveError("");
        }}
      >
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("nodeDns.approveTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("nodeDns.approveDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <code className="font-mono text-xs break-all">{confirmPin}</code>
          {approveError && <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{approveError}</div>}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={approving}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a refusal is read next to the key. */}
            <AlertDialogAction
              disabled={approving}
              onClick={(e) => {
                e.preventDefault();
                if (confirmPin) void approve(confirmPin);
              }}
            >
              {approving ? t("nodeDns.approving") : t("nodeDns.approveConfirm")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  );
}
