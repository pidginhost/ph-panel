import i18n from "@phpanel/core-shared/i18n";
import type { DnsZoneHealth } from "./api/admin";

// formatSeconds shows a zone expiry as its two largest units in the panel
// language, such as "6d 22h" or "4m 10s". null means the poll did not observe one.
export function formatSeconds(s: number | null): string {
  if (s === null) return "-";
  const part = (value: number, unit: string) =>
    new Intl.NumberFormat(i18n.language, { style: "unit", unit, unitDisplay: "narrow", useGrouping: false }).format(value);
  const units = [["day", 86400], ["hour", 3600], ["minute", 60], ["second", 1]] as const;
  const i = units.findIndex(([, size]) => s >= size);
  if (i === -1) return part(0, "second");
  const [unit, size] = units[i];
  const head = part(Math.floor(s / size), unit);
  if (i === units.length - 1) return head;
  const [nextUnit, nextSize] = units[i + 1];
  return `${head} ${part(Math.floor((s % size) / nextSize), nextUnit)}`;
}

// zoneStateStatus names the shared status a zone copy state is coloured as, the way the alerts rank it.
export function zoneStateStatus(state: DnsZoneHealth["state"]): "healthy" | "degraded" | "error" | "unknown" {
  if (state === "equal") return "healthy";
  if (state === "missing" || state === "expired") return "error";
  return state === "behind" || state === "ahead" ? "degraded" : "unknown";
}
