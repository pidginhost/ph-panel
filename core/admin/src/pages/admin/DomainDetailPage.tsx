import { useEffect, useState } from "react";
import { useParams, Link } from "react-router";
import { useTranslation } from "react-i18next";
import { domains as api } from "../../lib/api/admin";
import type { DnsZoneDetail, DnsRecord } from "../../lib/api/admin";
import { NO_VALUE } from "@phpanel/core-shared/lib/format";
import { Badge } from "@phpanel/ui/components/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@phpanel/ui/components/card";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@phpanel/ui/components/table";
import { Button } from "@phpanel/ui/components/button";
import { ArrowLeft, Globe } from "lucide-react";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { StatusBadge } from "@phpanel/core-shared/components/ui/status-badge";

export function DomainDetailPage() {
  const { t } = useTranslation();
  const { id } = useParams();
  const [zone, setZone] = useState<DnsZoneDetail | null>(null);
  const [records, setRecords] = useState<DnsRecord[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    if (!id) return;
    let stale = false;
    setLoading(true);
    setError("");
    Promise.all([api.getDnsZone(id), api.getDnsRecords(id)])
      .then(([zoneResp, recordsResp]) => {
        if (stale) return;
        setZone((zoneResp.data as DnsZoneDetail) || null);
        setRecords((recordsResp.data as DnsRecord[]) || []);
      })
      .catch((err: unknown) => {
        if (!stale) setError(err instanceof Error && err.message ? err.message : t("domainDns.loadFailed"));
      })
      .finally(() => {
        if (!stale) setLoading(false);
      });
    return () => { stale = true; };
  }, [id, attempt, t]);

  if (loading) return <PageLoader />;

  if (error) {
    return (
      <div className="space-y-6 max-w-4xl">
        <Button variant="ghost" size="sm" asChild>
          <Link to="/domains">
            <ArrowLeft className="h-4 w-4 mr-1" />
            {t("domains.title")}
          </Link>
        </Button>
        <ErrorBanner message={error} onRetry={() => setAttempt((n) => n + 1)} />
      </div>
    );
  }

  return (
    <div className="space-y-6 max-w-4xl">
      <div className="flex items-center gap-3">
        <Button variant="ghost" size="icon" asChild>
          <Link to="/domains" aria-label={t("domainDns.back")}>
            <ArrowLeft className="h-4 w-4" />
          </Link>
        </Button>
        <div>
          <h2 className="text-2xl font-bold flex items-center gap-2">
            <Globe className="h-5 w-5" />
            {zone?.domain_name || id}
          </h2>
          <p className="text-sm text-muted-foreground">{t("domainDns.subtitle")}</p>
        </div>
      </div>

      {/* Zone Info */}
      <Card>
        <CardHeader>
          <CardTitle className="text-base">{t("domainDns.zoneInfo")}</CardTitle>
        </CardHeader>
        <CardContent>
          {zone?.zone ? (
            <div className="space-y-4">
              <div className="grid grid-cols-2 sm:grid-cols-4 gap-4">
                <div>
                  <p className="text-xs text-muted-foreground">{t("domainDns.status")}</p>
                  <StatusBadge status={zone.zone.status} className="text-xs mt-1" />
                </div>
                <div>
                  <p className="text-xs text-muted-foreground">{t("domainDns.serial")}</p>
                  <p className="text-sm font-mono mt-1">{zone.zone.serial}</p>
                </div>
                <div>
                  <p className="text-xs text-muted-foreground">{t("domainDns.recordCount")}</p>
                  <p className="text-sm font-mono mt-1">{zone.record_count}</p>
                </div>
                <div>
                  <p className="text-xs text-muted-foreground">{t("domainDns.adminEmail")}</p>
                  <p className="text-sm font-mono mt-1 truncate">{zone.zone.admin_email}</p>
                </div>
              </div>

              {/* Nameservers */}
              {zone.zone.nameservers.length > 0 && (
                <div>
                  <p className="text-xs text-muted-foreground mb-1">{t("domainDns.nameservers")}</p>
                  <div className="flex flex-wrap gap-1.5">
                    {zone.zone.nameservers.map((ns) => (
                      <Badge key={ns} variant="outline" className="text-xs font-mono">
                        {ns}
                      </Badge>
                    ))}
                  </div>
                </div>
              )}

              {/* SOA Details */}
              <div>
                <p className="text-xs text-muted-foreground mb-2">{t("domainDns.soaSettings")}</p>
                <div className="grid grid-cols-2 sm:grid-cols-4 gap-3 text-sm">
                  <div className="rounded-md border px-3 py-2">
                    <p className="text-xs text-muted-foreground">{t("domainDns.soaRefresh")}</p>
                    <p className="font-mono">{zone.zone.refresh}s</p>
                  </div>
                  <div className="rounded-md border px-3 py-2">
                    <p className="text-xs text-muted-foreground">{t("domainDns.soaRetry")}</p>
                    <p className="font-mono">{zone.zone.retry}s</p>
                  </div>
                  <div className="rounded-md border px-3 py-2">
                    <p className="text-xs text-muted-foreground">{t("domainDns.soaExpire")}</p>
                    <p className="font-mono">{zone.zone.expire}s</p>
                  </div>
                  <div className="rounded-md border px-3 py-2">
                    <p className="text-xs text-muted-foreground">{t("domainDns.soaMinTtl")}</p>
                    <p className="font-mono">{zone.zone.minimum_ttl}s</p>
                  </div>
                </div>
              </div>
            </div>
          ) : (
            <p className="text-sm text-muted-foreground">{t("domainDns.noZone")}</p>
          )}
        </CardContent>
      </Card>

      {/* DNS Records */}
      <Card>
        <CardHeader>
          <CardTitle className="text-base">
            {t("domainDns.dnsRecords")}
            {records.length > 0 && (
              <span className="ml-2 text-muted-foreground font-normal text-sm">
                ({records.length})
              </span>
            )}
          </CardTitle>
        </CardHeader>
        <CardContent>
          {records.length === 0 ? (
            <p className="text-sm text-muted-foreground">{t("domainDns.noRecords")}</p>
          ) : (
            <div className="border rounded-lg overflow-hidden">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-20">{t("domainDns.type")}</TableHead>
                    <TableHead>{t("domainDns.name")}</TableHead>
                    <TableHead>{t("domainDns.content")}</TableHead>
                    <TableHead className="w-20">{t("domainDns.ttl")}</TableHead>
                    <TableHead className="w-20">{t("domainDns.priority")}</TableHead>
                    <TableHead>{t("domainDns.comment")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {records.map((rec) => (
                    <TableRow key={rec.id}>
                      <TableCell>
                        <Badge variant="outline" className="text-xs font-mono">
                          {rec.type}
                        </Badge>
                      </TableCell>
                      <TableCell className="font-mono text-sm">{rec.name}</TableCell>
                      <TableCell className="font-mono text-sm max-w-xs whitespace-normal break-all">
                        {rec.content}
                      </TableCell>
                      <TableCell className="font-mono text-sm">{rec.ttl}</TableCell>
                      <TableCell className="font-mono text-sm">
                        {rec.type === "MX" || rec.type === "SRV" || rec.priority > 0 ? rec.priority : NO_VALUE}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground truncate max-w-[120px]">
                        {rec.comment || NO_VALUE}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
