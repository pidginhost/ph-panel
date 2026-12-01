import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { deliverability as deliverabilityApi } from "../lib/api/account";
import type { DomainDeliverability, DeliverabilityCheck } from "../lib/api/account";
import { Card, CardContent } from "@phpanel/ui/components/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@phpanel/ui/components/table";
import { Button } from "@phpanel/ui/components/button";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";

// The shared status whose colour fits each result. "error" means the record could not be checked, not that it is wrong.
const TONES: Record<DeliverabilityCheck["status"], string> = {
  ok: "active",
  missing: "failed",
  mismatch: "failed",
  error: "unknown",
};

// The two reasons the server gives for a record it could not check.
const DETAIL_KEYS: Record<string, string> = {
  "DNS lookup timed out.": "deliverability.lookupTimedOut",
  "DNS lookup failed.": "deliverability.lookupFailed",
};

// DeliverabilityPanel shows whether a domain's mail DNS records
// (MX/SPF/DKIM/DMARC/MTA-STS) are actually resolvable in public DNS and
// match what the panel published. It is a read-only diagnostic; the
// data is fetched on demand and can be re-checked.
export function DeliverabilityPanel({ domainId }: { domainId: string }) {
  const { t } = useTranslation();
  const [result, setResult] = useState<{ domainId: string; data: DomainDeliverability } | null>(null);
  const [loading, setLoading] = useState(false);
  const [failedDomainId, setFailedDomainId] = useState<string | null>(null);
  const latestRequest = useRef(0);

  const load = useCallback(async () => {
    const request = ++latestRequest.current;
    setLoading(true);
    setFailedDomainId(null);
    setResult(null);
    try {
      const r = await deliverabilityApi.get(domainId);
      if (request !== latestRequest.current) return;
      setResult(r.data ? { domainId, data: r.data } : null);
    } catch {
      if (request !== latestRequest.current) return;
      setFailedDomainId(domainId);
    } finally {
      if (request === latestRequest.current) {
        setLoading(false);
      }
    }
  }, [domainId]);

  useEffect(() => {
    void load();
    return () => {
      latestRequest.current++;
    };
  }, [load]);

  const data = result?.domainId === domainId ? result.data : null;
  const checks = data?.checks ?? [];
  const error = failedDomainId === domainId;

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <p className="text-sm text-muted-foreground">{t("deliverability.hint")}</p>
        <Button variant="outline" size="sm" onClick={() => void load()} disabled={loading}>
          {loading ? t("deliverability.checking") : t("deliverability.recheck")}
        </Button>
      </div>

      {loading && <PageLoader />}
      {error && <ErrorBanner message={t("deliverability.failed")} onRetry={() => void load()} />}

      {data && !data.zone_managed && (
        <Card>
          <CardContent className="pt-4 text-sm text-muted-foreground">
            {t("deliverability.notManaged")}
          </CardContent>
        </Card>
      )}

      {data && data.zone_managed && (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t("deliverability.record")}</TableHead>
              <TableHead>{t("common.status")}</TableHead>
              <TableHead>{t("deliverability.details")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody aria-live="polite">
            {checks.map((c) => (
              <TableRow key={c.record}>
                <TableCell className="font-medium">{c.record}</TableCell>
                <TableCell>
                  <StatusBadge status={TONES[c.status]} label={t(`deliverability.status.${c.status}`)} />
                </TableCell>
                <TableCell className="text-xs text-muted-foreground break-all">
                  {c.status === "mismatch" && (
                    <div className="space-y-1">
                      {c.expected && <p>{t("deliverability.expected", { value: c.expected })}</p>}
                      {c.found && <p>{t("deliverability.published", { value: c.found })}</p>}
                    </div>
                  )}
                  {c.status === "error" && c.detail && <span>{DETAIL_KEYS[c.detail] ? t(DETAIL_KEYS[c.detail]) : c.detail}</span>}
                  {c.status === "ok" && <span>{t("deliverability.matching")}</span>}
                  {c.status === "missing" && (
                    <div className="space-y-1">
                      {c.expected && <p>{t("deliverability.expected", { value: c.expected })}</p>}
                      <p>{t("deliverability.notFound")}</p>
                    </div>
                  )}
                </TableCell>
              </TableRow>
            ))}
            {checks.length === 0 && (
              <TableRow>
                <TableCell colSpan={3} className="text-center text-muted-foreground">
                  {t("deliverability.empty")}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      )}
    </div>
  );
}
