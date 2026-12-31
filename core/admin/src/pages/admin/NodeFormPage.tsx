import { NodeTypeField } from "../../components/NodeTypeField";
import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { nodes as nodesApi, runtimes as runtimesApi, backups as backupsApi, type BackupConfig } from "../../lib/api/admin";
import type { Node, NodeService } from "@phpanel/core-shared/lib/types";
import { apiErrorCode } from "@phpanel/core-shared/lib/api/client";
import i18n from "@phpanel/core-shared/i18n";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Textarea } from "@phpanel/ui/components/textarea";
import { Switch } from "@phpanel/ui/components/switch";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { Badge } from "@phpanel/ui/components/badge";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Plus, Trash2, Save, Copy, KeyRound, PlayCircle, CheckCircle2, AlertTriangle, XCircle, Loader2, X, ChevronRight } from "lucide-react";
import type { BootstrapTokenResponse, PreflightCheck } from "../../lib/api/admin";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { statusLabel } from "@phpanel/core-shared/components/ui/status-badge";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { NodeDNSClusterCard } from "../../components/NodeDNSClusterCard";
import { NodeIPPoolCard } from "../../components/NodeIPPoolCard";

type LoadState = { status: "loading" | "ready" } | { status: "error"; message: string };

function loadErrorMessage(base: string, detail: string): string {
  return detail ? `${base}: ${detail}` : base;
}

// 0 stands for an emptied field so a new number can be typed; blur and save put the minimum back.
function retentionDays(raw: string): number {
  return Math.max(0, Math.floor(Number(raw)) || 0);
}

export function NodeFormPage() {
  const { id } = useParams();

  // Route changes must discard drafts and isolate pending save results.
  return <NodeForm key={id ?? "new"} id={id} />;
}

