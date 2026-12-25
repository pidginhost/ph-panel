// Search client-side state.
//
// Mirrors the JMAP-shape Filter the backend's Email/query handler
// accepts (apps/webmail/internal/http/methods/email.go). The store
// keeps:
//
//   - the in-flight free-text query (debounced into the request),
//   - the chip-level filter terms,
//   - the date range,
//   - the active mailbox scope (root in_mailbox),
//   - the optional saved-search id when /search/:savedId hydrated us.
//
// A buildFilter() helper turns the store state into the Filter tree
// the backend expects: free-text becomes subject OR body, chips +
// dates AND on top. validateFilter on the server is the source of
// truth; this client only enforces the obvious shape (non-empty
// strings) to keep the UX responsive.

import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { create } from "zustand";

import type { MethodResponse } from "@/lib/rpc";
import { ref, rpc } from "@/lib/rpc";
import type { Filter } from "@/lib/types";

/** SearchState is the UI-only state behind the search bar + chips. */
export interface SearchState {
  /** Root mailbox scope; required by the backend. Defaults to mbox-inbox. */
  mailboxId: string;
  /** Free-text query the user typed; runs as subject OR body. */
  text: string;
  /** Optional chip values. Empty string = chip not active. */
  from: string;
  to: string;
  cc: string;
  bcc: string;
  /** has_attachment chip. undefined = no chip, true/false = active filter. */
  hasAttachment: boolean | undefined;
  /** Inclusive lower bound on internal date. Empty string = no bound. */
  after: string;
  /** Exclusive upper bound on internal date. Empty string = no bound. */
  before: string;
  /** When non-empty, the search hydrated from a saved search. */
  savedSearchId: string;

  setMailbox(id: string): void;
  setText(text: string): void;
  setChip(key: "from" | "to" | "cc" | "bcc", value: string): void;
  setHasAttachment(value: boolean | undefined): void;
  setDateRange(after: string, before: string): void;
  hydrateFromFilter(filter: Filter, savedSearchId: string): void;
  clear(): void;
}

type SearchFilterState = Pick<
  SearchState,
  | "mailboxId"
  | "text"
  | "from"
  | "to"
  | "cc"
  | "bcc"
  | "hasAttachment"
  | "after"
  | "before"
>;

const initial: Omit<
  SearchState,
  | "setMailbox"
  | "setText"
  | "setChip"
  | "setHasAttachment"
  | "setDateRange"
  | "hydrateFromFilter"
  | "clear"
> = {
  mailboxId: "mbox-inbox",
  text: "",
  from: "",
  to: "",
  cc: "",
  bcc: "",
  hasAttachment: undefined,
  after: "",
  before: "",
  savedSearchId: "",
};

export const useSearch = create<SearchState>((set) => ({
  ...initial,
  setMailbox: (id) => set({ mailboxId: id, savedSearchId: "" }),
  setText: (text) => set({ text, savedSearchId: "" }),
  setChip: (key, value) =>
    set((s) => ({ ...s, [key]: value, savedSearchId: "" })),
  setHasAttachment: (value) => set({ hasAttachment: value, savedSearchId: "" }),
  setDateRange: (after, before) => set({ after, before, savedSearchId: "" }),
  hydrateFromFilter: (filter, savedSearchId) =>
    set({
      ...fieldsFromFilter(filter),
      savedSearchId,
    }),
  clear: () => set({ ...initial }),
}));

function trim(value?: string): string {
  return value ? value.trim() : "";
}

function serializeDate(value: string | undefined): string {
  if (!value) return "";
  // tygo emits Go time.Time as string; backend expects RFC3339. We
  // normalize to the YYYY-MM-DD prefix the date picker renders so
  // the user sees the same value they entered.
  return value.slice(0, 10);
}

function fieldsFromFilter(filter: Filter): SearchFilterState {
  const fields: SearchFilterState = {
    mailboxId: trim(filter.in_mailbox) || "mbox-inbox",
    text: "",
    from: "",
    to: "",
    cc: "",
    bcc: "",
    hasAttachment: undefined,
    after: "",
    before: "",
  };
  collectFilterFields(filter, true, fields);
  return fields;
}

