import i18n from "../i18n";

/** Shown for a missing date or size, so an empty cell looks the same on every page. */
export const NO_VALUE = "-";

type DateInput = string | number | Date | null | undefined;

function toDate(value: DateInput): Date | null {
  if (value === null || value === undefined || value === "") return null;
  const date = value instanceof Date ? value : new Date(value);
  // Go sends its zero time, year 1, for a date that was never set.
  return Number.isNaN(date.getTime()) || date.getUTCFullYear() <= 1 ? null : date;
}

/** The log API's inclusive end of day, in Postgres timestamp precision. */
export function endOfLocalDay(day: string): string {
  return new Date(`${day}T23:59:59`).toISOString().replace(".000Z", ".999999Z");
}

/** Date and time in the panel language. withSeconds is for log lines. */
export function formatDateTime(value: DateInput, withSeconds = false): string {
  const date = toDate(value);
  if (!date) return NO_VALUE;
  return date.toLocaleString(i18n.language, { dateStyle: "medium", timeStyle: withSeconds ? "medium" : "short" });
}

/** Date without the time, in the panel language. */
export function formatDate(value: DateInput): string {
  return toDate(value)?.toLocaleDateString(i18n.language, { dateStyle: "medium" }) ?? NO_VALUE;
}

const RELATIVE_UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ["day", 86400],
  ["hour", 3600],
  ["minute", 60],
];

/** How long ago, in the panel language: "5 minutes ago", "yesterday". */
export function formatRelativeTime(value: DateInput, now: number = Date.now()): string {
  const date = toDate(value);
  if (!date) return NO_VALUE;
  // A server clock slightly ahead must not read as a time in the future.
  const seconds = Math.min(0, Math.ceil((date.getTime() - now) / 1000));
  const format = new Intl.RelativeTimeFormat(i18n.language, { numeric: "auto" });
  for (const [unit, size] of RELATIVE_UNITS) {
    if (-seconds >= size) return format.format(Math.ceil(seconds / size), unit);
  }
  return format.format(seconds, "second");
}

const SIZE_UNITS = ["B", "KB", "MB", "GB", "TB"];

function formatSize(value: number | null | undefined, unit: number): string {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0) return NO_VALUE;
  // Compare the value as it is shown, so 1023.99 KB reads as 1 MB and not as 1024 KB.
  while (unit < SIZE_UNITS.length - 1 && Number(value.toFixed(unit ? 1 : 0)) >= 1024) {
    value /= 1024;
    unit++;
  }
  // Adding zero turns a negative zero into zero, which would print as "-0".
  return `${(value + 0).toLocaleString(i18n.language, { maximumFractionDigits: unit ? 1 : 0, useGrouping: false })} ${SIZE_UNITS[unit]}`;
}

/** A size in bytes as B, KB, MB, GB or TB (1024 steps). Zero is "0 B". */
export function formatBytes(bytes: number | null | undefined): string {
  return formatSize(bytes, 0);
}

/** A quota stored in megabytes: 512 is "512 MB", 1536 is "1.5 GB". */
export function formatMB(megabytes: number | null | undefined): string {
  return formatSize(megabytes, 2);
}

function isNumber(value: number | null | undefined): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

/** A whole number with the digit grouping of the panel language: 1,234,567. */
export function formatCount(value: number | null | undefined): string {
  return isNumber(value) ? value.toLocaleString(i18n.language, { maximumFractionDigits: 0 }) : NO_VALUE;
}

/** A value already in percent, with at most one decimal: 45.34 is "45.3%". */
export function formatPercent(percent: number | null | undefined): string {
  if (!isNumber(percent)) return NO_VALUE;
  return `${(percent + 0).toLocaleString(i18n.language, { maximumFractionDigits: 1, useGrouping: false })}%`;
}
