import { useCallback, useState } from "react";
import { useTranslation } from "react-i18next";
import { operationalReports, type OperationalReport } from "../../lib/api/admin";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";
import { EmptyState } from "@phpanel/core-shared/components/ui/empty-state";
import { ErrorBanner } from "@phpanel/core-shared/components/ui/error-banner";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";
import { formatDate } from "@phpanel/core-shared/lib/format";
import { Badge } from "@phpanel/ui/components/badge";
import { Button } from "@phpanel/ui/components/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@phpanel/ui/components/select";
import { RefreshCw } from "lucide-react";

// report_date is midnight UTC of the day the report covers, so that UTC day is shown in every timezone.
function reportDay(iso: string) {
  const day = new Date(iso);
  return formatDate(new Date(day.getUTCFullYear(), day.getUTCMonth(), day.getUTCDate()));
}

function topEventTypes(report: OperationalReport) {
  return Object.entries(report.event_type_counts || {})
    .sort((a, b) => b[1] - a[1])
    .slice(0, 3);
}

export function OperationalReportsPage() {
  const { t, i18n } = useTranslation();
  const [days, setDays] = useState("14");
  const fetchReports = useCallback(
    () => operationalReports.list(Number(days)).then((r) => ({ data: r.data?.reports })),
    [days],
  );
  const { items: rows, loading, error, reload } = useLoadedList<OperationalReport>(fetchReports, t("common.loadFailed"));
  // An event type this build has no text for is shown as the server sent it.
  const eventTypeLabel = (type: string) => (i18n.exists(`reports.eventType.${type}`) ? t(`reports.eventType.${type}`) : type);

  return (
    <div>
      <div className="flex items-center justify-between mb-4 gap-3">
        <h2 className="text-2xl font-bold">{t("reports.title")}</h2>
        <div className="flex items-center gap-2">
          <Select value={days} onValueChange={setDays}>
            <SelectTrigger className="w-32" aria-label={t("reports.range")}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="7">{t("reports.days", { count: 7 })}</SelectItem>
              <SelectItem value="14">{t("reports.days", { count: 14 })}</SelectItem>
              <SelectItem value="30">{t("reports.days", { count: 30 })}</SelectItem>
              <SelectItem value="90">{t("reports.days", { count: 90 })}</SelectItem>
            </SelectContent>
          </Select>
          <Button size="sm" variant="ghost" onClick={reload} disabled={loading}>
            <RefreshCw className="h-4 w-4 mr-1" />
            {t("common.refresh")}
          </Button>
        </div>
      </div>

      {error && <ErrorBanner message={error} onRetry={reload} />}
      {error && rows.length === 0 ? null : loading && rows.length === 0 ? (
        <PageLoader />
      ) : rows.length === 0 ? (
        <EmptyState title={t("reports.empty")} description={t("reports.emptyDescription")} />
      ) : (
      <div className="rounded border overflow-x-auto">
        <table className="w-full text-sm">
          <thead className="bg-muted/50">
            <tr className="text-left">
              <th className="p-2 font-medium">{t("reports.date")}</th>
              <th className="p-2 font-medium">{t("reports.nodes")}</th>
              <th className="p-2 font-medium">{t("reports.events")}</th>
              <th className="p-2 font-medium">{t("reports.errors")}</th>
              <th className="p-2 font-medium">{t("reports.warnings")}</th>
              <th className="p-2 font-medium">{t("reports.serviceDown")}</th>
              <th className="p-2 font-medium">{t("reports.backupFailures")}</th>
              <th className="p-2 font-medium">{t("reports.topTypes")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.id} className="border-t align-top">
                <td className="p-2 whitespace-nowrap">{reportDay(row.report_date)}</td>
                <td className="p-2">{row.node_count}</td>
                <td className="p-2">{row.event_count}</td>
                <td className="p-2">
                  <Badge variant={row.error_event_count > 0 ? "destructive" : "secondary"}>
                    {row.error_event_count}
                  </Badge>
                </td>
                <td className="p-2">{row.warning_event_count}</td>
                <td className="p-2">{row.service_down_count}</td>
                <td className="p-2">{row.backup_failure_count}</td>
                <td className="p-2">
                  <div className="flex flex-wrap gap-1">
                    {topEventTypes(row).map(([type, count]) => (
                      <Badge key={type} variant="outline" className="font-mono text-xs">
                        {eventTypeLabel(type)}: {count}
                      </Badge>
                    ))}
                    {topEventTypes(row).length === 0 && (
                      <span className="text-muted-foreground">{t("reports.noEvents")}</span>
                    )}
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      )}
    </div>
  );
}
