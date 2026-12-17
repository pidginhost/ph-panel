import { useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { resellers as resellersApi, plans as plansApi, nodes as nodesApi, type ResellerWhitelabel } from "../../lib/api/admin";
import { fetchAllPages } from "@phpanel/core-shared/lib/api/client";
import { formatMB } from "@phpanel/core-shared/lib/format";
import type { Plan, Node } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Separator } from "@phpanel/ui/components/separator";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ArrowLeft, Loader2 } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

// The key gives each record, and the empty create form, its own state.
export function ResellerFormPage() {
  const { id } = useParams();
  return <ResellerForm key={id ?? "new"} />;
}

function ResellerForm() {
  const { t } = useTranslation();
  const { id } = useParams();
  const navigate = useNavigate();
  const isEdit = !!id;

  const [username, setUsername] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [planId, setPlanId] = useState("");
  const [allowedNodeIds, setAllowedNodeIds] = useState<string[]>([]);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [attempt, setAttempt] = useState(0);

  const [plansList, setPlansList] = useState<Plan[]>([]);
  const [nodesList, setNodesList] = useState<(Node & { account_count: number })[]>([]);
  const [resellerIds, setResellerIds] = useState<Set<string>>(new Set());

  // Whitelabel state
  const [wl, setWl] = useState<Partial<ResellerWhitelabel>>({});
  const [wlSubmitting, setWlSubmitting] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setLoadError("");
    const promises: Promise<unknown>[] = [
      fetchAllPages(plansApi.list, controller.signal).then(setPlansList),
      fetchAllPages(nodesApi.list, controller.signal).then(setNodesList),
      fetchAllPages(resellersApi.list, controller.signal).then((rows) => setResellerIds(new Set(rows.map((r) => r.id)))),
    ];

    if (id) {
      promises.push(
        resellersApi.get(id).then((r) => {
          if (r.data) {
            setUsername(r.data.username);
            setEmail(r.data.email);
            setDisplayName(r.data.display_name || "");
            setPlanId(r.data.plan_id || "");
            setAllowedNodeIds(r.data.allowed_node_ids || []);
          }
        }),
        resellersApi.getWhitelabel(id).then((r) => {
          if (r.data) setWl(r.data);
        }),
      );
    }

    Promise.all(promises).catch((err: unknown) => {
      if (!controller.signal.aborted) setLoadError(err instanceof Error ? err.message : String(err));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => { controller.abort(); };
  }, [id, attempt]);

  function toggleNode(nodeId: string) {
    setAllowedNodeIds((prev) =>
      prev.includes(nodeId)
        ? prev.filter((n) => n !== nodeId)
        : [...prev, nodeId],
    );
  }

  // DNS-only nodes never host accounts and the server refuses them, so one saved earlier is dropped.
  const accountNodes = nodesList.filter((n) => n.node_type !== "dns_only");
  const dnsOnlyIds = new Set(nodesList.filter((n) => n.node_type === "dns_only").map((n) => n.id));
  const hostingNodeIds = allowedNodeIds.filter((nodeId) => !dnsOnlyIds.has(nodeId));

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    // The server answers a bad length with untranslated text, so it is checked here. bcrypt stores at most 72 bytes.
    if (password && Array.from(password).length < 6) {
      setError(t("resellerForm.passwordTooShort"));
      return;
    }
    if (new TextEncoder().encode(password).length > 72) {
      setError(t("resellerForm.passwordTooLong"));
      return;
    }
    setSubmitting(true);
    try {
      if (isEdit) {
        await resellersApi.update(id, {
          email,
          display_name: displayName,
          plan_id: planId || undefined,
          allowed_node_ids: hostingNodeIds,
          // An empty password leaves the login alone.
          ...(password ? { password } : {}),
        });
        setPassword("");
        // Stay here: the whitelabel card below saves on its own and may hold unsaved edits.
        toast.success(t("resellerForm.resellerUpdated"));
      } else {
        await resellersApi.create({
          username,
          email,
          password,
          display_name: displayName,
          plan_id: planId,
          allowed_node_ids: hostingNodeIds,
        } as Parameters<typeof resellersApi.create>[0]);
        toast.success(t("resellerForm.resellerCreated"));
        navigate("/resellers");
      }
    } catch (err) {
      const message = err instanceof Error ? err.message : t("resellerForm.saveFailed");
      setError(message);
      toast.error(message);
    } finally {
      setSubmitting(false);
    }
  }

  async function handleWhitelabelSave() {
    if (!id) return;
    setWlSubmitting(true);
    try {
      await resellersApi.updateWhitelabel(id, wl);
      toast.success(t("resellerForm.whitelabelSaved"));
    } catch (err) {
      // The panel explains a refused client hostname (malformed, one of
      // its own names, or claimed by someone else); show that, not a
      // generic failure.
      toast.error(err instanceof Error && err.message ? err.message : t("resellerForm.whitelabelFailed"));
    } finally {
      setWlSubmitting(false);
    }
  }

  if (loading) return <PageLoader />;

  const header = (
    <div className="flex items-center gap-2 mb-4">
      <Button variant="ghost" size="icon-sm" aria-label={t("resellerForm.back")} onClick={() => navigate("/resellers")}>
        <ArrowLeft className="h-4 w-4" />
      </Button>
      <h2 className="text-2xl font-bold">{isEdit ? t("resellerForm.editReseller") : t("resellerForm.createReseller")}</h2>
    </div>
  );

  // A failed load must not fall through to an empty form: saving it would overwrite the reseller.
  if (loadError) {
    return (
      <div>
        {header}
        <ErrorBanner message={loadError} onRetry={() => setAttempt((n) => n + 1)} />
      </div>
    );
  }

  // Owner-made plans carry the owner's id, so only plans of a listed reseller are excluded (deleted resellers are not listed).
  const systemPlans = plansList.filter((p) => !resellerIds.has(p.created_by ?? ""));

  return (
    <div>
      {header}

      <div className="max-w-2xl space-y-6">
        {/* Reseller details */}
        <Card>
          <CardHeader>
            <CardTitle>{t("resellerForm.resellerDetails")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form onSubmit={handleSubmit} className="space-y-4">
              {error && (
                <div role="alert" className="text-sm text-destructive bg-destructive/10 rounded-md p-2">{error}</div>
              )}
              {!isEdit && (
                <div className="space-y-1.5">
                  <Label htmlFor="username">{t("resellerForm.username")}</Label>
                  <Input id="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
                </div>
              )}
              <div className="space-y-1.5">
                <Label htmlFor="email">{t("resellerForm.email")}</Label>
                <Input id="email" type="email" value={email} onChange={(e) => setEmail(e.target.value)} required />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="password">{isEdit ? t("resellerForm.newPasswordLabel") : t("resellerForm.password")}</Label>
                <Input id="password" type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" required={!isEdit} />
                {isEdit && <p className="text-xs text-muted-foreground">{t("resellerForm.newPasswordHint")}</p>}
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="displayName">{t("resellerForm.displayName")}</Label>
                <Input id="displayName" value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
              </div>

              <Separator />

              {/* Plan — required */}
              <div className="space-y-1.5">
                <Label htmlFor="resellerPlan">{t("resellerForm.plan")} *</Label>
                <Select value={planId} onValueChange={setPlanId} required>
                  <SelectTrigger id="resellerPlan">
                    <SelectValue placeholder={t("resellerForm.selectPlan")} />
                  </SelectTrigger>
                  <SelectContent>
                    {systemPlans.map((p) => (
                      <SelectItem key={p.id} value={p.id}>
                        {t("resellerForm.planOption", { name: p.kind === "static" ? p.name + " (" + t("nodeForm.nodeTypeStatic") + ")" : p.name, disk: formatMB(p.disk_space_mb), count: p.max_domains })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <p className="text-xs text-muted-foreground">{t("resellerForm.planHint")}</p>
              </div>

              {/* Allowed nodes — optional */}
              <div className="space-y-2">
                <Label>{t("resellerForm.allowedNodes")}</Label>
                <p className="text-xs text-muted-foreground">{t("resellerForm.allowedNodesHint")}</p>
                {accountNodes.length === 0 ? (
                  <p className="text-xs text-muted-foreground italic">{t("resellerForm.noNodes")}</p>
                ) : (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 pt-1">
                    {accountNodes.map((node) => (
                      <label
                        key={node.id}
                        className="flex items-center gap-2 px-3 py-2 rounded-md border cursor-pointer hover:bg-accent/50 transition-colors"
                      >
                        <Checkbox
                          checked={allowedNodeIds.includes(node.id)}
                          onCheckedChange={() => toggleNode(node.id)}
                        />
                        <div className="min-w-0">
                          <span className="text-sm font-medium">{node.name}</span>
                          {node.node_type === "static" && <span className="text-xs text-muted-foreground">{t("nodeForm.nodeTypeStatic")}</span>}
                          <span className="text-xs text-muted-foreground ml-2">{node.hostname}</span>
                        </div>
                      </label>
                    ))}
                  </div>
                )}
              </div>

              <div className="flex justify-end gap-2 pt-2">
                <Button variant="outline" type="button" onClick={() => navigate("/resellers")}>{t("common.cancel")}</Button>
                <Button type="submit" disabled={submitting || !planId}>
                  {submitting ? t("common.saving") : isEdit ? t("resellerForm.updateReseller") : t("resellerForm.createReseller")}
                </Button>
              </div>
            </form>
          </CardContent>
        </Card>

        {/* Whitelabel — only when editing */}
        {isEdit && (
          <Card>
            <CardHeader>
              <CardTitle>{t("resellerForm.whitelabel")}</CardTitle>
              <CardDescription>{t("resellerForm.whitelabelDescription")}</CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="space-y-1.5">
                <Label htmlFor="clientHostname">{t("resellerForm.clientHostname")}</Label>
                <Input
                  id="clientHostname"
                  value={wl.client_hostname || ""}
                  onChange={(e) => setWl({ ...wl, client_hostname: e.target.value })}
                  placeholder={t("resellerForm.clientHostnamePlaceholder")}
                />
                <p className="text-xs text-muted-foreground">{t("resellerForm.clientHostnameHint")}</p>
              </div>

              <Separator />

              <div className="space-y-1.5">
                <Label htmlFor="wlBrandName">{t("resellerForm.brandName")}</Label>
                <Input id="wlBrandName" value={wl.brand_name || ""} onChange={(e) => setWl({ ...wl, brand_name: e.target.value })} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="wlLogoUrl">{t("resellerForm.logoUrl")}</Label>
                <Input id="wlLogoUrl" value={wl.logo_url || ""} onChange={(e) => setWl({ ...wl, logo_url: e.target.value })} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="wlPrimaryColor">{t("resellerForm.primaryColor")}</Label>
                <div className="flex items-center gap-2">
                  <Input id="wlPrimaryColor" value={wl.primary_color || ""} onChange={(e) => setWl({ ...wl, primary_color: e.target.value })} placeholder="#4F46E5" className="flex-1" />
                  {wl.primary_color && <div className="h-9 w-9 rounded-md border shrink-0" style={{ backgroundColor: wl.primary_color }} />}
                </div>
              </div>

              <Separator />

              <div className="space-y-1.5">
                <Label htmlFor="wlContactEmail">{t("resellerForm.contactEmail")}</Label>
                <Input id="wlContactEmail" type="email" value={wl.contact_email || ""} onChange={(e) => setWl({ ...wl, contact_email: e.target.value })} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="wlContactPhone">{t("resellerForm.contactPhone")}</Label>
                <Input id="wlContactPhone" value={wl.contact_phone || ""} onChange={(e) => setWl({ ...wl, contact_phone: e.target.value })} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="wlContactUrl">{t("resellerForm.contactUrl")}</Label>
                <Input id="wlContactUrl" value={wl.contact_url || ""} onChange={(e) => setWl({ ...wl, contact_url: e.target.value })} />
              </div>

              <div className="flex justify-end pt-2">
                <Button onClick={handleWhitelabelSave} disabled={wlSubmitting}>
                  {wlSubmitting && <Loader2 className="h-4 w-4 animate-spin mr-2" />}
                  {t("common.save")}
                </Button>
              </div>
            </CardContent>
          </Card>
        )}
      </div>
    </div>
  );
}