function collectFilterFields(
  filter: Filter,
  root: boolean,
  fields: SearchFilterState,
): void {
  if (root && filter.has_attachment !== undefined) {
    fields.hasAttachment = filter.has_attachment;
  }

  const text = textFromFilter(filter);
  if (text) {
    fields.text = text;
    return;
  }

  if (!filter.conditions || filter.conditions.length === 0) {
    collectTerminalFields(filter, root, fields);
    return;
  }

  if (filter.operator && filter.operator !== "AND") {
    return;
  }
  for (const condition of filter.conditions) {
    collectFilterFields(condition, false, fields);
  }
}

function collectTerminalFields(
  filter: Filter,
  root: boolean,
  fields: SearchFilterState,
): void {
  fields.from = trim(filter.from) || fields.from;
  fields.to = trim(filter.to) || fields.to;
  fields.cc = trim(filter.cc) || fields.cc;
  fields.bcc = trim(filter.bcc) || fields.bcc;
  if (root && filter.has_attachment !== undefined) {
    fields.hasAttachment = filter.has_attachment;
  }
  fields.after = serializeDate(filter.after) || fields.after;
  fields.before = serializeDate(filter.before) || fields.before;
}

function textFromFilter(filter: Filter): string {
  if (
    filter.operator !== "OR" ||
    !filter.conditions ||
    filter.conditions.length !== 2
  ) {
    return "";
  }

  let subject = "";
  let body = "";
  for (const condition of filter.conditions) {
    if (
      condition.operator ||
      condition.conditions ||
      hasNonTextField(condition)
    ) {
      return "";
    }
    const conditionSubject = trim(condition.subject);
    const conditionBody = trim(condition.body);
    if (conditionSubject && conditionBody) {
      return "";
    }
    if (conditionSubject) {
      subject = conditionSubject;
      continue;
    }
    if (conditionBody) {
      body = conditionBody;
      continue;
    }
    return "";
  }
  return subject && subject === body ? subject : "";
}

function hasNonTextField(filter: Filter): boolean {
  return Boolean(
    trim(filter.in_mailbox) ||
      trim(filter.text) ||
      trim(filter.from) ||
      trim(filter.to) ||
      trim(filter.cc) ||
      trim(filter.bcc) ||
      filter.has_attachment !== undefined ||
      filter.before ||
      filter.after,
  );
}

/**
 * buildFilter assembles a Filter tree from the current useSearch
 * state. Free-text + chips + dates compose under a root AND; the
 * free-text term itself is a subject OR body sub-tree.
 *
 * The returned filter always carries the root mailbox id. Empty
 * fields are omitted so the backend's `omitempty` decoding sees the
 * minimal payload.
 */
export function buildFilter(state: SearchFilterState): Filter {
  // Collect chips + dates onto a single base terminal so the wire
  // payload stays the JMAP-equivalent
  // {from, to, ..., before, after} rather than a degenerate
  // AND tree of one-field terminals. has_attachment stays on the root
  // because the backend applies it as a whole-result MIME post-filter.
  const base: Filter = { in_mailbox: "" };
  let baseUsed = false;
  if (state.from) {
    base.from = state.from;
    baseUsed = true;
  }
  if (state.to) {
    base.to = state.to;
    baseUsed = true;
  }
  if (state.cc) {
    base.cc = state.cc;
    baseUsed = true;
  }
  if (state.bcc) {
    base.bcc = state.bcc;
    baseUsed = true;
  }
  if (state.after) {
    base.after = rfc3339Midnight(state.after);
    baseUsed = true;
  }
  if (state.before) {
    base.before = rfc3339Midnight(state.before);
    baseUsed = true;
  }

  const text = state.text.trim();
  const textTree: Filter | null = text
    ? {
        in_mailbox: "",
        operator: "OR",
        conditions: [
          { in_mailbox: "", subject: text },
          { in_mailbox: "", body: text },
        ],
      }
    : null;

  const withAttachment = (filter: Filter): Filter => {
    if (state.hasAttachment === undefined) {
      return filter;
    }
    return { ...filter, has_attachment: state.hasAttachment };
  };

  if (!baseUsed && !textTree) {
    return withAttachment({ in_mailbox: state.mailboxId });
  }
  if (baseUsed && !textTree) {
    return withAttachment({ ...base, in_mailbox: state.mailboxId });
  }
  if (!baseUsed && textTree) {
    return withAttachment({ ...textTree, in_mailbox: state.mailboxId });
  }
  // Both: AND the chip/dates terminal with the text OR-tree.
  return withAttachment({
    in_mailbox: state.mailboxId,
    operator: "AND",
    conditions: [base, textTree as Filter],
  });
}