function NodeForm({ id }: { id: string | undefined }) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const isEdit = !!id;

  const [name, setName] = useState("");
  const [hostname, setHostname] = useState("");
  const [ipAddress, setIpAddress] = useState("");
  const [ipv6Address, setIpv6Address] = useState("");
  const [nodeType, setNodeType] = useState<Node["node_type"]>("hosting");
  const [status, setStatus] = useState("active");
  const [notes, setNotes] = useState("");
  const [agentUrl, setAgentUrl] = useState("");
  const [dnsEnabled, setDnsEnabled] = useState(false);
  // The saved DNS setting; the cluster card follows it, not the unsaved switch.
  const [savedDnsEnabled, setSavedDnsEnabled] = useState(false);
  const [mailEnabled, setMailEnabled] = useState(false);
  const [appsEnabled, setAppsEnabled] = useState(false);
  const [redisEnabled, setRedisEnabled] = useState(false);
  const [postgresqlEnabled, setPostgresqlEnabled] = useState(false);
  const [mysqlEnabled, setMysqlEnabled] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState("");
  const [pushing, setPushing] = useState(false);
  // Phase B labels — saved separately from the rest of the node
  // because changing labels triggers a runtime fan-out push, and
  // we want that to be an explicit operator action rather than a
  // hidden side-effect of "Save node".
  const [labels, setLabels] = useState<string[]>([]);
  const [labelInput, setLabelInput] = useState("");
  const [labelSuggestions, setLabelSuggestions] = useState<string[]>([]);
  const [savingLabels, setSavingLabels] = useState(false);

  // Services
  const [services, setServices] = useState<NodeService[]>([]);
  const [showServiceForm, setShowServiceForm] = useState(false);

  // Backup config (Phase 4). Stored credentials are surfaced as
  // booleans only; the form reveals empty fields when the operator
  // wants to rotate a key.
  const [backupCfg, setBackupCfg] = useState<BackupConfig | null>(null);
  const [backupForm, setBackupForm] = useState({
    enabled: false,
    s3_endpoint: "",
    s3_bucket: "",
    s3_region: "",
    repo_url: "",
    s3_access_key: "",
    s3_secret_key: "",
    repo_passphrase: "",
    retention_daily_days: 7,
    retention_weekly_days: 28,
    retention_monthly_days: 90,
  });
  // The connection test runs against what the server stored, not the form.
  const [savedBackupForm, setSavedBackupForm] = useState(backupForm);
  const backupDirty = (Object.keys(backupForm) as (keyof typeof backupForm)[]).some(
    (k) => backupForm[k] !== savedBackupForm[k],
  );
  const [savingBackup, setSavingBackup] = useState(false);
  const [testingBackup, setTestingBackup] = useState(false);

  // Provisioning state. Populated by the same fetch that fills the
  // form so a single API call covers both reads. ProvisionCard
  // re-fetches on its own poll cadence — we only seed initial
  // values here so the card doesn't flash empty on first paint.
  const [provisionState, setProvisionState] = useState<string>("");
  const [provisionError, setProvisionError] = useState<string>("");
  const [providerID, setProviderID] = useState<string>("");
  const [providerVMID, setProviderVMID] = useState<string>("");
  // Stable identity for ProvisionCard's onStateChanged callback.
  // Without this the child's polling useEffect re-fires on every
  // parent render (the form updates a lot of state) and we
  // end up hammering the API instead of polling at the intended
  // 5s cadence.
  const handleProvisionState = useCallback((s: string, err: string) => {
    setProvisionState(s);
    setProvisionError(err);
  }, []);
  // Bootstrap and provisioning change these on the server, and every save
  // sends them back. Follow the server unless the operator edited the field.
  const serverNode = useRef({ status: "active", ipAddress: "", agentUrl: "" });
  const followServerNode = useCallback((next: { status: string; ipAddress: string; agentUrl: string }) => {
    const prev = serverNode.current;
    serverNode.current = next;
    setStatus((cur) => (cur === prev.status ? next.status : cur));
    setIpAddress((cur) => (cur === prev.ipAddress ? next.ipAddress : cur));
    setAgentUrl((cur) => (cur === prev.agentUrl ? next.agentUrl : cur));
  }, []);
  // A poll answer read before the last save holds the values that save replaced.
  const savedAt = useRef(0);
  const handlePolledNode = useCallback((n: Node, readAt: number) => {
    if (readAt < savedAt.current) return;
    followServerNode({ status: n.status, ipAddress: n.ip_address || "", agentUrl: n.agent_url || "" });
  }, [followServerNode]);
  // The server activates a provisioning node when bootstrap completes.
  const handleBootstrapped = useCallback(() => {
    const cur = serverNode.current;
    if (cur.status === "provisioning") followServerNode({ ...cur, status: "active" });
  }, [followServerNode]);
  const [svcType, setSvcType] = useState("file_manager");
  const [svcEngine, setSvcEngine] = useState("");
  const [svcProtocol, setSvcProtocol] = useState("");
  const [svcHost, setSvcHost] = useState("");
  const [svcPort, setSvcPort] = useState(0);
  const [svcRootPath, setSvcRootPath] = useState("");
  const [svcIsDefault, setSvcIsDefault] = useState(true);
  const [savingService, setSavingService] = useState(false);
  const [deleteServiceTarget, setDeleteServiceTarget] = useState<NodeService | null>(null);
  const [deletingService, setDeletingService] = useState(false);

  // Every save sends the whole form. Until the node and its backup config
  // have loaded the form holds defaults, and saving them would blank the
  // node's address, notes and agent URL or turn its backups off.
  const [nodeLoad, setNodeLoad] = useState<LoadState>({ status: "loading" });
  const [nodeAttempt, setNodeAttempt] = useState(0);
  const [backupLoad, setBackupLoad] = useState<LoadState>({ status: "loading" });
  const [backupAttempt, setBackupAttempt] = useState(0);

  useEffect(() => {
    if (!id) return;
    let active = true;
    setNodeLoad({ status: "loading" });
    nodesApi.get(id).then((r) => {
      if (!active) return;
      const d = r.data;
      if (!d) {
        setNodeLoad({ status: "error", message: "" });
        return;
      }
      const n = d.node;
      setName(n.name);
      setHostname(n.hostname);
      setIpAddress(n.ip_address || "");
      setIpv6Address(n.ipv6_address || "");
      setNodeType(n.node_type || "hosting");
      setStatus(n.status);
      setNotes(n.notes || "");
      setAgentUrl(n.agent_url || "");
      serverNode.current = { status: n.status, ipAddress: n.ip_address || "", agentUrl: n.agent_url || "" };
      setDnsEnabled(n.dns_enabled ?? false);
      setSavedDnsEnabled(n.dns_enabled ?? false);
      setMailEnabled(n.mail_enabled ?? false);
      setAppsEnabled(n.apps_enabled ?? false);
      setRedisEnabled(n.redis_enabled ?? false);
      setPostgresqlEnabled(n.postgresql_enabled ?? false);
      setMysqlEnabled(n.mysql_enabled ?? false);
      setServices(d.services || []);
      setProvisionState(n.provision_state || "");
      setProvisionError(n.provision_error || "");
      setProviderID(n.provider_id || "");
      setProviderVMID(n.provider_vm_id || "");
      setLabels((n as { labels?: string[] }).labels || []);
      setNodeLoad({ status: "ready" });
    }).catch((err: unknown) => {
      if (active) setNodeLoad({ status: "error", message: err instanceof Error ? err.message : "" });
    });
    return () => { active = false; };
  }, [id, nodeAttempt]);

  // Load known labels from the runtime catalog endpoint so the
  // operator gets quick-add chips. Soft fail — the form still
  // works without suggestions.
  useEffect(() => {
    runtimesApi
      .listLabels()
      .then((r) => setLabelSuggestions((r.data as string[]) || []))
      .catch(() => {});
  }, []);

  // Load per-node backup config. Empty payload (no row yet) is
  // a normal "configure for the first time" state — the form
  // shows the empty defaults from useState above.
  useEffect(() => {
    if (!isEdit || !id) return;
    let active = true;
    setBackupLoad({ status: "loading" });
    backupsApi
      .getNodeConfig(id)
      .then((r) => {
        if (!active) return;
        const cfg = r.data as BackupConfig;
        setBackupCfg(cfg);
        const form = {
          enabled: cfg.enabled,
          s3_endpoint: cfg.s3_endpoint || "",
          s3_bucket: cfg.s3_bucket || "",
          s3_region: cfg.s3_region || "",
          repo_url: cfg.repo_url || "",
          s3_access_key: "",
          s3_secret_key: "",
          repo_passphrase: "",
          retention_daily_days: cfg.retention_daily_days || 7,
          retention_weekly_days: cfg.retention_weekly_days || 28,
          retention_monthly_days: cfg.retention_monthly_days || 90,
        };
        setBackupForm(form);
        setSavedBackupForm(form);
        setBackupLoad({ status: "ready" });
      })
      .catch((err: unknown) => {
        if (active) setBackupLoad({ status: "error", message: err instanceof Error ? err.message : "" });
      });
    return () => { active = false; };
  }, [isEdit, id, backupAttempt]);

  async function handleSaveBackup() {
    if (!id) return;
    setSavingBackup(true);
    const form = {
      ...backupForm,
      retention_daily_days: Math.max(1, backupForm.retention_daily_days),
      retention_weekly_days: Math.max(1, backupForm.retention_weekly_days),
      retention_monthly_days: Math.max(1, backupForm.retention_monthly_days),
    };
    try {
      const r = await backupsApi.putNodeConfig(id, form);
      const cfg = r.data as BackupConfig;
      setBackupCfg(cfg);
      // Drop plaintext fields from the form once stored — the
      // server now holds the ciphertext, the SPA must not keep
      // a copy.
      const stored = { ...form, s3_access_key: "", s3_secret_key: "", repo_passphrase: "" };
      setBackupForm(stored);
      setSavedBackupForm(stored);
      toast.success(t("nodeForm.backupSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingBackup(false);
    }
  }

  async function handleTestBackup() {
    if (!id) return;
    setTestingBackup(true);
    try {
      const r = await backupsApi.initNodeRepo(id);
      const data = r.data as { success: boolean; already_initialised: boolean; message: string };
      if (data.success) {
        toast.success(
          data.already_initialised
            ? t("nodeForm.backupRepoExists")
            : t("nodeForm.backupRepoInit"),
        );
      } else {
        toast.error(data.message);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setTestingBackup(false);
    }
  }

  function addLabel(raw: string) {
    const v = raw.trim().toLowerCase();
    if (!v || labels.includes(v)) return;
    setLabels([...labels, v]);
    setLabelInput("");
  }

  function removeLabel(l: string) {
    setLabels(labels.filter((x) => x !== l));
  }

  async function handleSaveLabels() {
    if (!id) return;
    setSavingLabels(true);
    // A label still in the input counts: Save must not drop what was typed.
    const typed = labelInput.trim().toLowerCase();
    const next = typed && !labels.includes(typed) ? [...labels, typed] : labels;
    try {
      const r = await nodesApi.updateLabels(id, next);
      setLabels(r.data?.labels ?? next);
      setLabelInput("");
      toast.success(t("nodeForm.labelsSaved"));
    } catch (err) {
      toast.error(loadErrorMessage(t("nodeForm.labelsSaveFailed"), err instanceof Error ? err.message : ""));
    }
    setSavingLabels(false);
  }

  // Auto-set defaults when service type changes
  useEffect(() => {
    const defaults: Record<string, { protocol: string; port: number }> = {
      file_manager: { protocol: "ftp", port: 21 },
      database: { protocol: "mysql", port: 3306 },
      mail: { protocol: "imap", port: 993 },
    };
    const d = defaults[svcType];
    if (d) {
      setSvcProtocol(d.protocol);
      setSvcPort(d.port);
    }
    if (svcType === "database") {
      setSvcEngine("mariadb");
    } else {
      setSvcEngine("");
    }
  }, [svcType]);

  // A static node serves DNS only once its agent has reported that it can,
  // which a node being created has not.
  const offersDns = nodeType !== "static" || isEdit;

  async function handleSave() {
    setSaving(true);
    setSaveError("");
    const capabilities = {
      dns_enabled: offersDns && dnsEnabled,
      mail_enabled: nodeType !== "static" && mailEnabled,
      apps_enabled: nodeType !== "static" && appsEnabled,
      redis_enabled: nodeType !== "static" && redisEnabled,
      postgresql_enabled: nodeType !== "static" && postgresqlEnabled,
      mysql_enabled: nodeType !== "static" && mysqlEnabled,
    };
    try {
      if (isEdit) {
        await nodesApi.update(id!, { name, hostname, ip_address: ipAddress, status: status as "active" | "provisioning" | "disabled", notes, agent_url: agentUrl, ...capabilities, node_type: nodeType, ipv6_address: ipv6Address.trim() });
        serverNode.current = { status, ipAddress, agentUrl };
        savedAt.current = performance.now();
        setSavedDnsEnabled(capabilities.dns_enabled);
        toast.success(t("nodeForm.nodeUpdated"));
      } else {
        const r = await nodesApi.create({ name, hostname, ip_address: ipAddress, notes, agent_url: agentUrl, ...capabilities, node_type: nodeType, ipv6_address: ipv6Address.trim() });
        toast.success(t("nodeForm.nodeCreated"));
        navigate(`/nodes/${r.data?.id}`);
      }
    } catch (err) {
      // The server's reason, such as why a node cannot become DNS only.
      setSaveError(err instanceof Error && err.message ? `${t("nodeForm.saveFailed")}: ${err.message}` : t("nodeForm.saveFailed"));
    }
    setSaving(false);
  }

  async function handleAddService() {
    if (!id) return;
    setSavingService(true);
    try {
      const r = await nodesApi.createService(id, {
        service_type: svcType as NodeService["service_type"],
        engine: svcEngine || undefined,
        protocol: svcProtocol,
        host: svcHost || hostname,
        port: svcPort,
        root_path: svcRootPath,
        is_default: svcIsDefault,
      });
      if (r.data) setServices((prev) => [...prev, r.data!]);
      toast.success(t("nodeForm.serviceCreated"));
      setShowServiceForm(false);
      setSvcRootPath("");
    } catch (err) {
      toast.error(loadErrorMessage(t("nodeForm.serviceSaveFailed"), err instanceof Error ? err.message : ""));
    }
    setSavingService(false);
  }

  async function handleDeleteService() {
    if (!deleteServiceTarget || !id) return;
    setDeletingService(true);
    try {
      await nodesApi.deleteService(id, deleteServiceTarget.id);
      setServices((prev) => prev.filter((s) => s.id !== deleteServiceTarget.id));
      toast.success(t("nodeForm.serviceDeleted"));
      setDeleteServiceTarget(null);
    } catch (err) {
      toast.error(loadErrorMessage(t("nodeForm.serviceDeleteFailed"), err instanceof Error ? err.message : ""));
    } finally {
      setDeletingService(false);
    }
  }

  const serviceTypeLabels: Record<string, string> = {
    file_manager: t("nodeForm.serviceTypes.file_manager"),
    database: t("nodeForm.serviceTypes.database"),
    mail: t("nodeForm.serviceTypes.mail"),
  };
  const serviceTypeLabel = (st: string) => serviceTypeLabels[st] || st;

  const heading = (
    <h2 className="text-2xl font-bold">
      {isEdit ? t("nodeForm.editNode") : t("nodeForm.createNode")}
    </h2>
  );
  if (isEdit && nodeLoad.status !== "ready") {
    return (
      <div className="space-y-6 max-w-3xl">
        {heading}
        {nodeLoad.status === "error" ? (
          <ErrorBanner
            message={loadErrorMessage(t("nodeForm.loadFailed"), nodeLoad.message)}
            onRetry={() => setNodeAttempt((n) => n + 1)}
          />
        ) : (
          <PageLoader label={t("common.loading")} />
        )}
      </div>
    );
  }

  return (
    <div className="space-y-6 max-w-3xl">
      {heading}

      {isEdit && id && providerID && (
        <ProvisionCard
          nodeId={id}
          provisionState={provisionState}
          provisionError={provisionError}
          providerVMID={providerVMID}
          onStateChanged={handleProvisionState}
          onNodePolled={handlePolledNode}
        />
      )}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("nodeForm.nodeDetails")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          {/* Agent connection — first */}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div className="space-y-2">
              <Label htmlFor="agentUrl">{t("nodeForm.agentUrl")}</Label>
              <Input id="agentUrl" value={agentUrl} onChange={(e) => setAgentUrl(e.target.value)} placeholder="https://node1.example.com:9090" />
              <p className="text-xs text-muted-foreground">{isEdit ? t("nodeForm.agentUrlHintEdit") : t("nodeForm.agentUrlHintCreate")}</p>
            </div>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <NodeTypeField value={nodeType} onChange={setNodeType} />
            <div className="space-y-2">
              <Label htmlFor="ipv6Address">{t("nodeForm.ipv6Address")}</Label>
              <Input id="ipv6Address" value={ipv6Address} onChange={(e) => setIpv6Address(e.target.value)} placeholder="2001:db8::10" />
              <p className="text-xs text-muted-foreground">{t("nodeForm.ipv6Hint")}</p>
            </div>
          </div>

          {/* Node capabilities — second */}
          {offersDns && (
            <div className="space-y-3">
              <Label className="text-sm font-medium">{t("nodeForm.capabilities")}</Label>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <label className="flex items-center gap-2.5 px-3 py-2.5 rounded-md border cursor-pointer hover:bg-accent/50 transition-colors">
                  <Switch checked={dnsEnabled} onCheckedChange={setDnsEnabled} />
                  <div>
                    <span className="text-sm font-medium">{t("nodeForm.dnsEnabled")}</span>
                    <p className="text-xs text-muted-foreground">{t("nodeForm.dnsEnabledHint")}</p>
                  </div>
                </label>

                {nodeType !== "static" && (
                  <>
                    <label className="flex items-center gap-2.5 px-3 py-2.5 rounded-md border cursor-pointer hover:bg-accent/50 transition-colors">
                      <Switch checked={mailEnabled} onCheckedChange={setMailEnabled} />
                      <div>
                        <span className="text-sm font-medium">{t("nodeForm.mailEnabled")}</span>
                        <p className="text-xs text-muted-foreground">{t("nodeForm.mailEnabledHint")}</p>
                      </div>
                    </label>

                    <label className="flex items-center gap-2.5 px-3 py-2.5 rounded-md border cursor-pointer hover:bg-accent/50 transition-colors">
                      <Switch checked={appsEnabled} onCheckedChange={setAppsEnabled} />
                      <div>
                        <span className="text-sm font-medium">{t("nodeForm.appsEnabled")}</span>
                        <p className="text-xs text-muted-foreground">{t("nodeForm.appsEnabledHint")}</p>
                      </div>
                    </label>

                    <label className={`flex items-center gap-2.5 px-3 py-2.5 rounded-md border transition-colors ${appsEnabled ? "cursor-pointer hover:bg-accent/50" : "opacity-40 cursor-not-allowed"}`}>
                      <Switch checked={mysqlEnabled} onCheckedChange={setMysqlEnabled} disabled={!appsEnabled} />
                      <div>
                        <span className="text-sm font-medium">{t("nodeForm.mysqlEnabled")}</span>
                        <p className="text-xs text-muted-foreground">{t("nodeForm.mysqlEnabledHint")}</p>
                      </div>
                    </label>

                    <label className={`flex items-center gap-2.5 px-3 py-2.5 rounded-md border transition-colors ${appsEnabled ? "cursor-pointer hover:bg-accent/50" : "opacity-40 cursor-not-allowed"}`}>
                      <Switch checked={postgresqlEnabled} onCheckedChange={setPostgresqlEnabled} disabled={!appsEnabled} />
                      <div>
                        <span className="text-sm font-medium">{t("nodeForm.postgresqlEnabled")}</span>
                        <p className="text-xs text-muted-foreground">{t("nodeForm.postgresqlEnabledHint")}</p>
                      </div>
                    </label>

                    <label className={`flex items-center gap-2.5 px-3 py-2.5 rounded-md border transition-colors ${appsEnabled ? "cursor-pointer hover:bg-accent/50" : "opacity-40 cursor-not-allowed"}`}>
                      <Switch checked={redisEnabled} onCheckedChange={setRedisEnabled} disabled={!appsEnabled} />
                      <div>
                        <span className="text-sm font-medium">{t("nodeForm.redisEnabled")}</span>
                        <p className="text-xs text-muted-foreground">{t("nodeForm.redisEnabledHint")}</p>
                      </div>
                    </label>
                  </>
                )}
              </div>
            </div>
          )}

          {/* Nothing detects these: the operator names the node on create. */}
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div className="space-y-2">
              <Label htmlFor="nodeName">{t("nodeForm.name")}</Label>
              <Input id="nodeName" value={name} onChange={(e) => setName(e.target.value)} placeholder="node1" />
            </div>
            <div className="space-y-2">
              <Label htmlFor="nodeHostname">{t("nodeForm.hostname")}</Label>
              <Input id="nodeHostname" value={hostname} onChange={(e) => setHostname(e.target.value)} placeholder="node1.example.com" />
            </div>
            <div className="space-y-2">
              <Label htmlFor="nodeIpAddress">{t("nodeForm.ipAddress")}</Label>
              <Input id="nodeIpAddress" value={ipAddress} onChange={(e) => setIpAddress(e.target.value)} placeholder="192.0.2.10" />
            </div>
          </div>
          {isEdit && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div className="space-y-2">
                <Label htmlFor="nodeStatus">{t("nodeForm.status")}</Label>
                <Select value={status} onValueChange={setStatus}>
                  <SelectTrigger id="nodeStatus"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {["active", "provisioning", "disabled"].map((value) => (
                      <SelectItem key={value} value={value}>{statusLabel(value)}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-2">
                <Label htmlFor="nodeNotes">{t("nodeForm.notes")}</Label>
                <Textarea id="nodeNotes" value={notes} onChange={(e) => setNotes(e.target.value)} rows={2} />
              </div>
            </div>
          )}

          {saveError && (
            <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{saveError}</div>
          )}
          <div className="flex gap-2">
            <Button onClick={handleSave} disabled={saving}>
              <Save className="h-4 w-4 mr-1" />
              {isEdit ? t("nodeForm.updateNode") : t("nodeForm.createNode")}
            </Button>
            {isEdit && agentUrl && (
              <Button variant="outline" disabled={pushing} onClick={async () => {
                setPushing(true);
                try {
                  await nodesApi.push(id!);
                  toast.success(t("nodeForm.pushSuccess"));
                } catch (err) {
                  toast.error(loadErrorMessage(t("nodeForm.pushFailed"), err instanceof Error ? err.message : ""));
                }
                setPushing(false);
              }}>
                {t("nodeForm.pushConfig")}
              </Button>
            )}
          </div>
        </CardContent>
      </Card>

      {isEdit && id && savedDnsEnabled && <NodeDNSClusterCard nodeId={id} />}

      {isEdit && id && <NodeIPPoolCard nodeId={id} />}

      {isEdit && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("nodeForm.labels")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <p className="text-xs text-muted-foreground">
              {t("nodeForm.labelsHint")}
            </p>
            {labels.length > 0 && (
              <div className="flex flex-wrap gap-1">
                {labels.map((l) => (
                  <Badge key={l} variant="secondary" className="text-xs gap-1">
                    {l}
                    <button
                      type="button"
                      className="ml-0.5 hover:text-destructive"
                      onClick={() => removeLabel(l)}
                      aria-label={t("nodeForm.removeLabel", { label: l })}
                    >
                      <X className="h-3 w-3" />
                    </button>
                  </Badge>
                ))}
              </div>
            )}
            <div className="flex gap-2">
              <Input
                aria-label={t("nodeForm.labels")}
                value={labelInput}
                onChange={(e) => setLabelInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    addLabel(labelInput);
                  }
                }}
                placeholder={t("nodeForm.labelsPlaceholder")}
              />
              <Button type="button" variant="outline" onClick={() => addLabel(labelInput)}>
                {t("common.add")}
              </Button>
              <Button onClick={handleSaveLabels} disabled={savingLabels}>
                {savingLabels ? t("common.saving") : t("common.save")}
              </Button>
            </div>
            {labelSuggestions.filter((l) => !labels.includes(l)).length > 0 && (
              <div className="flex flex-wrap gap-1 pt-1">
                <span className="text-xs text-muted-foreground self-center">
                  {t("nodeForm.knownLabels")}
                </span>
                {labelSuggestions
                  .filter((l) => !labels.includes(l))
                  .map((l) => (
                    <button
                      key={l}
                      type="button"
                      onClick={() => addLabel(l)}
                      className="text-xs px-1.5 py-0.5 rounded border border-border hover:bg-accent"
                    >
                      + {l}
                    </button>
                  ))}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {isEdit && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("nodeForm.backup")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            {backupLoad.status === "error" ? (
              <ErrorBanner
                message={loadErrorMessage(t("nodeForm.backupLoadFailed"), backupLoad.message)}
                onRetry={() => setBackupAttempt((n) => n + 1)}
              />
            ) : backupLoad.status === "loading" ? (
              <PageLoader label={t("common.loading")} />
            ) : (
              <>
              <p className="text-xs text-muted-foreground">
                {t("nodeForm.backupHelp")}
              </p>
              <div className="flex items-center gap-2">
                <Switch
                  id="backupEnabled"
                  checked={backupForm.enabled}
                  onCheckedChange={(v: boolean) => setBackupForm({ ...backupForm, enabled: v })}
                />
                <Label htmlFor="backupEnabled">{t("nodeForm.backupEnabled")}</Label>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="space-y-1">
                  <Label htmlFor="backupEndpoint">{t("nodeForm.backupEndpoint")}</Label>
                  <Input
                    id="backupEndpoint"
                    placeholder="https://s3.wasabisys.com"
                    value={backupForm.s3_endpoint}
                    onChange={(e) => setBackupForm({ ...backupForm, s3_endpoint: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupBucket">{t("nodeForm.backupBucket")}</Label>
                  <Input
                    id="backupBucket"
                    placeholder="phpanel-backups"
                    value={backupForm.s3_bucket}
                    onChange={(e) => setBackupForm({ ...backupForm, s3_bucket: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupRegion">{t("nodeForm.backupRegion")}</Label>
                  <Input
                    id="backupRegion"
                    placeholder="us-east-1"
                    value={backupForm.s3_region}
                    onChange={(e) => setBackupForm({ ...backupForm, s3_region: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupRepoURL">{t("nodeForm.backupRepoURL")}</Label>
                  <Input
                    id="backupRepoURL"
                    placeholder="s3:s3.wasabisys.com/phpanel-backups/<node-id>"
                    value={backupForm.repo_url}
                    onChange={(e) => setBackupForm({ ...backupForm, repo_url: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupAccessKey">
                    {t("nodeForm.backupAccessKey")}
                    {backupCfg?.s3_access_key_set && (
                      <Badge variant="secondary" className="ml-2 text-xs">
                        {t("nodeForm.backupSet")}
                      </Badge>
                    )}
                  </Label>
                  <Input
                    id="backupAccessKey"
                    type="password"
                    autoComplete="new-password"
                    placeholder={backupCfg?.s3_access_key_set ? t("nodeForm.backupUnchanged") : "AKIA..."}
                    value={backupForm.s3_access_key}
                    onChange={(e) => setBackupForm({ ...backupForm, s3_access_key: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupSecretKey">
                    {t("nodeForm.backupSecretKey")}
                    {backupCfg?.s3_secret_key_set && (
                      <Badge variant="secondary" className="ml-2 text-xs">
                        {t("nodeForm.backupSet")}
                      </Badge>
                    )}
                  </Label>
                  <Input
                    id="backupSecretKey"
                    type="password"
                    autoComplete="new-password"
                    placeholder={backupCfg?.s3_secret_key_set ? t("nodeForm.backupUnchanged") : undefined}
                    value={backupForm.s3_secret_key}
                    onChange={(e) => setBackupForm({ ...backupForm, s3_secret_key: e.target.value })}
                  />
                </div>
                <div className="space-y-1 sm:col-span-2">
                  <Label htmlFor="backupPassphrase">
                    {t("nodeForm.backupPassphrase")}
                    {backupCfg?.passphrase_set && (
                      <Badge variant="secondary" className="ml-2 text-xs">
                        {t("nodeForm.backupSet")}
                      </Badge>
                    )}
                  </Label>
                  <Input
                    id="backupPassphrase"
                    type="password"
                    autoComplete="new-password"
                    placeholder={backupCfg?.passphrase_set ? t("nodeForm.backupUnchanged") : t("nodeForm.backupPassphraseAuto")}
                    value={backupForm.repo_passphrase}
                    onChange={(e) => setBackupForm({ ...backupForm, repo_passphrase: e.target.value })}
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupRetentionDaily">{t("nodeForm.backupRetentionDaily")}</Label>
                  <Input
                    id="backupRetentionDaily"
                    type="number"
                    min={1}
                    value={backupForm.retention_daily_days || ""}
                    onChange={(e) =>
                      setBackupForm({ ...backupForm, retention_daily_days: retentionDays(e.target.value) })
                    }
                    onBlur={() =>
                      setBackupForm({ ...backupForm, retention_daily_days: Math.max(1, backupForm.retention_daily_days) })
                    }
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupRetentionWeekly">{t("nodeForm.backupRetentionWeekly")}</Label>
                  <Input
                    id="backupRetentionWeekly"
                    type="number"
                    min={1}
                    value={backupForm.retention_weekly_days || ""}
                    onChange={(e) =>
                      setBackupForm({ ...backupForm, retention_weekly_days: retentionDays(e.target.value) })
                    }
                    onBlur={() =>
                      setBackupForm({ ...backupForm, retention_weekly_days: Math.max(1, backupForm.retention_weekly_days) })
                    }
                  />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="backupRetentionMonthly">{t("nodeForm.backupRetentionMonthly")}</Label>
                  <Input
                    id="backupRetentionMonthly"
                    type="number"
                    min={1}
                    value={backupForm.retention_monthly_days || ""}
                    onChange={(e) =>
                      setBackupForm({ ...backupForm, retention_monthly_days: retentionDays(e.target.value) })
                    }
                    onBlur={() =>
                      setBackupForm({ ...backupForm, retention_monthly_days: Math.max(1, backupForm.retention_monthly_days) })
                    }
                  />
                </div>
              </div>
              <div className="flex gap-2 pt-2">
                <Button onClick={handleSaveBackup} disabled={savingBackup}>
                  {savingBackup ? t("common.saving") : t("common.save")}
                </Button>
                <Button variant="outline" onClick={handleTestBackup} disabled={testingBackup || backupDirty}>
                  {testingBackup ? t("nodeForm.backupTesting") : t("nodeForm.backupTest")}
                </Button>
              </div>
              {backupDirty && (
                <p className="text-xs text-muted-foreground">{t("nodeForm.backupTestSaveFirst")}</p>
              )}
              </>
            )}
          </CardContent>
        </Card>
      )}

      {isEdit && nodeType !== "static" && (
        <Card>
          <CardHeader>
            <div className="flex items-center justify-between">
              <CardTitle className="text-base">{t("nodeForm.services")}</CardTitle>
              <Button size="sm" variant="outline" onClick={() => setShowServiceForm(!showServiceForm)}>
                <Plus className="h-4 w-4 mr-1" />
                {t("nodeForm.addService")}
              </Button>
            </div>
          </CardHeader>
          <CardContent>
            {showServiceForm && (
              <div className="border rounded-md p-4 mb-4 space-y-3 bg-muted/30">
                <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
                  <div className="space-y-1">
                    <Label htmlFor="svcType" className="text-xs">{t("nodeForm.serviceType")}</Label>
                    <Select value={svcType} onValueChange={setSvcType}>
                      <SelectTrigger id="svcType"><SelectValue /></SelectTrigger>
                      <SelectContent>
                        {Object.entries(serviceTypeLabels).map(([value, label]) => (
                          <SelectItem key={value} value={value}>{label}</SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  {svcType === "database" && (
                    <div className="space-y-1">
                      <Label htmlFor="svcEngine" className="text-xs">{t("nodeForm.engine")}</Label>
                      <Select value={svcEngine} onValueChange={(v) => {
                        setSvcEngine(v);
                        // The panel stores this as the db-manager driver and
                        // accepts only "mysql" and "postgresql".
                        setSvcProtocol(v === "postgresql" ? "postgresql" : "mysql");
                        setSvcPort(v === "postgresql" ? 5432 : 3306);
                      }}>
                        <SelectTrigger id="svcEngine"><SelectValue /></SelectTrigger>
                        <SelectContent>
                          <SelectItem value="mariadb">MariaDB</SelectItem>
                          <SelectItem value="postgresql">PostgreSQL</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                  <div className="space-y-1">
                    <Label htmlFor="svcProtocol" className="text-xs">{t("nodeForm.protocol")}</Label>
                    <Input id="svcProtocol" value={svcProtocol} readOnly />
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="svcHost" className="text-xs">{t("nodeForm.host")}</Label>
                    <Input id="svcHost" value={svcHost} onChange={(e) => setSvcHost(e.target.value)} placeholder={hostname} />
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="svcPort" className="text-xs">{t("nodeForm.port")}</Label>
                    <Input id="svcPort" type="number" value={svcPort} onChange={(e) => setSvcPort(Number(e.target.value))} />
                  </div>
                  <div className="space-y-1">
                    <Label htmlFor="svcRootPath" className="text-xs">{t("nodeForm.rootPath")}</Label>
                    <Input id="svcRootPath" value={svcRootPath} onChange={(e) => setSvcRootPath(e.target.value)} />
                  </div>
                </div>
                <div className="flex items-center gap-4">
                  <div className="flex items-center gap-2">
                    <Switch id="svcIsDefault" checked={svcIsDefault} onCheckedChange={setSvcIsDefault} />
                    <Label htmlFor="svcIsDefault" className="text-xs">{t("nodeForm.isDefault")}</Label>
                  </div>
                  <Button size="sm" onClick={handleAddService} disabled={savingService}>
                    {savingService ? t("common.saving") : t("nodeForm.addService")}
                  </Button>
                  <Button size="sm" variant="ghost" onClick={() => setShowServiceForm(false)}>
                    {t("common.cancel")}
                  </Button>
                </div>
              </div>
            )}

            {services.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("nodeForm.noServices")}</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("nodeForm.serviceType")}</TableHead>
                    <TableHead>{t("nodeForm.engine")}</TableHead>
                    <TableHead>{t("nodeForm.protocol")}</TableHead>
                    <TableHead>{t("nodeForm.host")}</TableHead>
                    <TableHead>{t("nodeForm.port")}</TableHead>
                    <TableHead>{t("nodeForm.isDefault")}</TableHead>
                    <TableHead className="w-12"><span className="sr-only">{t("common.actions")}</span></TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {services.map((svc) => (
                    <TableRow key={svc.id}>
                      <TableCell>
                        <Badge variant="secondary" className="text-xs">
                          {serviceTypeLabel(svc.service_type)}
                        </Badge>
                      </TableCell>
                      <TableCell>{svc.engine || NO_VALUE}</TableCell>
                      <TableCell>{svc.protocol}</TableCell>
                      <TableCell>{svc.host}</TableCell>
                      <TableCell>{svc.port}</TableCell>
                      <TableCell>{svc.is_default ? t("common.yes") : ""}</TableCell>
                      <TableCell>
                        <IconButton tooltip={t("common.delete")} onClick={() => setDeleteServiceTarget(svc)}>
                          <Trash2 className="h-3.5 w-3.5" />
                        </IconButton>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </CardContent>
        </Card>
      )}

      {isEdit && id && <BootstrapCard nodeId={id} agentUrl={agentUrl} onBootstrapped={handleBootstrapped} />}

      <AlertDialog open={!!deleteServiceTarget} onOpenChange={(open) => !open && !deletingService && setDeleteServiceTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("nodeForm.deleteServiceTitle", { type: deleteServiceTarget ? serviceTypeLabel(deleteServiceTarget.service_type) : "" })}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("nodeForm.deleteServiceDescription")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deletingService}>{t("common.cancel")}</AlertDialogCancel>
            {/* preventDefault keeps the dialog open until the server answers, so a failure can be retried from it. */}
            <AlertDialogAction
              variant="destructive"
              disabled={deletingService}
              onClick={(e) => {
                e.preventDefault();
                void handleDeleteService();
              }}
            >
              {deletingService ? t("nodeForm.serviceDeleting") : t("common.delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

// BootstrapCard wraps the two admin-facing bootstrap endpoints.
// Step 1: issue a short-lived token, surface it + the install snippet
// so the operator can paste it into the agent's bootstrap config and
// start the agent. Step 2: once the agent is running, trigger the
// handshake against it with the same token. Works in either order
// (the operator can re-paste their own token into the Run form if
// they lost the first response) but the common path is issue → start
// agent → run.
//
// Lives in this file because it's tightly coupled to a single node
// row's lifecycle; a separate page would add routing without buying
// anything.
function BootstrapCard({ nodeId, agentUrl, onBootstrapped }: { nodeId: string; agentUrl: string; onBootstrapped: () => void }) {
  const { t } = useTranslation();
  const [issuing, setIssuing] = useState(false);
  const [issued, setIssued] = useState<BootstrapTokenResponse | null>(null);
  const [token, setToken] = useState("");
  const [running, setRunning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);

  const issue = async () => {
    setIssuing(true);
    setError(null);
    try {
      const res = await nodesApi.issueBootstrapToken(nodeId);
      if (res.data) {
        setIssued(res.data);
        setToken(res.data.token);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
    setIssuing(false);
  };

  const run = async () => {
    if (!token) {
      setError(t("bootstrap.tokenRequired"));
      return;
    }
    setRunning(true);
    setError(null);
    setDone(false);
    try {
      await nodesApi.runBootstrap(nodeId, token);
      onBootstrapped();
      setDone(true);
      toast.success(t("bootstrap.complete"));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
    setRunning(false);
  };

  const copy = async (text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(t("bootstrap.copied", { label }));
    } catch {
      toast.error(t("bootstrap.copyFailed"));
    }
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("bootstrap.title")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <p className="text-sm text-muted-foreground">{t("bootstrap.intro")}</p>

        {!agentUrl && (
          <div className="rounded border border-amber-500 bg-amber-500/10 p-3 text-xs text-amber-900 dark:text-amber-200">
            {t("bootstrap.noAgentUrl")}
          </div>
        )}

        <div className="space-y-2">
          <div className="flex items-center justify-between">
            <div>
              <div className="text-sm font-medium">{t("bootstrap.step1Title")}</div>
              <div className="text-xs text-muted-foreground">{t("bootstrap.step1Desc")}</div>
            </div>
            <Button size="sm" onClick={issue} disabled={issuing}>
              <KeyRound className="h-4 w-4 mr-1" />
              {issuing ? t("common.loading") : t("bootstrap.issueToken")}
            </Button>
          </div>
          {issued && (
            <div className="space-y-2 rounded border p-3 text-xs bg-muted/30">
              <div>
                <div className="flex items-center justify-between">
                  <span className="text-muted-foreground">{t("bootstrap.token")}</span>
                  <IconButton tooltip={t("bootstrap.copy")} onClick={() => copy(issued.token, t("bootstrap.token"))}>
                    <Copy className="h-3.5 w-3.5" />
                  </IconButton>
                </div>
                <div className="font-mono break-all">{issued.token}</div>
              </div>
              <div>
                <div className="flex items-center justify-between">
                  <span className="text-muted-foreground">{t("bootstrap.fingerprint")}</span>
                  <IconButton tooltip={t("bootstrap.copy")} onClick={() => copy(issued.ca_fingerprint, t("bootstrap.fingerprint"))}>
                    <Copy className="h-3.5 w-3.5" />
                  </IconButton>
                </div>
                <div className="font-mono break-all">{issued.ca_fingerprint}</div>
              </div>
              <div>
                <div className="flex items-center justify-between">
                  <span className="text-muted-foreground">{t("bootstrap.snippet")}</span>
                  <IconButton tooltip={t("bootstrap.copy")} onClick={() => copy(issued.install_snippet, t("bootstrap.snippet"))}>
                    <Copy className="h-3.5 w-3.5" />
                  </IconButton>
                </div>
                <pre className="font-mono text-xs bg-background border rounded p-2 whitespace-pre-wrap">{issued.install_snippet}</pre>
              </div>
              <div className="text-muted-foreground">
                {t("bootstrap.ttlMinutes", { count: Math.floor(issued.ttl_seconds / 60) })}
              </div>
            </div>
          )}
        </div>

        <div className="space-y-2 border-t pt-4">
          <div>
            <div className="text-sm font-medium">{t("bootstrap.step2Title")}</div>
            <div className="text-xs text-muted-foreground">{t("bootstrap.step2Desc")}</div>
          </div>
          <Label htmlFor="bootstrapToken">{t("bootstrap.tokenField")}</Label>
          <Input
            id="bootstrapToken"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            placeholder={t("bootstrap.tokenFieldPlaceholder")}
            className="font-mono text-xs"
          />
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={run} disabled={running || !agentUrl}>
              <PlayCircle className="h-4 w-4 mr-1" />
              {running ? t("bootstrap.running") : t("bootstrap.runBootstrap")}
            </Button>
            {done && (
              <span className="inline-flex items-center gap-1 text-sm text-green-700 dark:text-green-400">
                <CheckCircle2 className="h-4 w-4" />
                {t("bootstrap.complete")}
              </span>
            )}
          </div>
        </div>

        {error && (
          <div role="alert" className="rounded border border-destructive bg-destructive/10 p-3 text-xs text-destructive">
            {error}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

// PROVISION_STATE_ORDER drives the visual progress bar — each
// step lights up as the state machine advances. Manual nodes
// never appear in this card so we don't need to handle the
// "ready-from-the-start" edge case here.
const PROVISION_STATE_ORDER = [
  "pending",
  "creating",
  "cloud_init",
  "registering",
  "ready",
] as const;

function provisionStateIndex(s: string): number {
  return PROVISION_STATE_ORDER.findIndex((v) => v === s);
}

// ProvisionCard surfaces the auto-provisioning lifecycle for a
// node: where in the state machine it is, the operator-pasteable
// install command, the provider's VM id for cross-reference, and
// retry/destroy controls. Polls every 5s while in flight.
function ProvisionCard({
  nodeId,
  provisionState,
  provisionError,
  providerVMID,
  onStateChanged,
  onNodePolled,
}: {
  nodeId: string;
  provisionState: string;
  provisionError: string;
  providerVMID: string;
  onStateChanged: (state: string, err: string) => void;
  onNodePolled: (node: Node, readAt: number) => void;
}) {
  const { t } = useTranslation();
  const [installCmd, setInstallCmd] = useState<string>("");
  const [installURL, setInstallURL] = useState<string>("");
  const [installError, setInstallError] = useState<string>("");
  const [retrying, setRetrying] = useState(false);
  const [preflight, setPreflight] = useState<PreflightCheck[]>([]);

  const inFlight =
    provisionState && provisionState !== "ready" && provisionState !== "error";

  // Poll for state changes + the in-memory install command. The
  // install command may be absent (panel restart) — operator
  // clicks Retry to re-mint, which the panel returns inline.
  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    async function poll() {
      const readAt = performance.now();
      try {
        const [node, cmd, pre] = await Promise.all([
          nodesApi.get(nodeId),
          nodesApi.installCommand(nodeId).catch(() => null),
          nodesApi.preflight(nodeId).catch(() => null),
        ]);
        if (cancelled) return;
        const n = node.data?.node;
        if (n) {
          onStateChanged(n.provision_state || "", n.provision_error || "");
          onNodePolled(n, readAt);
        }
        if (cmd?.data) {
          setInstallCmd(cmd.data.install_command);
          setInstallURL(cmd.data.install_url);
          setInstallError("");
        } else {
          // No command means panel-restart-mid-flight or
          // already-bootstrapped. Don't render the install
          // panel; the state badge tells the rest of the story.
          setInstallCmd("");
        }
        if (pre?.data) {
          setPreflight(pre.data);
        }
      } catch {
        // Best-effort; keep polling.
      }
      const stillInFlight =
        provisionState && provisionState !== "ready" && provisionState !== "error";
      if (stillInFlight && !cancelled) {
        timer = setTimeout(poll, 5000);
      }
    }
    void poll();
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
    };
    // We deliberately depend on provisionState so the effect
    // re-arms when the parent updates it. Polling stops as soon
    // as the state lands on `ready` or `error`.
  }, [nodeId, provisionState, onStateChanged, onNodePolled]);

  async function copy(value: string, label: string) {
    try {
      await navigator.clipboard.writeText(value);
      toast.success(t("provision.copied", { label }));
    } catch {
      toast.error(t("provision.copyFailed"));
    }
  }

  async function retry() {
    setRetrying(true);
    setInstallError("");
    try {
      const r = await nodesApi.retryProvision(nodeId);
      if (r.data?.install_command) {
        setInstallCmd(r.data.install_command);
        setInstallURL(r.data.install_url);
        // The server restarted the run; leave the error state so polling resumes.
        onStateChanged("pending", "");
        toast.success(t("provision.retryQueued"));
      }
    } catch (err) {
      // Refusals without errors.* text share the node list's wording.
      const key = `nodes.errors.${apiErrorCode(err)}`;
      setInstallError(i18n.exists(key) ? t(key) : err instanceof Error ? err.message : String(err));
    } finally {
      setRetrying(false);
    }
  }

  const idx = provisionStateIndex(provisionState);
  const stepLabels: Record<(typeof PROVISION_STATE_ORDER)[number], string> = {
    pending: t("nodes.provisionPending"),
    creating: t("nodes.provisionCreating"),
    cloud_init: t("nodes.provisionCloudInit"),
    registering: t("nodes.provisionRegistering"),
    ready: t("nodes.provisionReady"),
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">
          {t("provision.title")}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        {/* Progress strip — five chips reflecting PROVISION_STATE_ORDER */}
        <div className="flex items-center gap-1 text-xs">
          {PROVISION_STATE_ORDER.map((step, i) => (
            <div key={step} className="flex items-center gap-1">
              <div
                className={
                  "px-2 py-1 rounded font-medium " +
                  (i < idx
                    ? "bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300"
                    : i === idx
                    ? provisionState === "error"
                      ? "bg-destructive/15 text-destructive"
                      : "bg-blue-100 text-blue-800 dark:bg-blue-950 dark:text-blue-300"
                    : "bg-muted text-muted-foreground")
                }
              >
                {stepLabels[step]}
              </div>
              {i < PROVISION_STATE_ORDER.length - 1 && (
                <ChevronRight className="h-3 w-3 text-muted-foreground" aria-hidden="true" />
              )}
            </div>
          ))}
          {provisionState === "error" && (
            <Badge variant="destructive" className="ml-2 text-xs">{t("nodes.provisionError")}</Badge>
          )}
        </div>

        {provisionError && (
          <div role="alert" className="rounded border border-destructive bg-destructive/10 p-3 text-xs text-destructive">
            <div className="font-semibold">{t("provision.errorLabel")}</div>
            <div className="mt-1 font-mono break-all">{provisionError}</div>
          </div>
        )}

        {providerVMID && (
          <div className="text-xs text-muted-foreground">
            {t("provision.providerVMID")}:{" "}
            <span className="font-mono text-foreground">{providerVMID}</span>
          </div>
        )}

        {/* Install command — only shown while waiting on the agent */}
        {inFlight && installCmd && (
          <div className="rounded-md border bg-muted/40 p-3 space-y-2">
            <div className="flex items-center justify-between">
              <div className="text-sm font-medium">
                {t("provision.installCmdTitle")}
              </div>
              <IconButton
                tooltip={t("provision.copyCmd")}
                onClick={() => copy(installCmd, t("provision.installCmdTitle"))}
              >
                <Copy className="h-3.5 w-3.5" />
              </IconButton>
            </div>
            <div className="text-xs text-muted-foreground">
              {t("provision.installCmdHint")}
            </div>
            <pre className="rounded bg-background border px-3 py-2 text-xs font-mono overflow-x-auto whitespace-pre-wrap break-all">{installCmd}</pre>
            {installURL && (
              <div className="text-xs text-muted-foreground">
                {t("provision.installURL")}:{" "}
                <a className="underline" href={installURL} target="_blank" rel="noopener noreferrer">
                  {installURL}
                </a>
              </div>
            )}
          </div>
        )}

        {provisionState === "error" && (
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={retry} disabled={retrying}>
              <PlayCircle className="h-4 w-4 mr-1" />
              {retrying ? t("provision.retrying") : t("provision.retry")}
            </Button>
          </div>
        )}

        {!installCmd && inFlight && (
          <div className="text-xs text-muted-foreground">
            {t("provision.tokenLost")}
            <div className="mt-2">
              <Button size="sm" variant="outline" onClick={retry} disabled={retrying}>
                <KeyRound className="h-4 w-4 mr-1" />
                {t("provision.mintToken")}
              </Button>
            </div>
          </div>
        )}

        {installError && (
          <div role="alert" className="rounded border border-destructive bg-destructive/10 p-3 text-xs text-destructive">{installError}</div>
        )}

        {preflight.length > 0 && <PreflightChecklist checks={preflight} />}
      </CardContent>
    </Card>
  );
}

// PreflightChecklist renders a vertical list of readiness checks
// with status icons, the raw probe detail, and an operator-action
// hint when the check failed. Pass = green check, warn = amber
// triangle, fail = red X, pending = spinning loader. Hints render
// as a sub-line so the operator can act without leaving the page.
function PreflightChecklist({ checks }: { checks: PreflightCheck[] }) {
  const { t } = useTranslation();
  // The server names its checks in English; the ones known here follow the panel language.
  const checkNames: Record<string, string> = {
    "DNS A record": t("provision.check.dnsA"),
    "Reverse DNS": t("provision.check.reverseDns"),
    "Mail DNSBL": t("provision.check.mailDnsbl"),
    "SRS domain SPF": t("provision.check.srsSpf"),
    "Agent reachable": t("provision.check.agentReachable"),
    "Provider VM state": t("provision.check.providerVm"),
  };
  const statusNames: Record<string, string> = {
    ok: t("provision.checkStatus.ok"),
    warn: t("provision.checkStatus.warn"),
    fail: t("provision.checkStatus.fail"),
    pending: t("provision.checkStatus.pending"),
  };
  return (
    <div className="rounded-md border bg-muted/20 p-3 space-y-2">
      <div className="text-sm font-medium">
        {t("provision.preflightTitle")}
      </div>
      <ul className="space-y-2 text-sm">
        {checks.map((c) => (
          <li key={c.name} className="flex items-start gap-2">
            <span className="mt-0.5 shrink-0">
              {c.status === "ok" && <CheckCircle2 className="h-4 w-4 text-green-600 dark:text-green-400" />}
              {c.status === "warn" && <AlertTriangle className="h-4 w-4 text-amber-600 dark:text-amber-400" />}
              {c.status === "fail" && <XCircle className="h-4 w-4 text-destructive" />}
              {c.status === "pending" && <Loader2 className="h-4 w-4 text-muted-foreground animate-spin" />}
              {/* The icon alone says nothing to a screen reader. */}
              <span className="sr-only">{statusNames[c.status]}</span>
            </span>
            <div className="flex-1 min-w-0">
              <div className="flex items-center gap-2">
                <span className="font-medium">{checkNames[c.name] ?? c.name}</span>
                {c.detail && (
                  <span className="text-xs text-muted-foreground font-mono break-all">{c.detail}</span>
                )}
              </div>
              {c.hint && (
                <div className="text-xs text-muted-foreground mt-0.5">{c.hint}</div>
              )}
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}
