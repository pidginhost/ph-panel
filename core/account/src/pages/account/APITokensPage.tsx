import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { apiTokens, domains } from "../../lib/api/account";
import type { APIToken } from "../../lib/api/account";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Textarea } from "@phpanel/ui/components/textarea";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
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
import { Plus, Trash2, Copy, Key, RotateCw } from "lucide-react";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatDate, formatRelativeTime } from "@phpanel/core-shared/lib/format";

const PERMISSION_SCOPES: { value: string; labelKey: string; impliedBy?: string }[] = [
  { value: "dns:read", labelKey: "apiTokens.scopeDnsRead", impliedBy: "dns:write" },
  { value: "dns:write", labelKey: "apiTokens.scopeDnsWrite" },
  { value: "files:read", labelKey: "apiTokens.scopeFilesRead", impliedBy: "files:write" },
  { value: "files:write", labelKey: "apiTokens.scopeFilesWrite" },
  { value: "db:read", labelKey: "apiTokens.scopeDbRead", impliedBy: "db:write" },
  { value: "db:write", labelKey: "apiTokens.scopeDbWrite" },
  { value: "sites:read", labelKey: "static.read", impliedBy: "sites:deploy" },
  { value: "sites:deploy", labelKey: "static.deploy" },
  { value: "account:read", labelKey: "apiTokens.scopeAccountRead" },
];

// Write scopes imply the matching read scope. The account API route
// policies (core/internal/api/account/handler.go) already let a write
// scope reach its area's reads; checking both keeps the form honest
// about what the token can do.
const WRITE_IMPLIES_READ: Record<string, string> = {
  "dns:write": "dns:read",
  "files:write": "files:read",
  "db:write": "db:read",
  "sites:deploy": "sites:read",
};

function isExpired(iso: string): boolean {
  return new Date(iso).getTime() < Date.now();
}

