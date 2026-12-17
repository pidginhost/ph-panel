import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { Plus, Trash2 } from "lucide-react";
import { Button } from "@phpanel/ui/components/button";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { Checkbox } from "@phpanel/ui/components/checkbox";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@phpanel/ui/components/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { siteRules, type CanonicalName, type DomainSiteRule, type SiteRuleKind } from "../../lib/api/account";

type Props = { domainId: string; domainName: string; canonicalAllowed: boolean };

// The select has no empty value, so "none" stands for no preferred name.
const NO_CANONICAL = "none";

export function SiteRulesTab({ domainId, domainName, canonicalAllowed }: Props) {
  const { t } = useTranslation();
  const [rules, setRules] = useState<DomainSiteRule[] | null>(null);
  const [assetCache, setAssetCache] = useState(false);
  const [canonical, setCanonical] = useState<CanonicalName>("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [kind, setKind] = useState<SiteRuleKind>("header");
  const [path, setPath] = useState("");
  const [name, setName] = useState("");
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let closed = false;
    siteRules
      .list(domainId)
      .then(({ data }) => {
        if (closed) return;
        if (!data) {
          setLoadError(t("siteRules.loadFailed"));
          return;
        }
        setRules(data.rules ?? []);
        setAssetCache(data.asset_cache);
        setCanonical(data.canonical_name);
        setLoadError(null);
      })
      .catch((err) => {
        if (!closed) setLoadError(err instanceof Error ? err.message : t("siteRules.loadFailed"));
      });
    return () => {
      closed = true;
    };
  }, [domainId, t]);

  async function saveSettings(e: React.FormEvent) {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    try {
      await siteRules.setSettings(domainId, { asset_cache: assetCache, canonical_name: canonical });
      toast.success(t("siteRules.settingsSaved"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setBusy(false);
    }
  }

  async function addRule(e: React.FormEvent) {
    e.preventDefault();
    if (busy || !path.trim()) return;
    setBusy(true);
    try {
      const res = await siteRules.create(domainId, {
        kind,
        path: path.trim(),
        ...(kind === "header" ? { name: name.trim(), value } : {}),
        ...(kind === "front_controller" ? { value: value.trim() } : {}),
      });
      const created = res.data;
      if (created) setRules((current) => [...(current ?? []), created]);
      setPath("");
      setName("");
      setValue("");
      toast.success(t("siteRules.ruleAdded"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.saveFailed"));
    } finally {
      setBusy(false);
    }
  }

  async function removeRule(rule: DomainSiteRule) {
    try {
      await siteRules.delete(rule.id);
      setRules((current) => current?.filter((r) => r.id !== rule.id) ?? null);
      toast.success(t("siteRules.ruleDeleted"));
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t("domainDetail.deleteFailed"));
    }
  }

  if (loadError) return <ErrorBanner message={loadError} />;
  if (!rules) return <p role="status">{t("common.loading")}</p>;

  return (
    <div className="space-y-6">
      <Card>
        <CardHeader><CardTitle className="text-base">{t("siteRules.settingsTitle")}</CardTitle></CardHeader>
        <CardContent>
          <form onSubmit={saveSettings} className="flex items-end flex-wrap gap-4">
            <div className="space-y-1">
              <Label htmlFor="site-canonical" className="text-xs">{t("siteRules.canonical")}</Label>
              <Select
                value={canonical || NO_CANONICAL}
                onValueChange={(v) => setCanonical(v === NO_CANONICAL ? "" : (v as CanonicalName))}
                disabled={!canonicalAllowed}
              >
                <SelectTrigger id="site-canonical" className="w-64"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value={NO_CANONICAL}>{t("siteRules.canonicalNone")}</SelectItem>
                  <SelectItem value="www">{`www.${domainName}`}</SelectItem>
                  <SelectItem value="apex">{domainName}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="flex h-9 items-center gap-2">
              <Checkbox id="site-asset-cache" checked={assetCache} onCheckedChange={(checked) => setAssetCache(Boolean(checked))} />
              <Label htmlFor="site-asset-cache" className="text-xs">{t("siteRules.assetCache")}</Label>
            </div>
            <Button size="sm" type="submit" disabled={busy}>{busy ? t("common.saving") : t("common.save")}</Button>
          </form>
          <p className="text-xs text-muted-foreground mt-3">{t(canonicalAllowed ? "siteRules.canonicalHint" : "siteRules.canonicalUnavailable")}</p>
        </CardContent>
      </Card>

      <Card>
        <CardHeader><CardTitle className="text-base">{t("siteRules.rulesTitle")}</CardTitle></CardHeader>
        <CardContent>
          <p className="text-xs text-muted-foreground mb-3">{t("siteRules.rulesHint")}</p>
          <form onSubmit={addRule} className="flex items-end flex-wrap gap-2 mb-4">
            <div className="space-y-1">
              <Label htmlFor="site-rule-kind" className="text-xs">{t("siteRules.kind")}</Label>
              <Select value={kind} onValueChange={(v) => setKind(v as SiteRuleKind)}>
                <SelectTrigger id="site-rule-kind" className="w-48"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="header">{t("siteRules.kinds.header")}</SelectItem>
                  <SelectItem value="deny">{t("siteRules.kinds.deny")}</SelectItem>
                  <SelectItem value="front_controller">{t("siteRules.kinds.front_controller")}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label htmlFor="site-rule-path" className="text-xs">{t("siteRules.path")}</Label>
              <Input id="site-rule-path" value={path} onChange={(e) => setPath(e.target.value)} placeholder={kind === "front_controller" ? "/blog" : "/media/*"} className="w-48" />
            </div>
            {kind === "header" && (
              <>
                <div className="space-y-1">
                  <Label htmlFor="site-rule-name" className="text-xs">{t("siteRules.headerName")}</Label>
                  <Input id="site-rule-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="X-Frame-Options" className="w-48" />
                </div>
                <div className="space-y-1">
                  <Label htmlFor="site-rule-value" className="text-xs">{t("siteRules.headerValue")}</Label>
                  <Input id="site-rule-value" value={value} onChange={(e) => setValue(e.target.value)} placeholder="SAMEORIGIN" className="w-64" />
                </div>
              </>
            )}
            {kind === "front_controller" && (
              <div className="space-y-1">
                <Label htmlFor="site-rule-script" className="text-xs">{t("siteRules.script")}</Label>
                <Input id="site-rule-script" value={value} onChange={(e) => setValue(e.target.value)} placeholder="/blog/index.php" className="w-64" />
              </div>
            )}
            <Button size="sm" type="submit" disabled={busy || !path.trim()}>
              <Plus className="h-3.5 w-3.5 mr-1" />{t("common.create")}
            </Button>
          </form>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-40">{t("siteRules.kind")}</TableHead>
                <TableHead>{t("siteRules.path")}</TableHead>
                <TableHead>{t("siteRules.detail")}</TableHead>
                <TableHead className="w-16">{t("domainDetail.actions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rules.map((rule) => (
                <TableRow key={rule.id}>
                  <TableCell>{t(`siteRules.kinds.${rule.kind}`)}</TableCell>
                  <TableCell className="font-mono text-xs">{rule.path}</TableCell>
                  <TableCell className="font-mono text-xs break-all">
                    {rule.kind === "header" ? `${rule.name}: ${rule.value}` : rule.kind === "front_controller" ? rule.value : ""}
                  </TableCell>
                  <TableCell>
                    <IconButton tooltip={t("common.delete")} onClick={() => void removeRule(rule)}><Trash2 className="h-3.5 w-3.5" /></IconButton>
                  </TableCell>
                </TableRow>
              ))}
              {rules.length === 0 && (
                <TableRow><TableCell colSpan={4} className="text-center text-muted-foreground">{t("siteRules.empty")}</TableCell></TableRow>
              )}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </div>
  );
}
