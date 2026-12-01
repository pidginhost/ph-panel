// Relative time formatting for message list and thread headers.
//
// Thresholds:
//   <  1 minute    -> "now"
//   <  1 hour      -> "<N>m"
//   <  1 day       -> "<N>h"
//   <  1 week      -> "<N>d"
//   >= 1 week      -> locale date (e.g. "5/22/2026" on en-US)
//
// formatRelative accepts an optional `now` reference so callers (and tests)
// can pin the clock. Future dates are clamped to "now".

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const WEEK = 7 * DAY;

export function formatRelative(date: Date, now: Date = new Date()): string {
  const diff = now.getTime() - date.getTime();
  if (diff < MINUTE) return "now";
  if (diff < HOUR) return `${Math.floor(diff / MINUTE)}m`;
  if (diff < DAY) return `${Math.floor(diff / HOUR)}h`;
  if (diff < WEEK) return `${Math.floor(diff / DAY)}d`;
  return date.toLocaleDateString();
}
