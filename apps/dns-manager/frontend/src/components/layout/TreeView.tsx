import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useDNSStore } from "../../stores/dns.store";
import { useConnectionStore } from "../../stores/connection.store";
import { cn } from "@phpanel/ui";
import {
  ChevronRight,
  ChevronDown,
  Globe,
  FileText,
  Mail,
  Link,
  Server,
  Shield,
  Hash,
} from "lucide-react";
import { RECORD_TYPES } from "../../lib/types";

const typeIcons: Record<string, typeof FileText> = {
  A: Hash,
  AAAA: Hash,
  CNAME: Link,
  MX: Mail,
  TXT: FileText,
  NS: Server,
  SRV: Server,
  CAA: Shield,
  SOA: FileText,
};

const typeColors: Record<string, string> = {
  A: "text-blue-500",
  AAAA: "text-blue-400",
  CNAME: "text-green-500",
  MX: "text-orange-500",
  TXT: "text-purple-500",
  NS: "text-yellow-500",
  SRV: "text-pink-500",
  CAA: "text-red-500",
  SOA: "text-gray-500",
};

export function TreeView() {
  const { t } = useTranslation();
  const connected = useConnectionStore((s) => s.connected);
  const zones = useDNSStore((s) => s.zones);
  const selectedZone = useDNSStore((s) => s.selectedZone);
  const records = useDNSStore((s) => s.records);
  const expandedNodes = useDNSStore((s) => s.expandedNodes);
  const fetchZones = useDNSStore((s) => s.fetchZones);
  const selectZone = useDNSStore((s) => s.selectZone);
  const toggleNode = useDNSStore((s) => s.toggleNode);
  const setRecordFilter = useDNSStore((s) => s.setRecordFilter);
  const recordFilter = useDNSStore((s) => s.recordFilter);

  useEffect(() => {
    if (connected && zones.length === 0) {
      fetchZones();
    }
  }, [connected, zones.length, fetchZones]);

  if (!connected) return null;

  // Count records by type for the selected zone
  const typeCounts: Record<string, number> = {};
  if (selectedZone) {
    for (const r of records) {
      typeCounts[r.type] = (typeCounts[r.type] || 0) + 1;
    }
  }

  return (
    <div className="overflow-auto py-1">
      <div className="px-3 pb-1 text-xs font-medium text-muted-foreground uppercase tracking-wider">
        {t("zones")}
      </div>

      {zones.map((zone) => {
        const isSelected = selectedZone?.id === zone.id;
        const isExpanded = expandedNodes.has(zone.id);

        return (
          <div key={zone.id}>
            <div
              className={cn(
                "flex items-center gap-1 py-0.5 px-1 rounded-sm cursor-pointer text-sm select-none",
                "hover:bg-sidebar-accent hover:text-sidebar-accent-foreground",
                isSelected &&
                  "bg-sidebar-accent font-medium text-sidebar-accent-foreground",
              )}
              style={{ paddingLeft: "8px" }}
              onClick={() => {
                selectZone(zone);
                setRecordFilter("");
              }}
            >
              <button
                className="p-0 h-4 w-4 flex items-center justify-center shrink-0"
                onClick={(e) => {
                  e.stopPropagation();
                  if (!isSelected) selectZone(zone);
                  toggleNode(zone.id);
                }}
              >
                {isExpanded ? (
                  <ChevronDown className="h-3 w-3" />
                ) : (
                  <ChevronRight className="h-3 w-3" />
                )}
              </button>
              <Globe className="h-3.5 w-3.5 text-blue-500 shrink-0" />
              <span className="truncate">{zone.name}</span>
              {zone.record_count > 0 && (
                <span className="ml-auto text-xs text-muted-foreground">
                  {zone.record_count}
                </span>
              )}
            </div>

            {isExpanded && isSelected && (
              <div className="ml-4">
                {/* All records option */}
                <button
                  className={cn(
                    "flex items-center gap-1 w-full px-2 py-0.5 text-left text-xs rounded-sm",
                    "hover:bg-accent/50",
                    recordFilter === "" && "bg-accent/30 font-medium",
                  )}
                  onClick={() => setRecordFilter("")}
                >
                  <FileText className="w-3 h-3 text-muted-foreground" />
                  <span>
                    {t("allRecords")} ({records.length})
                  </span>
                </button>

                {/* Record type groups */}
                {RECORD_TYPES.map((type) => {
                  const count = typeCounts[type] || 0;
                  if (count === 0) return null;
                  const Icon = typeIcons[type] || FileText;
                  const color = typeColors[type] || "text-muted-foreground";

                  return (
                    <button
                      key={type}
                      className={cn(
                        "flex items-center gap-1 w-full px-2 py-0.5 text-left text-xs rounded-sm",
                        "hover:bg-accent/50",
                        recordFilter === type && "bg-accent/30 font-medium",
                      )}
                      onClick={() => setRecordFilter(type)}
                    >
                      <Icon className={`w-3 h-3 ${color}`} />
                      <span>
                        {type} ({count})
                      </span>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}

      {zones.length === 0 && (
        <div className="px-4 py-8 text-center text-muted-foreground text-xs">
          {t("noZonesFound")}
        </div>
      )}
    </div>
  );
}
