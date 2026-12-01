import { useState, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useConnectionStore } from "../../stores/connection.store";
import { useDNSStore } from "../../stores/dns.store";
import { apiPath } from "../../lib/api-path";

export function StatusBar() {
  const { t } = useTranslation();
  const providerName = useConnectionStore((s) => s.providerName);
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const records = useDNSStore((s) => s.records);
  const recordFilter = useDNSStore((s) => s.recordFilter);
  const [version, setVersion] = useState<string | null>(null);

  useEffect(() => {
    fetch(apiPath("/api/info"))
      .then((r) => r.json())
      .then((d) => setVersion(d.version))
      .catch(() => {});
  }, []);

  const filteredCount = recordFilter
    ? records.filter((r) => r.type === recordFilter).length
    : records.length;

  return (
    <div className="flex items-center justify-between px-3 py-1 border-t text-xs text-muted-foreground bg-muted/20">
      <div className="flex items-center gap-4">
        <span className="capitalize">{providerName}</span>
        {selectedZone && (
          <>
            <span>{selectedZone.name}</span>
            <span>
              {filteredCount} {t("records")}
              {recordFilter ? ` (${recordFilter})` : ""}
            </span>
          </>
        )}
      </div>
      {version && <span>v{version.replace(/^v/, "")}</span>}
    </div>
  );
}
