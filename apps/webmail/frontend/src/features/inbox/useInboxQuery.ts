// Inbox server-data hooks.
//
// `useThreadList` issues a JMAP-shape batch (`Email/query` then `Email/get`)
// using a back-reference token so the server resolves the second call's
// `ids` argument from the first call's result. Pagination is offset-based
// because the panel's RPC dispatcher returns a `position`-style window.
//
// `useFolderList` fetches all mailboxes once per session; the list is small
// and changes rarely. We mark it `staleTime: 5min` so the sidebar doesn't
// flicker on every navigation.

import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import type { MethodResponse } from "@/lib/rpc";
import { rpc, ref } from "@/lib/rpc";

interface QueryArgs {
  mailboxId: string;
  pageSize?: number;
}

export interface ThreadRowData {
  thread_id: string;
  email_id: string;
  from: string;
  subject: string;
  preview: string;
  received_at: string;
  flags: string[];
}

export interface ThreadListPageData {
  rows: ThreadRowData[];
  total: number;
  next: number;
}

export interface MailboxSummary {
  id: string;
  name: string;
  role: string;
  unread: number;
  total: number;
}

interface EmailQueryBody {
  ids?: string[];
  thread_ids?: string[];
  total?: number;
}

interface EmailGetRow {
  id: string;
  from?: { email?: string } | string;
  subject?: string;
  preview?: string;
  received_at?: string;
  flags?: string[];
}

interface EmailGetBody {
  list?: EmailGetRow[];
}

interface MailboxGetBody {
  list?: MailboxSummary[];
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

export function useThreadList({ mailboxId, pageSize = 50 }: QueryArgs) {
  return useInfiniteQuery({
    queryKey: ["threadList", mailboxId, pageSize],
    initialPageParam: 0,
    queryFn: async ({ pageParam }) => {
      const responses = await rpc([
        [
          "Email/query",
          {
            filter: { in_mailbox: mailboxId },
            sort: [{ property: "received_at", is_ascending: false }],
            position: pageParam,
            limit: pageSize,
            collapse_threads: true,
          },
          "0",
        ],
        [
          "Email/get",
          {
            ids: ref("0", "ids"),
            properties: [
              "thread_id",
              "from",
              "subject",
              "preview",
              "received_at",
              "flags",
            ],
          },
          "1",
        ],
      ]);
      const query = findBody<EmailQueryBody>(responses, "0");
      const get = findBody<EmailGetBody>(responses, "1");
      const list = get?.list ?? [];
      const ids = query?.ids ?? [];
      const threadIds = query?.thread_ids ?? [];
      // Email/get leaves out ids that are gone, so positions can differ.
      const rows: ThreadRowData[] = list.map((row) => ({
        thread_id: threadIds[ids.indexOf(row.id)] ?? "",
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

export function useFolderList() {
  return useQuery({
    queryKey: ["mailboxes"],
    queryFn: async () => {
      const responses = await rpc([["Mailbox/get", {}, "0"]]);
      const body = findBody<MailboxGetBody>(responses, "0");
      return body?.list ?? [];
    },
    staleTime: 5 * 60_000,
  });
}