export function APITokensPage() {
  const { t } = useTranslation();
  const kind = useAccountKind();
  const [list, setList] = useState<APIToken[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");

  // Create form
  const [showForm, setShowForm] = useState(false);
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>([]);
  const [onlySite, setOnlySite] = useState(false);
  const [sites, setSites] = useState<{id:string; name:string}[]>([]);
  const [siteError, setSiteError] = useState("");
  useEffect(() => {
    if (!onlySite) return;
    let closed = false;
    domains.staticList().then(({data}) => {
      if (closed) return;
      setSites(data ?? []);
      if (!data?.length) setSiteError(t("static.noSites"));
    }).catch(err => { if (!closed) setSiteError(err.message || t("errors.domains_list_failed")); });
    return () => { closed = true; };
  }, [onlySite, t]);
  const [expiry, setExpiry] = useState("none");
  const [allowedIPsRaw, setAllowedIPsRaw] = useState("");
  const [submitting, setSubmitting] = useState(false);

  // Reveal + confirm state. `reveal` holds the one-shot plaintext +
  // the action that produced it ("created" vs "rotated") so the
  // modal can pick the right heading.
  const [reveal, setReveal] = useState<{ action: "created" | "rotated"; name: string; token: string } | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<APIToken | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [rotateTarget, setRotateTarget] = useState<APIToken | null>(null);
  const [rotating, setRotating] = useState(false);

  const load = async () => {
    setLoading(true);
    setLoadError("");
    try {
      const res = await apiTokens.list();
      setList(res.data || []);
    } catch (e) {
      setLoadError(e instanceof Error && e.message ? e.message : t("apiTokens.loadFailed"));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void load();
  }, []);

  const toggleFullAccess = () => {
    setScopes((prev) => (prev.includes("*") ? [] : ["*"]));
  };

  const toggleScope = (scope: string) => {
    setScopes((prev) => {
      const withoutStar = prev.filter((s) => s !== "*");
      if (withoutStar.includes(scope)) {
        // Removing a read scope also removes the matching write scope so the
        // user never ends up with "write without read" — same guard the
        // backend enforces.
        const writeForRead = Object.entries(WRITE_IMPLIES_READ).find(([, r]) => r === scope);
        if (writeForRead) return withoutStar.filter((s) => s !== scope && s !== writeForRead[0]);
        return withoutStar.filter((s) => s !== scope);
      }
      const impliedRead = WRITE_IMPLIES_READ[scope];
      if (impliedRead && !withoutStar.includes(impliedRead)) {
        return [...withoutStar, scope, impliedRead];
      }
      return [...withoutStar, scope];
    });
  };

  const resetForm = () => {
    setName("");
    setScopes([]);
    setOnlySite(false);
    setExpiry("none");
    setAllowedIPsRaw("");
    setShowForm(false);
  };

  // Parse the allowed-IPs textarea — accepts newlines OR commas; each
  // entry is trimmed. Empty string → []; the backend treats that as
  // "any origin".
  const parseAllowedIPs = (raw: string): string[] =>
    raw
      .split(/[,\n]+/)
      .map((s) => s.trim())
      .filter(Boolean);

  const submit = async () => {
    if (!name || scopes.length === 0) return;
    setSubmitting(true);
    try {
      const payload: { name: string; scopes: string[]; expires_in_days?: number; allowed_ips?: string[] } = {
        name,
        scopes,
      };
      if (expiry !== "none") payload.expires_in_days = parseInt(expiry, 10);
      const ips = parseAllowedIPs(allowedIPsRaw);
      if (ips.length > 0) payload.allowed_ips = ips;

      const res = await apiTokens.create(payload);
      if (res.data?.token) {
        setReveal({ action: "created", name: res.data.name, token: res.data.token });
      }
      resetForm();
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("apiTokens.createFailed"));
    } finally {
      setSubmitting(false);
    }
  };

  const confirmRotate = async () => {
    if (!rotateTarget) return;
    setRotating(true);
    try {
      const res = await apiTokens.rotate(rotateTarget.id);
      if (res.data?.token) {
        setReveal({ action: "rotated", name: res.data.name, token: res.data.token });
      }
      setRotateTarget(null);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t("apiTokens.rotateFailed"));
    } finally {
      setRotating(false);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await apiTokens.delete(deleteTarget.id);
      toast.success(t("apiTokens.deleted"));
      setDeleteTarget(null);
      await load();
    } catch (e) {
      toast.error(e instanceof Error && e.message ? e.message : t("apiTokens.deleteFailed"));
    } finally {
      setDeleting(false);
    }
  };

  const copyToClipboard = async (text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(t("apiTokens.copied", { label }));
    } catch {
      toast.error(t("apiTokens.copyFailed"));
    }
  };

  // The words the form uses for a scope; undefined for one this build does not know.
  const scopeName = (scope: string) => {
    if (scope === "*") return t("apiTokens.fullAccess");
    const known = PERMISSION_SCOPES.find((s) => s.value === scope);
    return known ? t(known.labelKey) : undefined;
  };

  const isFullAccess = scopes.includes("*");
  const canSubmit = name.trim().length > 0 && scopes.length > 0;

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between">
        <h2 className="text-2xl font-bold">{t("apiTokens.title")}</h2>
        <Button size="sm" onClick={() => setShowForm((s) => !s)}>
          <Plus className="h-4 w-4 mr-1" />
          {t("apiTokens.addToken")}
        </Button>
      </div>

      <p className="text-sm text-muted-foreground">{t("apiTokens.intro")}</p>

      {showForm && (
        <Card>
          <CardHeader>
            <CardTitle className="text-base">{t("apiTokens.addToken")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="space-y-1">
              <Label htmlFor="api-token-name">{t("apiTokens.name")}</Label>
              <Input
                id="api-token-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("apiTokens.namePlaceholder")}
              />
            </div>

            <div className="space-y-2" role="group" aria-labelledby="api-token-scopes">
              <Label id="api-token-scopes">{t("apiTokens.scopes")}</Label>
              <div className="flex items-center gap-2">
                <input
                  type="checkbox"
                  id="full-access"
                  disabled={onlySite}
                  checked={isFullAccess}
                  onChange={toggleFullAccess}
                />
                <label htmlFor="full-access" className="text-sm font-medium">
                  {t("apiTokens.fullAccess")}
                </label>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 pl-6">
                {PERMISSION_SCOPES.filter(s => kind === "hosting" || !/^(db|dns):/.test(s.value)).map((s) => (
                  <div key={s.value} className="flex items-center gap-2">
                    <input
                      type="checkbox"
                      id={`scope-${s.value}`}
                      checked={scopes.includes(s.value) || isFullAccess}
                      disabled={onlySite || isFullAccess || !!(s.impliedBy && scopes.includes(s.impliedBy))}
                      onChange={() => toggleScope(s.value)}
                    />
                    <label htmlFor={`scope-${s.value}`} className="text-sm">
                      {t(s.labelKey)}
                    </label>
                  </div>
                ))}
              </div>
              <label className="flex items-center gap-2 text-sm font-medium">
                <input type="checkbox" checked={onlySite} onChange={event => {
                  setOnlySite(event.target.checked);
                  setSites([]);
                  setSiteError("");
                  setScopes([]);
                }} />
                {t("static.only")}
              </label>
              {onlySite && <div className="space-y-2 pl-6">
                <Label htmlFor="token-site">{t("static.site")}</Label>
                <Select value={scopes[0]?.slice("sites:domain:".length) ?? ""} onValueChange={value => setScopes(["sites:domain:" + value])}>
                  <SelectTrigger id="token-site" disabled={!sites.length}><SelectValue placeholder={t("static.site")} /></SelectTrigger>
                  <SelectContent>{sites.map(site => <SelectItem key={site.id} value={site.id}>{site.name}</SelectItem>)}</SelectContent>
                </Select>
                {siteError && <p role="alert">{siteError}</p>}
              </div>}
              <p className="text-xs text-muted-foreground pl-6">{t("apiTokens.scopesHint")}</p>
              <p className="text-xs text-muted-foreground pl-6">{t("apiTokens.sessionOnlyHint")}</p>
            </div>

            <div className="space-y-1">
              <Label htmlFor="api-token-expiry">{t("apiTokens.expiry")}</Label>
              <Select value={expiry} onValueChange={setExpiry}>
                <SelectTrigger id="api-token-expiry" className="w-56">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="none">{t("apiTokens.expiryNever")}</SelectItem>
                  <SelectItem value="30">{t("apiTokens.expiryDays", { count: 30 })}</SelectItem>
                  <SelectItem value="90">{t("apiTokens.expiryDays", { count: 90 })}</SelectItem>
                  <SelectItem value="365">{t("apiTokens.expiryYear")}</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <Label htmlFor="api-token-allowed-ips">{t("apiTokens.allowedIPs")}</Label>
              <Textarea
                id="api-token-allowed-ips"
                rows={3}
                value={allowedIPsRaw}
                onChange={(e) => setAllowedIPsRaw(e.target.value)}
                placeholder={t("apiTokens.allowedIPsPlaceholder")}
              />
              <p className="text-xs text-muted-foreground">{t("apiTokens.allowedIPsHint")}</p>
            </div>

            <div className="flex justify-end gap-2">
              <Button variant="outline" onClick={resetForm} disabled={submitting}>
                {t("common.cancel")}
              </Button>
              <Button onClick={submit} disabled={!canSubmit || submitting}>
                {submitting ? t("common.loading") : t("apiTokens.create")}
              </Button>
            </div>
          </CardContent>
        </Card>
      )}

      {loadError && <ErrorBanner message={loadError} onRetry={() => void load()} />}
      {loadError && list.length === 0 ? null : loading && list.length === 0 ? (
        <PageLoader />
      ) : list.length === 0 && !showForm ? (
        <EmptyState
          icon={Key}
          title={t("apiTokens.emptyTitle")}
          description={t("apiTokens.emptyDescription")}
          action={
            <Button onClick={() => setShowForm(true)}>
              <Plus className="h-4 w-4 mr-1" />
              {t("apiTokens.create")}
            </Button>
          }
        />
      ) : list.length === 0 ? null : (
        <div className="rounded border overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="bg-muted/50">
              <tr className="text-left">
                <th className="p-2 font-medium">{t("apiTokens.col.name")}</th>
                <th className="p-2 font-medium">{t("apiTokens.col.scopes")}</th>
                <th className="p-2 font-medium">{t("apiTokens.col.allowedIPs")}</th>
                <th className="p-2 font-medium">{t("apiTokens.col.lastUsed")}</th>
                <th className="p-2 font-medium">{t("apiTokens.col.rotated")}</th>
                <th className="p-2 font-medium">{t("apiTokens.col.expires")}</th>
                <th className="p-2 font-medium text-right">{t("apiTokens.col.actions")}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((tk) => (
                <tr key={tk.id} className="border-t align-top">
                  <td className="p-2 font-medium">{tk.name}</td>
                  <td className="p-2">
                    <div className="flex flex-wrap gap-1">
                      {tk.scopes.map((s) => (
                        <Badge key={s} variant="secondary" className={scopeName(s) ? "text-xs" : "font-mono text-xs"}>
                          {scopeName(s) ?? s}
                        </Badge>
                      ))}
                    </div>
                  </td>
                  <td className="p-2">
                    {tk.allowed_ips.length === 0 ? (
                      <span className="text-xs text-muted-foreground italic">{t("apiTokens.anyIP")}</span>
                    ) : (
                      <div className="flex flex-wrap gap-1">
                        {tk.allowed_ips.map((ip) => (
                          <Badge key={ip} variant="outline" className="font-mono text-xs">{ip}</Badge>
                        ))}
                      </div>
                    )}
                  </td>
                  <td className="p-2 text-xs text-muted-foreground">
                    {tk.last_used_at ? formatRelativeTime(tk.last_used_at) : t("apiTokens.neverUsed")}
                  </td>
                  <td className="p-2 text-xs text-muted-foreground">
                    {formatRelativeTime(tk.rotated_at)}
                  </td>
                  <td className="p-2 text-xs text-muted-foreground">
                    {!tk.expires_at ? (
                      t("apiTokens.expiryNever")
                    ) : isExpired(tk.expires_at) ? (
                      <Badge variant="destructive">{t("apiTokens.expired")}</Badge>
                    ) : (
                      formatDate(tk.expires_at)
                    )}
                  </td>
                  <td className="p-2 text-right">
                    <div className="flex justify-end gap-1">
                      <IconButton tooltip={t("apiTokens.rotate")} onClick={() => setRotateTarget(tk)}>
                        <RotateCw className="h-3.5 w-3.5" />
                      </IconButton>
                      <IconButton tooltip={t("apiTokens.revoke")} onClick={() => setDeleteTarget(tk)}>
                        <Trash2 className="h-3.5 w-3.5" />
                      </IconButton>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {/* Delete confirm */}
      <AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && !deleting && setDeleteTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("apiTokens.confirmRevokeTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("apiTokens.confirmRevokeDesc", { name: deleteTarget?.name })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>{t("common.cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(e) => {
                // Stay open until the request ends, so a failure is not lost behind a closed dialog.
                e.preventDefault();
                void confirmDelete();
              }}
            >
              {deleting ? t("apiTokens.revoking") : t("apiTokens.revoke")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      {/* Rotate confirm */}
      <AlertDialog open={!!rotateTarget} onOpenChange={(open) => !open && !rotating && setRotateTarget(null)}>
        <AlertDialogContent size="sm">
          <AlertDialogHeader>
            <AlertDialogTitle>{t("apiTokens.confirmRotateTitle")}</AlertDialogTitle>
            <AlertDialogDescription>
              {t("apiTokens.confirmRotateDesc", { name: rotateTarget?.name })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={rotating}>{t("common.cancel")}</AlertDialogCancel>
            <Button onClick={confirmRotate} disabled={rotating}>
              {rotating ? t("apiTokens.rotating") : t("apiTokens.rotate")}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      {/* Reveal (shared for create + rotate). Dismissing clears the plaintext. */}
      <AlertDialog open={!!reveal} onOpenChange={(open) => !open && setReveal(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {reveal?.action === "rotated"
                ? t("apiTokens.revealRotatedTitle", { name: reveal?.name })
                : t("apiTokens.revealCreatedTitle", { name: reveal?.name })}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {reveal?.action === "rotated" ? t("apiTokens.revealRotatedDesc") : t("apiTokens.revealDesc")}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <div className="rounded border bg-muted/30 p-3 font-mono text-xs break-all">
            {reveal?.token}
          </div>
          <AlertDialogFooter>
            <Button variant="outline" onClick={() => reveal && copyToClipboard(reveal.token, t("apiTokens.token"))}>
              <Copy className="h-4 w-4 mr-1" />
              {t("apiTokens.copyToken")}
            </Button>
            <AlertDialogAction onClick={() => setReveal(null)}>{t("apiTokens.done")}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
