// Read-receipts panel.
//
// Lists the inbound MDNs (message disposition notifications) the server
// matched against messages this mailbox sent with "request a read
// receipt" enabled. The matcher runs on the mail read path, so a receipt
// appears here once the MDN has been opened in the mailbox. Read-only.

import { useQuery } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { ReceiptListOut } from "@/lib/types";

function formatReceivedAt(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

export function Receipts() {
  const { data, isLoading, isError } = useQuery({
    queryKey: ["receipts"],
    queryFn: async () => {
      const body = await call<ReceiptListOut>("Receipt/list");
      return body?.list ?? [];
    },
    staleTime: 60_000,
  });

  const list = data ?? [];

  return (
    <section className="max-w-2xl">
      <h2 className="text-lg font-semibold tracking-tight">Read receipts</h2>
      <p className="mt-1 text-sm text-muted-foreground">
        Confirmations from recipients whose mail client honoured a read
        receipt you requested.
      </p>

      {isLoading && (
        <p className="mt-6 text-sm text-muted-foreground">Loading receipts…</p>
      )}
      {isError && !isLoading && (
        <p role="alert" className="mt-6 text-sm text-destructive">
          Couldn’t load read receipts.
        </p>
      )}
      {!isLoading && !isError && list.length === 0 && (
        <p className="mt-6 text-sm text-muted-foreground">
          No read receipts yet.
        </p>
      )}

      {list.length > 0 && (
        <ul className="mt-6 space-y-2">
          {list.map((r) => (
            <li
              key={r.id}
              className="flex items-center justify-between gap-3 rounded-lg border border-border bg-card px-4 py-3"
            >
              <div className="min-w-0">
                <p className="truncate text-sm font-medium text-foreground">
                  {r.reporting_from || r.final_recipient || "Unknown sender"}
                </p>
                <p className="truncate text-xs text-muted-foreground">
                  {formatReceivedAt(r.received_at)}
                </p>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <span className="rounded-full bg-secondary px-2 py-0.5 text-xs font-medium capitalize text-secondary-foreground">
                  {r.receipt_status}
                </span>
                {!r.matched && (
                  <span
                    title="No matching request was on file for this receipt."
                    className="rounded-full bg-amber-500/15 px-2 py-0.5 text-xs font-medium text-amber-600"
                  >
                    unmatched
                  </span>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