function rfc3339Midnight(yyyy_mm_dd: string): string {
  // The backend validates "before > after is OK" so we don't error
  // on inverted ranges; we just submit them.
  return `${yyyy_mm_dd}T00:00:00Z`;
}

/** Row shape useSearchResults yields to the SPA, mirroring useThreadList. */
export interface SearchRow {
  thread_id: string;
  email_id: string;
  from: string;
  subject: string;
  preview: string;
  received_at: string;
  flags: string[];
}

interface EmailQueryBody {
  ids?: string[];
  thread_ids?: string[];
  total?: number;
}

interface EmailGetRow {
  id: string;
  thread_id?: string;
  from?: { email?: string } | string;
  subject?: string;
  preview?: string;
  received_at?: string;
  flags?: string[];
}

interface EmailGetBody {
  list?: EmailGetRow[];
}

function findBody<T>(
  responses: MethodResponse[],
  callId: string,
): T | undefined {
  const matched = responses.find((r) => r[2] === callId);
  return matched ? (matched[1] as T) : undefined;
}

function fromAddress(from: EmailGetRow["from"]): string {
  if (!from) return "";
  if (typeof from === "string") return from;
  return from.email ?? "";
}

const searchRowProperties = [
  "thread_id",
  "from",
  "subject",
  "preview",
  "received_at",
  "flags",
];

/**
 * useSearchResults runs the search behind useInfiniteQuery so the
 * ThreadList can scroll past the first page. Search mode sends
 * collapse_threads=true so hits collapse to one row per conversation,
 * matching the inbox; the backend threads the matched result set and
 * returns the matching message as each thread's representative.
 *
 * The query key serializes the full filter shape so two stores with
 * different chips do not share results.
 */
export function useSearchResults(pageSize = 50) {
  const mailboxId = useSearch((s) => s.mailboxId);
  const text = useSearch((s) => s.text);
  const from = useSearch((s) => s.from);
  const to = useSearch((s) => s.to);
  const cc = useSearch((s) => s.cc);
  const bcc = useSearch((s) => s.bcc);
  const hasAttachment = useSearch((s) => s.hasAttachment);
  const after = useSearch((s) => s.after);
  const before = useSearch((s) => s.before);
  const filter = useMemo(
    () =>
      buildFilter({
        mailboxId,
        text,
        from,
        to,
        cc,
        bcc,
        hasAttachment,
        after,
        before,
      }),
    [after, bcc, before, cc, from, hasAttachment, mailboxId, text, to],
  );
  const folderOnly = isFolderOnly(filter);

  return useInfiniteQuery({
    queryKey: ["searchResults", filter, pageSize],
    enabled: !folderOnly,
    initialPageParam: 0,
    queryFn: async ({ pageParam }) => {
      const responses = await rpc([
        [
          "Email/query",
          {
            filter,
            sort: [{ property: "received_at", is_ascending: false }],
            position: pageParam,
            limit: pageSize,
            collapse_threads: true,
          },
          "0",
        ],
        [
          "Email/get",
          { ids: ref("0", "ids"), properties: searchRowProperties },
          "1",
        ],
      ]);
      const query = findBody<EmailQueryBody>(responses, "0");
      const getBody = findBody<EmailGetBody>(responses, "1");
      const ids = query?.ids ?? [];
      const list = getBody?.list ?? [];
      // Email/get leaves out ids that are gone, so positions can differ.
      const rows: SearchRow[] = list.map((row) => ({
        thread_id:
          row.thread_id || query?.thread_ids?.[ids.indexOf(row.id)] || "",
        email_id: row.id,
        from: fromAddress(row.from),
        subject: row.subject ?? "",
        preview: row.preview ?? "",
        received_at: row.received_at ?? "",
        flags: row.flags ?? [],
      }));
      return {
        rows,
        total: query?.total ?? rows.length,
        next: pageParam + ids.length,
      };
    },
    getNextPageParam: (last) =>
      last.next < last.total ? last.next : undefined,
  });
}

/** Keep in sync with backend filterIsFolderView. */
export function isFolderOnly(filter: Filter): boolean {
  if (filter.operator || (filter.conditions && filter.conditions.length > 0)) {
    return false;
  }
  if (filter.text || filter.from || filter.to || filter.cc || filter.bcc) {
    return false;
  }
  if (filter.subject || filter.body) {
    return false;
  }
  if (filter.has_attachment !== undefined && filter.has_attachment !== null) {
    return false;
  }
  if (filter.before || filter.after) {
    return false;
  }
  return true;
}
