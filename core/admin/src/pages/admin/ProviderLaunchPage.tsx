import { NodeTypeField } from "../../components/NodeTypeField";
import type { Node } from "@phpanel/core-shared/lib/types";
import { useEffect, useState } from "react";
import { useParams } from "react-router";
import { useTranslation } from "react-i18next";
import {
  providers as providersApi,
  nodes as nodesApi,
  type PreflightCheck,
  type Provider,
  type ProviderOption,
  type ProvisionSpec,
} from "../../lib/api/admin";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { ArrowLeft, Cloud, Copy, ExternalLink, CheckCircle2, AlertTriangle, XCircle, Loader2 } from "lucide-react";
import { Link } from "react-router";
import { providerTypeLabel } from "./ProvidersPage";

// ProviderLaunchPage is the "Add Node from Provider" wizard. Single
// page to keep the operator's mental model simple — provider is
// already chosen via the URL, so we just need name + image + size +
// optional region/SSH key/extras, then submit.
//
// On submit the panel returns the new node id and we redirect to
// the Nodes page; the operator polls there to see the state machine
// progress (creating → cloud_init → registering → ready).
export function ProviderLaunchPage() {
  const { t } = useTranslation();
  const { id } = useParams<{ id: string }>();

  const [provider, setProvider] = useState<Provider | null>(null);
  const [images, setImages] = useState<ProviderOption[]>([]);
  const [sizes, setSizes] = useState<ProviderOption[]>([]);
  const [regions, setRegions] = useState<ProviderOption[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadAttempt, setLoadAttempt] = useState(0);
  // Why an option list is missing, so an empty list is not mistaken for "none offered".
  const [listErrors, setListErrors] = useState<{ images?: string; sizes?: string; regions?: string }>({});
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Once the launch returns we surface a "next step" panel with
  // the install command + a link into the node detail page so
  // the operator can copy/paste on the VM and watch the state
  // machine progress.
  const [launched, setLaunched] = useState<{
    nodeID: string;
    installCommand: string;
    installURL: string;
  } | null>(null);

  // Form state. Image / size are pre-selected when the lists load
  // (most operators will go with the default — the wizard exists to
  // make non-default choices possible, not to force a click).
  const [nodeType, setNodeType] = useState<Node["node_type"]>("hosting");
  const [name, setName] = useState("");
  const [hostname, setHostname] = useState("");
  const [image, setImage] = useState("");
  const [size, setSize] = useState("");
  const [region, setRegion] = useState("");
  const [sshKeyID, setSSHKeyID] = useState("");
  const [extrasText, setExtrasText] = useState("");

  useEffect(() => {
    if (!id) return;
    let cancelled = false;
    async function load() {
      setLoading(true);
      setLoadError(null);
      const failed: { images?: string; sizes?: string; regions?: string } = {};
      const optional = (key: keyof typeof failed, list: Promise<{ data?: ProviderOption[] }>) =>
        list.catch((err: unknown) => {
          failed[key] = err instanceof Error ? err.message : String(err);
          return { data: [] as ProviderOption[] };
        });
      try {
        const [provs, imgs, szs, regs] = await Promise.all([
          providersApi.list(),
          optional("images", providersApi.listImages(id!)),
          optional("sizes", providersApi.listSizes(id!)),
          optional("regions", providersApi.listRegions(id!)),
        ]);
        if (cancelled) return;
        const found = (provs.data || []).find((p) => p.id === id) || null;
        setProvider(found);
        setListErrors(failed);
        setImages(imgs.data || []);
        setSizes(szs.data || []);
        setRegions(regs.data || []);
        // Pre-select first image / size if available so the form
        // is submittable without an extra click.
        if ((imgs.data?.length || 0) > 0) setImage(imgs.data![0].id);
        if ((szs.data?.length || 0) > 0) setSize(szs.data![0].id);
      } catch (err) {
        if (!cancelled) setLoadError(err instanceof Error ? err.message : "");
      } finally {
        if (!cancelled) setLoading(false);
      }
    }
    void load();
    return () => {
      cancelled = true;
    };
  }, [id, loadAttempt]);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    if (!id) return;
    setError(null);
    // Extras: each non-empty `key=value` line lands in the
    // provider-specific Extras map. PidginHost reads e.g.
    // `project=my-project` and `fw_rules_set=default-vps`.
    const extras: Record<string, string> = {};
    for (const line of extrasText.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const eq = trimmed.indexOf("=");
      // A dropped line would launch a paid server without the option.
      if (eq < 1) {
        setError(t("providerLaunch.extrasInvalidLine", { line: trimmed }));
        return;
      }
      extras[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1).trim();
    }
    setSubmitting(true);
    try {
      const spec: ProvisionSpec = {
        ...(nodeType !== "hosting" && { node_type: nodeType }),
        provider_id: id,
        hostname,
        image,
        size,
        region: region || undefined,
        ssh_key_id: sshKeyID || undefined,
        extras: Object.keys(extras).length ? extras : undefined,
      };
      const r = await providersApi.launchNode(id, { name, spec });
      if (r.data?.node_id) {
        setLaunched({
          nodeID: r.data.node_id,
          installCommand: r.data.install_command,
          installURL: r.data.install_url,
        });
        toast.success(t("providerLaunch.queued"));
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  }

  async function copy(value: string) {
    try {
      await navigator.clipboard.writeText(value);
      toast.success(t("common.copied", { value: t("providerLaunch.installCmd") }));
    } catch {
      toast.error(t("common.copyFailed"));
    }
  }

  if (launched) {
    return <LaunchedView launched={launched} copy={copy} />;
  }

  if (loading) return <PageLoader />;
  if (!provider) {
    return (
      <div className="space-y-4">
        <Button asChild variant="ghost" size="sm">
          <Link to="/providers">
            <ArrowLeft className="h-4 w-4 mr-1" />
            {t("common.back")}
          </Link>
        </Button>
        {loadError !== null ? (
          <ErrorBanner
            message={loadError ? `${t("providerLaunch.loadFailed")}: ${loadError}` : t("providerLaunch.loadFailed")}
            onRetry={() => setLoadAttempt((n) => n + 1)}
          />
        ) : (
          <p className="text-sm text-muted-foreground">{t("providerLaunch.notFound")}</p>
        )}
      </div>
    );
  }

  return (
    <div className="max-w-2xl space-y-4">
      <Button asChild variant="ghost" size="sm">
        <Link to="/providers">
          <ArrowLeft className="h-4 w-4 mr-1" />
          {t("common.back")}
        </Link>
      </Button>

      <div>
        <h2 className="text-2xl font-bold flex items-center gap-2">
          <Cloud className="h-6 w-6 text-primary" />
          {t("providerLaunch.title")}
        </h2>
        <p className="text-sm text-muted-foreground mt-1">
          {t("providerLaunch.subtitle", { provider: provider.name })}
        </p>
      </div>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("providerLaunch.specTitle")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form className="space-y-4" onSubmit={submit}>
            <NodeTypeField value={nodeType} onChange={setNodeType} />
            <div className="grid grid-cols-2 gap-4">
              <div className="space-y-1.5">
                <Label htmlFor="node-name">{t("providerLaunch.nodeName")}</Label>
                <Input
                  id="node-name"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="node-1"
                  required
                />
                <p className="text-xs text-muted-foreground">
                  {t("providerLaunch.nodeNameHint")}
                </p>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="node-hostname">{t("providerLaunch.hostname")}</Label>
                <Input
                  id="node-hostname"
                  value={hostname}
                  onChange={(e) => setHostname(e.target.value)}
                  placeholder="node1.example.com"
                  required
                />
                <p className="text-xs text-muted-foreground">
                  {t("providerLaunch.hostnameHint")}
                </p>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="node-image">{t("providerLaunch.image")}</Label>
              {images.length === 0 ? (
                <Input
                  id="node-image"
                  value={image}
                  onChange={(e) => setImage(e.target.value)}
                  placeholder="ubuntu-24-04"
                  required
                />
              ) : (
                <Select value={image} onValueChange={setImage} required>
                  <SelectTrigger id="node-image" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {images.map((opt) => (
                      <SelectItem key={opt.id} value={opt.id}>
                        {opt.label}{opt.description ? ` - ${opt.description}` : ""}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              {listErrors.images && (
                <p className="text-xs text-destructive">
                  {t("providerLaunch.imagesLoadFailed", { provider: provider.name, message: listErrors.images })}
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="node-size">{t("providerLaunch.size")}</Label>
              {sizes.length === 0 ? (
                <Input
                  id="node-size"
                  value={size}
                  onChange={(e) => setSize(e.target.value)}
                  placeholder="cloud-vps-1"
                  required
                />
              ) : (
                <Select value={size} onValueChange={setSize} required>
                  <SelectTrigger id="node-size" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {sizes.map((opt) => (
                      <SelectItem key={opt.id} value={opt.id}>
                        {opt.label}{opt.description ? ` - ${opt.description}` : ""}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              {listErrors.sizes && (
                <p className="text-xs text-destructive">
                  {t("providerLaunch.sizesLoadFailed", { provider: provider.name, message: listErrors.sizes })}
                </p>
              )}
            </div>

            {regions.length > 0 && (
              <div className="space-y-1.5">
                <Label htmlFor="node-region">{t("providerLaunch.region")}</Label>
                {/* Radix Select has no empty item value; "auto" stands for no region. */}
                <Select value={region || "auto"} onValueChange={(v) => setRegion(v === "auto" ? "" : v)}>
                  <SelectTrigger id="node-region" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="auto">
                      {t("providerLaunch.regionAuto")}
                    </SelectItem>
                    {regions.map((opt) => (
                      <SelectItem key={opt.id} value={opt.id}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            )}
            {listErrors.regions && (
              <p className="text-xs text-destructive">
                {t("providerLaunch.regionsLoadFailed", { provider: provider.name, message: listErrors.regions })}
              </p>
            )}

            <div className="space-y-1.5">
              <Label htmlFor="node-ssh">
                {t("providerLaunch.sshKey")}
              </Label>
              <Input
                id="node-ssh"
                value={sshKeyID}
                onChange={(e) => setSSHKeyID(e.target.value)}
              />
              <p className="text-xs text-muted-foreground">
                {t("providerLaunch.sshKeyHint")}
              </p>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="node-extras">
                {t("providerLaunch.extras")}
              </Label>
              <textarea
                id="node-extras"
                className="w-full rounded-md border border-input bg-background px-3 py-1.5 text-sm font-mono h-20"
                value={extrasText}
                onChange={(e) => setExtrasText(e.target.value)}
                placeholder={"project=my-project\nfw_rules_set=default-vps"}
              />
              <p className="text-xs text-muted-foreground">
                {t("providerLaunch.extrasHint")}
              </p>
            </div>

            {error && (
              <Card role="alert" className="border-destructive bg-destructive/10">
                <CardContent className="pt-4 text-sm text-destructive">{error}</CardContent>
              </Card>
            )}

            <div className="flex items-center justify-between">
              <div className="flex items-center gap-2">
                <Badge variant="secondary" className="text-xs">{providerTypeLabel(provider.type)}</Badge>
                <span className="text-xs text-muted-foreground">{provider.name}</span>
              </div>
              <Button type="submit" disabled={submitting}>
                {submitting
                  ? t("providerLaunch.launching")
                  : t("providerLaunch.launch")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
    </div>
  );
}

const CHECK_KEYS: Record<string, string> = {
  ok: "providerLaunch.check.ok",
  warn: "providerLaunch.check.warn",
  fail: "providerLaunch.check.fail",
  pending: "providerLaunch.check.pending",
};

const STATE_KEYS: Record<string, string> = {
  pending: "providerLaunch.states.pending",
  creating: "providerLaunch.states.creating",
  cloud_init: "providerLaunch.states.cloud_init",
  registering: "providerLaunch.states.registering",
  ready: "providerLaunch.states.ready",
  error: "providerLaunch.states.error",
};

// LaunchedView is the post-submit screen that surfaces the
// install command + a live preflight panel + a small state
// strip. The same state machine renders on the node detail
// page; we duplicate-render here so the operator doesn't have
// to navigate away mid-paste to verify their DNS / firewall.
function LaunchedView({
  launched,
  copy,
}: {
  launched: { nodeID: string; installCommand: string; installURL: string };
  copy: (v: string) => void;
}) {
  const { t } = useTranslation();
  const [state, setState] = useState<string>("");
  const [provisionError, setProvisionError] = useState("");
  const [preflight, setPreflight] = useState<PreflightCheck[]>([]);

  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    async function poll() {
      let ended = false;
      try {
        const [n, pre] = await Promise.all([
          nodesApi.get(launched.nodeID),
          nodesApi.preflight(launched.nodeID).catch(() => null),
        ]);
        if (cancelled) return;
        if (n.data?.node) {
          const next = n.data.node.provision_state || "";
          setState(next);
          setProvisionError(n.data.node.provision_error || "");
          ended = next === "ready" || next === "error";
        }
        if (pre?.data) setPreflight(pre.data);
      } catch {
        // best-effort; keep polling
      }
      if (!cancelled && !ended) {
        timer = setTimeout(poll, 5000);
      }
    }
    void poll();
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
    };
  }, [launched.nodeID]);

  return (
    <div className="max-w-2xl space-y-4">
      <Button asChild variant="ghost" size="sm">
        <Link to="/providers">
          <ArrowLeft className="h-4 w-4 mr-1" />
          {t("common.back")}
        </Link>
      </Button>
      <div>
        <h2 className="text-2xl font-bold flex items-center gap-2">
          <Cloud className="h-6 w-6 text-primary" />
          {state === "error"
            ? t("providerLaunch.failedTitle")
            : t("providerLaunch.launchedTitle")}
        </h2>
        {state !== "error" && (
          <p className="text-sm text-muted-foreground mt-1">
            {t("providerLaunch.launchedSubtitle")}
          </p>
        )}
        {state && (
          <div className="mt-2 inline-flex items-center gap-1 text-xs">
            <span className="text-muted-foreground">
              {t("providerLaunch.state")}:
            </span>
            <span className="px-2 py-0.5 rounded bg-muted font-medium">
              {STATE_KEYS[state] ? t(STATE_KEYS[state]) : state}
            </span>
            {state === "ready" && (
              <CheckCircle2 className="h-4 w-4 text-green-600 dark:text-green-400" />
            )}
          </div>
        )}
      </div>

      {state === "error" && (
        <Card role="alert" className="border-destructive bg-destructive/10">
          <CardContent className="space-y-3 pt-4 text-sm text-destructive">
            <p className="font-medium">{t("providerLaunch.provisionFailed")}</p>
            {provisionError && <p>{provisionError}</p>}
            <Button size="sm" variant="outline" asChild>
              <Link to={`/nodes/${launched.nodeID}`}>{t("providerLaunch.openNodeRetry")}</Link>
            </Button>
          </CardContent>
        </Card>
      )}

      <Card>
        <CardHeader>
          <CardTitle className="text-base">
            {t("providerLaunch.installCmd")}
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          <pre className="rounded bg-muted/50 border px-3 py-2 text-xs font-mono overflow-x-auto whitespace-pre-wrap break-all">
            {launched.installCommand}
          </pre>
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={() => copy(launched.installCommand)}>
              <Copy className="h-4 w-4 mr-1" />
              {t("providerLaunch.copyCmd")}
            </Button>
            <Button size="sm" variant="outline" asChild>
              <Link to={`/nodes/${launched.nodeID}`}>
                <ExternalLink className="h-4 w-4 mr-1" />
                {t("providerLaunch.openNode")}
              </Link>
            </Button>
          </div>
          <p className="text-xs text-muted-foreground">
            {t("providerLaunch.tokenTTL")}
          </p>
        </CardContent>
      </Card>

      {preflight.length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">
              {t("providerLaunch.preflight")}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="space-y-2 text-sm">
              {preflight.map((c) => (
                <li key={c.name} className="flex items-start gap-2">
                  <span className="mt-0.5 shrink-0">
                    {c.status === "ok" && <CheckCircle2 className="h-4 w-4 text-green-600 dark:text-green-400" />}
                    {c.status === "warn" && <AlertTriangle className="h-4 w-4 text-amber-600 dark:text-amber-400" />}
                    {c.status === "fail" && <XCircle className="h-4 w-4 text-destructive" />}
                    {c.status === "pending" && <Loader2 className="h-4 w-4 text-muted-foreground animate-spin" />}
                    {CHECK_KEYS[c.status] && <span className="sr-only">{t(CHECK_KEYS[c.status])}</span>}
                  </span>
                  <div className="flex-1 min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="font-medium">{c.name}</span>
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
          </CardContent>
        </Card>
      )}
    </div>
  );
}
