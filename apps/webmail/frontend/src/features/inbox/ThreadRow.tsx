// One row in the thread list.
//
// A stacked row: a colored round sender-initials avatar on the left, then
// a sender + timestamp line, the subject, and a 1-2 line muted preview.
// The row content is the open affordance (click anywhere) the way the
// reference mail client behaves; the checkbox is for bulk selection and
// stops propagation so ticking it does not also open the thread. Unread
// rows get a small accent dot, a subtly tinted background, and bolder
// text; `active` (the thread shown in the reading pane) gets a filled
// accent surface plus a solid left bar; `selected` (bulk checkbox) gets a
// muted highlight.

import clsx from "clsx";
import { formatRelative } from "@/lib/time";
import type { ThreadRowData } from "./useInboxQuery";

interface Props {
  data: ThreadRowData;
  selected: boolean;
  active: boolean;
  onToggle: () => void;
  onOpen: () => void;
}

export function ThreadRow({ data, selected, active, onToggle, onOpen }: Props) {
  const unread = !data.flags.includes("\\Seen");
  const rawSender = data.from ?? "";
  const sender = rawSender || "(unknown sender)";
  const subject = data.subject || "(no subject)";
  return (
    <li
      className={clsx(
        // The left accent bar lives on the row so it spans the full
        // height including the checkbox gutter.
        "group relative flex gap-3 border-b border-border/60 px-3 py-[var(--wm-row-y)] transition-colors",
        "before:absolute before:left-0 before:top-0 before:h-full before:w-[3px] before:content-['']",
        active
          ? "bg-primary/10 before:bg-primary"
          : selected
            ? "bg-accent/50 before:bg-transparent"
            : unread
              ? "bg-primary/[0.04] before:bg-transparent hover:bg-muted/60"
              : "before:bg-transparent hover:bg-muted/60",
      )}
    >
      <div className="flex items-center" onClick={(e) => e.stopPropagation()}>
        <input
          type="checkbox"
          checked={selected}
          onChange={onToggle}
          aria-label={`Select message from ${sender}`}
          className="size-4 rounded border-input accent-[hsl(var(--primary))] opacity-0 transition group-hover:opacity-100 checked:opacity-100 focus-visible:opacity-100"
        />
      </div>
      <button
        type="button"
        onClick={onOpen}
        aria-current={active ? "true" : undefined}
        aria-label={`Open thread from ${sender}: ${subject}`}
        className="flex min-w-0 flex-1 cursor-pointer gap-3 rounded-sm text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
      >
        <span className="relative shrink-0">
          {unread && (
            <span
              aria-hidden="true"
              className="absolute -left-2 top-1/2 size-2 -translate-y-1/2 rounded-full bg-primary"
            />
          )}
          <span
            aria-hidden="true"
            className={clsx(
              "mt-0.5 flex size-9 items-center justify-center rounded-full text-xs font-semibold ring-1 ring-inset ring-black/5",
              avatarTint(rawSender),
            )}
          >
            {initials(rawSender)}
          </span>
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex items-baseline justify-between gap-2">
            <span
              className={clsx(
                "truncate text-sm",
                unread ? "font-bold text-foreground" : "text-foreground/90",
              )}
            >
              {sender}
            </span>
            <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
              {data.received_at && formatRelative(new Date(data.received_at))}
            </span>
          </div>
          <div
            className={clsx(
              "truncate text-sm",
              unread ? "font-semibold text-foreground" : "text-foreground/80",
            )}
          >
            {subject}
          </div>
          <p className="line-clamp-2 text-xs text-muted-foreground">
            {data.preview}
          </p>
        </div>
      </button>
    </li>
  );
}

// initials derives up to two uppercase letters from a sender string. It
// prefers the local-part of an email address, falling back to the first
// glyphs of a display name.
function initials(from: string | null | undefined): string {
  const trimmed = (from ?? "").trim();
  const angleStart = trimmed.indexOf("<");
  const displayName = angleStart > 0 ? trimmed.slice(0, angleStart).trim() : "";
  const name =
    displayName ||
    (trimmed.includes("@") ? (trimmed.split("@")[0] ?? "") : trimmed);
  const parts = name.split(/[.\s_-]+/).filter(Boolean);
  const first = parts[0];
  if (!first) return "?";
  const second = parts[1];
  if (!second) return first.slice(0, 2).toUpperCase();
  return (first.charAt(0) + second.charAt(0)).toUpperCase();
}

// avatarTint maps a sender to one of a small set of soft, accessible
// tints so the same correspondent keeps a stable colour without needing
// a server-side palette. Soft fill + tinted ink reads well in both
// light and dark themes (vs the previous saturated solid-on-white).
const TINTS = [
  "bg-indigo-500/15 text-indigo-700 dark:text-indigo-300",
  "bg-sky-500/15 text-sky-700 dark:text-sky-300",
  "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
  "bg-amber-500/15 text-amber-800 dark:text-amber-300",
  "bg-rose-500/15 text-rose-700 dark:text-rose-300",
  "bg-violet-500/15 text-violet-700 dark:text-violet-300",
  "bg-teal-500/15 text-teal-700 dark:text-teal-300",
  "bg-fuchsia-500/15 text-fuchsia-700 dark:text-fuchsia-300",
] as const;

function avatarTint(from: string | null | undefined): string {
  const seed = from ?? "";
  let hash = 0;
  for (let i = 0; i < seed.length; i++) {
    hash = (hash * 31 + seed.charCodeAt(i)) >>> 0;
  }
  return TINTS[hash % TINTS.length] ?? TINTS[0];
}
