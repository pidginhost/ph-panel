import { useAccountKind } from "@phpanel/core-shared/lib/account-kind";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { useTranslation } from "react-i18next";
import { domains as domainsApi } from "../../lib/api/account";
import { useNameservers } from "../../hooks/useNameservers";
import { NameserversCard } from "../../components/NameserversCard";
import type { Domain } from "@phpanel/core-shared/lib/types";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { IconButton } from "@phpanel/core-shared/components/ui/icon-button";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { Input } from "@phpanel/ui/components/input";
import { Label } from "@phpanel/ui/components/label";
import { Switch } from "@phpanel/ui/components/switch";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { ArrowLeft } from "lucide-react";
import { useQuota } from "../../hooks/useQuota";

export function DomainFormPage() {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const kind = useAccountKind();
  const [parked, setParked] = useState(false);
  const [documentRoot, setDocumentRoot] = useState("");
  const [documentRootEdited, setDocumentRootEdited] = useState(false);
  const [existingDomains, setExistingDomains] = useState<Domain[]>([]);
  const [aliasTargetDomainId, setAliasTargetDomainId] = useState("");
  const [sslEnabled, setSslEnabled] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [aliasLoadFailed, setAliasLoadFailed] = useState(false);
  // The hook retries a failed read by itself.
  const fleet = useNameservers({ poll: false });
  const { atLimit, remainingLabel, error: quotaError } = useQuota();
  const domainsAtLimit = atLimit("domains");
  const parkedAtLimit = atLimit("parked_domains");
  const quotaBlocked = domainsAtLimit || (parked && parkedAtLimit);

  const loadExistingDomains = useCallback(() => {
    if (kind === "static") return;
    setAliasLoadFailed(false);
    domainsApi.list()
      .then((r) => setExistingDomains((r.data as Domain[]) || []))
      .catch(() => setAliasLoadFailed(true));
  }, [kind]);

  useEffect(loadExistingDomains, [loadExistingDomains]);

  const aliasTargets = useMemo(
    () => existingDomains.filter((domain) => domain.status !== "deleted" && domain.type !== "parked"),
    [existingDomains],
  );
  // A blank folder means public_html, the main site's folder, so suggest one per site when the name is a safe path.
  const hostname = name.trim().toLowerCase().replace(/\.$/, "");
  const defaultDocumentRoot = !parked && /^[a-z0-9][a-z0-9.-]*$/.test(hostname) ? `public_html/${hostname}` : "";
  const documentRootValue = (documentRootEdited ? documentRoot : defaultDocumentRoot).trim();
  // An alias needs the list of websites, so it waits for a failed read to be retried.
  const submitDisabled = submitting || !name || (parked && (aliasLoadFailed || (aliasTargets.length > 0 && !aliasTargetDomainId))) || quotaBlocked;

  useEffect(() => {
    if (!parked) {
      setAliasTargetDomainId("");
      return;
    }
    if (!aliasTargetDomainId && aliasTargets.length > 0) {
      setAliasTargetDomainId(aliasTargets[0].id);
    }
  }, [aliasTargetDomainId, aliasTargets, parked]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    setSubmitting(true);
    try {
      await domainsApi.add({
        name,
        type: parked ? "parked" : "addon",
        document_root: kind === "hosting" && (!parked || !aliasTargetDomainId) && documentRootValue ? documentRootValue : undefined,
        alias_target_domain_id: parked && aliasTargetDomainId ? aliasTargetDomainId : undefined,
        ssl_enabled: sslEnabled,
      });
      toast.success(t("domainForm.domainAdded"));
      navigate("/domains");
    } catch (err) {
      setError(err instanceof Error ? err.message : t("domainForm.addFailed"));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div>
      <div className="flex items-center gap-2 mb-4">
        <IconButton size="icon-sm" tooltip={t("common.back")} onClick={() => navigate("/domains")}>
          <ArrowLeft className="h-4 w-4" />
        </IconButton>
        <h2 className="text-2xl font-bold">{t("domainForm.addDomain")}</h2>
      </div>
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("domainForm.domainDetails")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleSubmit} className="space-y-4">
            {error && <ErrorBanner message={error} />}
            {domainsAtLimit && (
              <div className="text-sm text-destructive bg-destructive/10 rounded-md p-2">
                {t("domains.limitReached")}: {remainingLabel("domains")}
              </div>
            )}
            {!domainsAtLimit && parked && parkedAtLimit && (
              <div className="text-sm text-destructive bg-destructive/10 rounded-md p-2">
                {t("domains.parkedLimitReached")}: {remainingLabel("parked_domains")}
              </div>
            )}
            {quotaError && <p className="text-sm text-muted-foreground">{quotaError}</p>}
            <div className="space-y-1.5">
              <Label htmlFor="name">{t("domainForm.domainName")}</Label>
              <Input id="name" value={name} onChange={(e) => setName(e.target.value)} placeholder="example.com" required />
            </div>
            {kind === "hosting" && <>
              <div className="flex items-center gap-2">
                <Switch id="parked" checked={parked} onCheckedChange={setParked} />
                <Label htmlFor="parked">{t("domainForm.parked")}</Label>
              </div>
              {parked && aliasLoadFailed ? (
                <ErrorBanner message={t("domainForm.aliasLoadFailed")} onRetry={loadExistingDomains} />
              ) : parked && aliasTargets.length > 0 ? (
                <div className="space-y-1.5">
                  <Label htmlFor="aliasTarget">{t("domainForm.aliasTarget")}</Label>
                  <Select value={aliasTargetDomainId} onValueChange={setAliasTargetDomainId}>
                    <SelectTrigger id="aliasTarget">
                      <SelectValue placeholder={t("domainForm.aliasTargetPlaceholder")} />
                    </SelectTrigger>
                    <SelectContent>
                      {aliasTargets.map((domain) => (
                        <SelectItem key={domain.id} value={domain.id}>
                          {domain.name} ({domain.document_root || "public_html"})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              ) : (
                <div className="space-y-1.5">
                  <Label htmlFor="documentRoot">{t("domainForm.documentRoot")}</Label>
                  <Input
                    id="documentRoot"
                    value={documentRootEdited ? documentRoot : defaultDocumentRoot}
                    onChange={(e) => { setDocumentRootEdited(true); setDocumentRoot(e.target.value); }}
                    placeholder={parked ? "public_html" : "public_html/example.com"}
                    aria-describedby="documentRootHint"
                  />
                  <p id="documentRootHint" className="text-xs text-muted-foreground">{t("domainForm.documentRootHint")}</p>
                </div>
              )}
            </>}
            <div className="flex items-start gap-2">
              <Switch id="sslEnabled" checked={sslEnabled} onCheckedChange={setSslEnabled} className="mt-0.5" />
              <div>
                <Label htmlFor="sslEnabled" className="block">{t("domainForm.sslEnabled")}</Label>
                <span className="text-xs text-muted-foreground">{t("domainForm.sslEnabledDesc")}</span>
              </div>
            </div>
            <div className="flex justify-end gap-2 pt-2">
              <Button variant="outline" type="button" onClick={() => navigate("/domains")}>{t("common.cancel")}</Button>
              <Button type="submit" disabled={submitDisabled}>
                {submitting ? t("domainForm.adding") : t("domainForm.addDomain")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>
      {/* The new domain is not owned yet, so show guidance only: no lookup
          for the typed name and no counts for the account's other domains. */}
      <NameserversCard data={fleet && { ...fleet, domains: [] }} className="max-w-2xl mt-4" />
    </div>
  );
}
