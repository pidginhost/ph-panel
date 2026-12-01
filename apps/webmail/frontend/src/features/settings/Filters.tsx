// Mail-filter (Sieve) settings panel.
//
// Lists the account's filters and edits them as one set: the model is
// replace-not-merge, so every change edits a local working copy and the
// explicit Save writes the whole set via Filter/set. The panel core
// validates each rule, stores it, and reprovisions the managed Sieve
// script; a rejected set surfaces its stable error code, mapped here to
// a readable message.

import { useEffect, useRef, useState } from "react";
import { RpcError } from "@/lib/rpc";
import type { MailFilter } from "@/lib/types";
import { useFilters, useReplaceFilters } from "./useFilters";

const FIELDS: { value: string; label: string }[] = [
  { value: "from", label: "From" },
  { value: "to", label: "To" },
  { value: "cc", label: "Cc" },
  { value: "subject", label: "Subject" },
  { value: "body", label: "Body" },
];

const OPERATORS: { value: string; label: string }[] = [
  { value: "contains", label: "contains" },
  { value: "is", label: "is" },
];

const ACTIONS: { value: string; label: string }[] = [
  { value: "keep", label: "Keep in inbox" },
  { value: "fileinto", label: "Move to folder" },
  { value: "redirect", label: "Forward to" },
  { value: "discard", label: "Discard" },
];

// MAX_FILTERS mirrors the core panel's per-account ceiling.
const MAX_FILTERS = 25;

const ERROR_MESSAGES: Record<string, string> = {
  email_filters_too_many: `Too many filters (max ${MAX_FILTERS}).`,
  email_filter_name_invalid: "A filter name is invalid or too long.",
  email_filter_field_invalid: "Choose a valid field to match.",
  email_filter_operator_invalid: "Choose a valid match type.",
  email_filter_value_invalid: "Enter a value to match (up to 255 characters).",
  email_filter_destination_invalid: "Enter a valid destination.",
  email_filter_action_invalid: "Choose a valid action.",
};

function needsDestination(action: string): boolean {
  return action === "redirect" || action === "fileinto";
}

function destinationLabel(action: string): string {
  return action === "redirect" ? "Forward to (email)" : "Folder name";
}

function newFilter(): MailFilter {
  return {
    id: "",
    name: "",
    enabled: true,
    field: "from",
    operator: "contains",
    value: "",
    action: "keep",
    destination: "",
  };
}

function errorMessage(err: unknown): string {
  if (err instanceof RpcError) {
    return ERROR_MESSAGES[err.detail] ?? `Could not save filters (${err.detail}).`;
  }
  return "Could not save filters.";
}

function sameFilters(a: MailFilter[] | null, b: MailFilter[] | null): boolean {
  return JSON.stringify(a ?? []) === JSON.stringify(b ?? []);
}

