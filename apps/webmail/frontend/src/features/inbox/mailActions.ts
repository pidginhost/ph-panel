// Bulk mail actions: delete (move to Trash) and move-to-folder.
//
// The `Email/set` RPC already supports the `destroy` op and the
// `mailbox_ids` move patch server-side; the SPA only ever used it to
// mark `\Seen`. This hook wires the two missing day-one actions:
//
//   deleteEmails(ids)              -> Email/set { destroy: ids }
//   moveEmails(ids, targetMailbox) -> Email/set { update: { id: { mailbox_ids } } }
//
// Both are per-id best-effort server-side: the response splits ids into
// accepted (destroyed / updated) and rejected (not_destroyed /
// not_updated). We drop only the accepted ids from the loaded thread
// lists so a rejected message stays visible, then invalidate the list
// families so page gaps, destination folders, and mailbox tallies
// catch up with server state.

import { useCallback, useState } from "react";
import {
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { ThreadListPageData } from "./useInboxQuery";

interface EmailSetResult {
  updated?: string[];
  not_updated?: Record<string, unknown>;
  destroyed?: string[];
  not_destroyed?: Record<string, unknown>;
}

type AcceptedField = "updated" | "destroyed";

// acceptedIds returns the requested ids the server confirmed in the
// given result field, dropping any confirmed id that was not part of
// the request (defensive against a server echoing extra ids).
export function acceptedIds(
  body: EmailSetResult | undefined,
  requested: string[],
  field: AcceptedField,
): string[] {
  const confirmed = new Set(body?.[field] ?? []);
  return requested.filter((id) => confirmed.has(id));
}

// removeRowsFromInfiniteData drops the named rows from every page,
// returning the same reference when nothing matched so React Query can
// skip a needless re-render.
export function removeRowsFromInfiniteData(
  data: InfiniteData<ThreadListPageData> | undefined,
  ids: string[],
): InfiniteData<ThreadListPageData> | undefined {
  if (!data?.pages || ids.length === 0) return data;
  const drop = new Set(ids);
  let changed = false;
  const nextPages = data.pages.map((page) => {
    const rows = page.rows.filter((r) => !drop.has(r.email_id));
    if (rows.length === page.rows.length) return page;
    changed = true;
    return { ...page, rows };
  });
  if (!changed) return data;
  return { ...data, pages: nextPages };
}

function removeCachedRows(qc: QueryClient, ids: string[]): void {
  if (ids.length === 0) return;
  qc.setQueriesData<InfiniteData<ThreadListPageData>>(
    { queryKey: ["threadList"] },
    (old) => removeRowsFromInfiniteData(old, ids),
  );
  qc.setQueriesData<InfiniteData<ThreadListPageData>>(
    { queryKey: ["searchResults"] },
    (old) => removeRowsFromInfiniteData(old, ids),
  );
}

function invalidateMailActionQueries(qc: QueryClient): void {
  void qc.invalidateQueries({ queryKey: ["threadList"] });
  void qc.invalidateQueries({ queryKey: ["searchResults"] });
  void qc.invalidateQueries({ queryKey: ["mailboxes"] });
  void qc.invalidateQueries({ queryKey: ["thread"] });
}

export interface MailActions {
  deleteEmails(ids: string[]): Promise<string[]>;
  moveEmails(ids: string[], targetMailboxId: string): Promise<string[]>;
  isPending: boolean;
}

// useMailActions exposes delete + move over the loaded thread lists.
// Each call resolves with the ids the server accepted (so callers can
// clear selection or navigate only on real success); a transport error
// rejects and leaves the cache untouched.
export function useMailActions(): MailActions {
  const qc = useQueryClient();
  const [pending, setPending] = useState(0);

  const run = useCallback(
    async (
      ids: string[],
      args: Record<string, unknown>,
      field: AcceptedField,
    ): Promise<string[]> => {
      if (ids.length === 0) return [];
      setPending((n) => n + 1);
      try {
        const body = await call<EmailSetResult>("Email/set", args);
        const accepted = acceptedIds(body, ids, field);
        if (accepted.length > 0) {
          removeCachedRows(qc, accepted);
          invalidateMailActionQueries(qc);
        }
        return accepted;
      } finally {
        setPending((n) => n - 1);
      }
    },
    [qc],
  );

  const deleteEmails = useCallback(
    (ids: string[]) => run(ids, { destroy: ids }, "destroyed"),
    [run],
  );

  const moveEmails = useCallback(
    (ids: string[], targetMailboxId: string) =>
      run(
        ids,
        {
          update: Object.fromEntries(
            ids.map((id) => [id, { mailbox_ids: targetMailboxId }]),
          ),
        },
        "updated",
      ),
    [run],
  );

  return { deleteEmails, moveEmails, isPending: pending > 0 };
}
