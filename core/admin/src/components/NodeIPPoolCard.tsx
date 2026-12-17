import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";
import { Trash2 } from "lucide-react";
import { nodes as nodesApi, type NodeIPAddress, type PreflightCheck } from "../lib/api/admin";

const errorText = (err: unknown) => (err instanceof Error ? err.message : String(err));

// The shared status each check result is coloured as.
const checkStatus: Record<PreflightCheck["status"], string> = { ok: "healthy", warn: "warning", fail: "error", pending: "pending" };

function Check({ check, label }: { check: PreflightCheck; label: string }) {
  const { t } = useTranslation();
  return (
    <span title={check.detail}>
      <StatusBadge status={checkStatus[check.status] ?? "pending"} label={`${label}: ${t(`nodeIps.check.${check.status}`)}`} />
    </span>
  );
}

// NodeIPPoolCard lists the node's dedicated IP pool: which account holds each
// address, whether the node carries it, its reverse DNS and blocklist status.
export function NodeIPPoolCard({ nodeId }: { nodeId: string }) {
  const { t } = useTranslation();
  const [list, setList] = useState<NodeIPAddress[] | null>(null);
  const [loadError, setLoadError] = useState("");
  const [address, setAddress] = useState("");
  const [hostname, setHostname] = useState("");
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setLoadError("");
    try {
      const r = await nodesApi.ipAddresses(nodeId);
      setList(r.data ?? []);
    } catch (err) {
      setLoadError(errorText(err));
    }
  }, [nodeId]);

  useEffect(() => {
    void load();
  }, [load]);

  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    try {
      await action();
      toast.success(done);
      await load();
      return true;
    } catch (err) {
      toast.error(errorText(err));
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function add() {
    if (await run(() => nodesApi.addIPAddress(nodeId, address.trim(), hostname.trim()), t("nodeIps.added"))) {
      setAddress("");
      setHostname("");
    }
  }

  async function saveHostname(ip: NodeIPAddress) {
    if (await run(() => nodesApi.updateIPAddress(nodeId, ip.id, (edits[ip.id] ?? ip.hostname).trim()), t("nodeIps.saved"))) {
      setEdits((prev) => {
        const next = { ...prev };
        delete next[ip.id];
        return next;
      });
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("nodeIps.title")}</CardTitle>
        <CardDescription>{t("nodeIps.description")}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        {loadError && <ErrorBanner message={`${t("nodeIps.loadFailed")}: ${loadError}`} onRetry={() => void load()} />}
        {!list && !loadError && <PageLoader label={t("common.loading")} />}
        {list && list.length === 0 && <p className="text-muted-foreground">{t("nodeIps.empty")}</p>}
        {list && list.length > 0 && (
          <ul aria-label={t("nodeIps.title")} className="space-y-3">
            {list.map((ip) => {
              const edited = edits[ip.id] ?? ip.hostname;
              return (
                <li key={ip.id} className="space-y-2 rounded-md border p-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono font-medium">{ip.address}</span>
                    <span className="text-muted-foreground">{ip.account_domain || ip.account_id || t("nodeIps.free")}</span>
                    <StatusBadge
                      status={ip.on_host === null ? "pending" : ip.on_host ? "healthy" : "error"}
                      label={ip.on_host === null ? t("nodeIps.onNodeUnknown") : ip.on_host ? t("nodeIps.onNode") : t("nodeIps.notOnNode")}
                    />
                    <Check check={ip.reverse_dns} label={t("nodeIps.reverseDns")} />
                    <Check check={ip.dnsbl} label={t("nodeIps.blocklists")} />
                    {!ip.account_id && (
                      <IconButton
                        tooltip={t("nodeIps.remove", { address: ip.address })}
                        disabled={busy}
                        onClick={() => void run(() => nodesApi.deleteIPAddress(nodeId, ip.id), t("nodeIps.removed"))}
                      >
                        <Trash2 className="h-4 w-4" />
                      </IconButton>
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      aria-label={t("nodeIps.hostnameFor", { address: ip.address })}
                      className="max-w-xs"
                      value={edited}
                      disabled={busy}
                      onChange={(e) => setEdits({ ...edits, [ip.id]: e.target.value })}
                    />
                    <Button type="button" size="sm" variant="outline" disabled={busy || edited.trim() === ip.hostname} onClick={() => void saveHostname(ip)}>
                      {t("common.save")}
                    </Button>
                    {ip.hostname && (
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={busy || edited.trim() !== ip.hostname}
                        onClick={() => void run(() => nodesApi.setIPAddressPTR(nodeId, ip.id), t("nodeIps.ptrSet"))}
                      >
                        {t("nodeIps.setPtr")}
                      </Button>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
        <form
          className="flex flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void add();
          }}
        >
          <div className="space-y-1">
            <Label htmlFor="poolAddress">{t("nodeIps.address")}</Label>
            <Input id="poolAddress" className="w-56" placeholder="203.0.113.10" disabled={busy} value={address} onChange={(e) => setAddress(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="poolHostname">{t("nodeIps.hostname")}</Label>
            <Input id="poolHostname" className="w-64" disabled={busy} value={hostname} onChange={(e) => setHostname(e.target.value)} />
          </div>
          <Button type="submit" size="sm" disabled={busy || !address.trim()}>
            {t("nodeIps.add")}
          </Button>
        </form>
        <p className="text-xs text-muted-foreground">{t("nodeIps.addHelp")}</p>
      </CardContent>
    </Card>
  );
}
