import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@phpanel/ui/components/button";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import { TabsContent } from "@phpanel/ui/components/tabs";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { staticSites, type SiteNames } from "../../lib/api/static-sites";

export function StaticNames({ id, domain, hasZone, showDNS }: { id: string; domain: string; hasZone: boolean; showDNS: boolean }) {
  const { t } = useTranslation();
  const [data, setData] = useState<SiteNames>();
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [busy, setBusy] = useState(true);
  const [draft, setDraft] = useState("");
  const [remove, setRemove] = useState("");

  useEffect(() => {
    let stale = false;
    staticSites.names(id).then(({ data }) => {
      if (!stale) setData(data);
    }).catch((err: unknown) => {
      if (!stale) setError(err instanceof Error ? err.message : t("domainDetail.sectionLoadFailed"));
    }).finally(() => {
      if (!stale) setBusy(false);
    });
    return () => { stale = true; };
  }, [id, attempt, t]);

  function reload() {
    setBusy(true);
    setError("");
    setAttempt(n => n + 1);
  }

  async function change(action: () => Promise<unknown>, clearDraft = false) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await action();
      if (clearDraft) setDraft("");
      setRemove("");
      setData(undefined);
      reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : t("static.namesError"));
      setBusy(false);
    }
  }

  if (!showDNS) return null;
  if (!data) return error ? <ErrorBanner message={error} onRetry={reload} /> : <PageLoader />;
  const extras = data.names;
  const names = [domain, ...extras];
  // The site's zone holds the records of its own domain and of the names below it.
  const inZone = names.filter(n => hasZone && (n === domain || n.endsWith("." + domain)));
  const elsewhere = names.filter(n => !inZone.includes(n));
  const name = draft.trim().toLowerCase();
  const canAdd = !busy && !!name && name !== "." && name !== "..";
  return (
    <>
      <Card className="mt-4">
        <CardHeader><CardTitle>{t("static.dnsTitle")}</CardTitle></CardHeader>
        <CardContent className="space-y-2 text-sm break-all">
          {inZone.length > 0 && <>
            <p className="break-normal">{t("static.dnsZoneHint")}</p>
            <p className="font-mono">{inZone.join(", ")}</p>
          </>}
          {elsewhere.length > 0 && <>
            <p className="break-normal">{t("static.dnsHint")}</p>
            <p className="font-mono">{elsewhere.join(", ")}</p>
          </>}
          {data.ipv4 && <div>A <code>{data.ipv4}</code></div>}
          {data.ipv6 && <div>AAAA <code>{data.ipv6}</code></div>}
          {!data.ipv4 && !data.ipv6 && <p>{t("static.noAddress")}</p>}
        </CardContent>
      </Card>
      <TabsContent value="names" className="mt-4 space-y-4">
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <fieldset disabled={busy} className="space-y-3">
          <legend className="font-medium">{t("static.canonical")}</legend>
          <p className="text-sm text-muted-foreground">{t("static.canonicalHint")}</p>
          {[...names, ""].map(value => (
            <div key={value} className="flex flex-wrap items-center gap-3">
              <Label className="flex items-center gap-2 min-w-0">
                <input type="radio" name="canonical" checked={data.canonical === value}
                  onChange={() => void change(() => staticSites.setCanonical(id, value))} />
                <span className="break-all">{value || t("static.noRedirect")}</span>
              </Label>
              {value && value !== domain && data.canonical !== value && (
                remove === value ? <>
                  <Button size="sm" variant="destructive" onClick={() => void change(() => staticSites.removeName(id, value))}>
                    {t("static.confirmRemove")}
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => setRemove("")}>{t("common.cancel")}</Button>
                </> : (
                  <Button size="sm" variant="outline" onClick={() => setRemove(value)}>{t("common.delete")}</Button>
                )
              )}
            </div>
          ))}
        </fieldset>
        {extras.length < 10 ? (
          <form className="flex flex-wrap items-end gap-2" onSubmit={e => {
            e.preventDefault();
            if (canAdd) void change(() => staticSites.addName(id, name), true);
          }}>
            <div className="space-y-1.5">
              <Label htmlFor="extra-name">{t("static.extraName")}</Label>
              <Input id="extra-name" required value={draft} placeholder="www.example.com" disabled={busy}
                onChange={e => setDraft(e.target.value)} />
            </div>
            <Button type="submit" disabled={!canAdd}>{t("common.add")}</Button>
          </form>
        ) : <p>{t("errors.too_many_names")}</p>}
      </TabsContent>
    </>
  );
}