export function Filters() {
  const { data, isLoading, error } = useFilters();
  const replace = useReplaceFilters();
  const [working, setWorking] = useState<MailFilter[] | null>(null);
  const [baseline, setBaseline] = useState<MailFilter[] | null>(null);
  const baselineRef = useRef<MailFilter[] | null>(null);

  useEffect(() => {
    if (data === undefined) return;
    const previousBaseline = baselineRef.current;
    baselineRef.current = data;
    setBaseline(data);
    setWorking((current) => {
      const hasLocalChanges =
        current !== null &&
        previousBaseline !== null &&
        !sameFilters(current, previousBaseline);
      return hasLocalChanges ? current : data;
    });
  }, [data]);

  const rows = working ?? [];
  const dirty =
    working !== null &&
    baseline !== null &&
    !sameFilters(working, baseline);

  function patchRow(index: number, patch: Partial<MailFilter>) {
    setWorking(rows.map((f, i) => (i === index ? { ...f, ...patch } : f)));
  }

  function removeRow(index: number) {
    setWorking(rows.filter((_, i) => i !== index));
  }

  function addRow() {
    setWorking([...rows, newFilter()]);
  }

  function save() {
    if (working) {
      replace.mutate(working, {
        onSuccess: (filters) => setWorking(filters),
      });
    }
  }

  return (
    <section className="max-w-3xl space-y-4">
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold">Mail filters</h2>
        <button
          type="button"
          onClick={addRow}
          disabled={working === null || rows.length >= MAX_FILTERS}
          className="rounded-lg border border-input px-3 py-1.5 text-sm font-medium transition hover:bg-muted disabled:opacity-60"
        >
          Add filter
        </button>
      </div>
      <p className="text-sm text-muted-foreground">
        Rules run on incoming mail in order. Up to {MAX_FILTERS} filters.
      </p>

      {isLoading && (
        <p className="text-sm text-muted-foreground">Loading filters…</p>
      )}
      {error && (
        <p role="alert" className="text-sm text-destructive">
          Failed to load filters.
        </p>
      )}
      {replace.isError && (
        <p role="alert" className="text-sm text-destructive">
          {errorMessage(replace.error)}
        </p>
      )}

      {working !== null && rows.length === 0 && !isLoading && (
        <p className="text-sm text-muted-foreground">
          No filters yet. Add one to sort incoming mail automatically.
        </p>
      )}

      <ul className="space-y-3">
        {rows.map((f, i) => (
          <li
            key={f.id || `new-${i}`}
            className="space-y-3 rounded-lg border border-border bg-card p-4"
          >
            <div className="flex items-center justify-between gap-2">
              <input
                value={f.name}
                onChange={(e) => patchRow(i, { name: e.target.value })}
                placeholder={`Filter ${i + 1}`}
                aria-label={`Filter ${i + 1} name`}
                className="flex-1 rounded-lg border border-input bg-background px-3 py-1.5 text-sm font-medium outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
              />
              <label className="flex shrink-0 items-center gap-1.5 text-sm">
                <input
                  type="checkbox"
                  checked={f.enabled}
                  onChange={(e) => patchRow(i, { enabled: e.target.checked })}
                  aria-label={`Filter ${i + 1} enabled`}
                />
                Enabled
              </label>
              <button
                type="button"
                onClick={() => removeRow(i)}
                aria-label={`Delete filter ${i + 1}`}
                className="rounded-md px-2 py-1 text-sm font-medium text-destructive transition hover:bg-muted"
              >
                Delete
              </button>
            </div>

            <div className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-muted-foreground">If</span>
              <select
                value={f.field}
                onChange={(e) => patchRow(i, { field: e.target.value })}
                aria-label={`Filter ${i + 1} field`}
                className="rounded-lg border border-input bg-background px-2 py-1.5 outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
              >
                {FIELDS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
              <select
                value={f.operator}
                onChange={(e) => patchRow(i, { operator: e.target.value })}
                aria-label={`Filter ${i + 1} match type`}
                className="rounded-lg border border-input bg-background px-2 py-1.5 outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
              >
                {OPERATORS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
              <input
                value={f.value}
                onChange={(e) => patchRow(i, { value: e.target.value })}
                placeholder="value"
                aria-label={`Filter ${i + 1} value`}
                className="min-w-40 flex-1 rounded-lg border border-input bg-background px-2 py-1.5 outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
              />
            </div>

            <div className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-muted-foreground">then</span>
              <select
                value={f.action}
                onChange={(e) => patchRow(i, { action: e.target.value })}
                aria-label={`Filter ${i + 1} action`}
                className="rounded-lg border border-input bg-background px-2 py-1.5 outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
              >
                {ACTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
              {needsDestination(f.action) && (
                <input
                  value={f.destination ?? ""}
                  onChange={(e) => patchRow(i, { destination: e.target.value })}
                  placeholder={destinationLabel(f.action)}
                  aria-label={`Filter ${i + 1} destination`}
                  className="min-w-48 flex-1 rounded-lg border border-input bg-background px-2 py-1.5 outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
                />
              )}
            </div>
          </li>
        ))}
      </ul>

      <div className="flex items-center gap-3">
        <button
          type="button"
          onClick={save}
          disabled={!dirty || replace.isPending}
          className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-60"
        >
          {replace.isPending ? "Saving…" : "Save filters"}
        </button>
        {dirty && !replace.isPending && (
          <span className="text-sm text-muted-foreground">Unsaved changes</span>
        )}
      </div>
    </section>
  );
}
