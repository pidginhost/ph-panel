// ThreadView — the reading pane.
//
// Rendered as the third column of the inbox 3-pane layout (folders |
// list | reading pane) when a `:threadId` is present in the URL. Fetches
// a thread plus its messages with a JMAP-shape batch:
//   0. `Thread/get` returns the ordered `email_ids` for the thread.
//   1. `Email/get` resolves `#0/list/0/email_ids` to load every message
//      body the user will see.
// Back-references mean we never round-trip the email id list to the
// client and back; the server resolves it in one request.
//
// A toolbar across the top carries Reply / Reply all / Forward and a
// Close control; the same actions are bound to keyboard shortcuts
// (scope `inbox`): r = reply, Escape = close the pane.
//
// Remote images are blocked by default. Per-sender or per-message opt-in
// will land in a later iteration; the prop is wired so the UI surface is
// already correct.

import { useEffect, useMemo } from "react";
import { useNavigate, useParams } from "react-router";
import {
  type InfiniteData,
  type QueryClient,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import type { MethodResponse } from "@/lib/rpc";
import { call, rpc } from "@/lib/rpc";
import { keyboard } from "@/lib/keyboard";
import {
  inboxMailboxURL,
  mailboxIDFromRouteParam,
  threadIDFromRouteParam,
} from "@/lib/mailboxRoutes";
import {
  ArchiveIcon,
  CloseIcon,
  ForwardIcon,
  ReplyAllIcon,
  ReplyIcon,
  TrashIcon,
} from "@/components/icons";
import {
  useFolderList,
  type ThreadListPageData,
} from "@/features/inbox/useInboxQuery";
import { useMailActions } from "@/features/inbox/mailActions";
import { MoveMenu } from "@/features/inbox/MoveMenu";
import { MessageView, type MessageData } from "./MessageView";
import { QuickReply } from "./QuickReply";

interface EmailGetBody {
  list?: MessageData[];
}

interface EmailSetOut {
  updated?: string[];
  not_updated?: Record<string, unknown>;
}

function findBody<T>(
  responses: MethodResponse[],
  callId: string,
): T | undefined {
  const matched = responses.find((r) => r[2] === callId);
  return matched ? (matched[1] as T) : undefined;
}

export default function ThreadView() {
  const { mailbox, threadId } = useParams<{
    mailbox: string;
    threadId: string;
  }>();
  const mailboxID = mailboxIDFromRouteParam(mailbox) ?? "INBOX";
  const decodedThreadID = threadIDFromRouteParam(threadId);
  const nav = useNavigate();
  const queryClient = useQueryClient();

  const { data, isLoading } = useQuery({
    queryKey: ["thread", decodedThreadID],
    queryFn: async () => {
      const responses = await rpc([
        ["Thread/get", { ids: [decodedThreadID] }, "0"],
        [
          "Email/get",
          {
            ids: "#0/list/0/email_ids",
            properties: [
              "from",
              "to",
              "subject",
              "message_id",
              "in_reply_to",
              "references",
              "reply_to",
              "date",
              "received_at",
              "body_html",
              "body_text",
              "attachments",
              "mailbox_id",
              "uidvalidity",
              "uid",
            ],
          },
          "1",
        ],
      ]);
      const body = findBody<EmailGetBody>(responses, "1");
      return { messages: body?.list ?? [] };
    },
    enabled: !!decodedThreadID,
  });

  // Mark every message in the opened thread \Seen once it loads, then
  // patch the thread-list cache for ids the server accepted. Fire-and-forget:
  // a failed flag toggle must not block reading. Keyed on the id list so
  // re-opening the same thread does not re-fire on every render.
  const seenIds = useMemo(
    () => (data?.messages ?? []).map((m) => m.id).filter(Boolean),
    [data],
  );
  const seenKey = seenIds.join(",");
  useEffect(() => {
    if (seenIds.length === 0) return;
    let cancelled = false;
    void (async () => {
      try {
        const body = await call<EmailSetOut>("Email/set", {
          update: Object.fromEntries(
            seenIds.map((id) => [id, { keywords: { "\\Seen": true } }]),
          ),
        });
        const accepted = acceptedEmailSetUpdates(body, seenIds);
        if (accepted.length !== seenIds.length) {
          console.warn("mark thread seen rejected", body?.not_updated ?? {});
        }
        if (cancelled) return;
        // Clear the unread dot by patching the cached thread rows in place
        // rather than invalidating ["mailboxes"]/["threadList"]: a refetch
        // here raced the live mailbox stream and could blank the folder
        // list. The folder unread tally catches up on the next stream tick.
        markCachedThreadRowsSeen(queryClient, accepted);
      } catch (err) {
        console.warn("mark thread seen failed", err);
      }
    })();
    return () => {
      cancelled = true;
    };
    // seenKey is the stable string signature of seenIds; queryClient is stable.
  }, [seenKey, queryClient]);

  const reply = () =>
    nav(`/compose?${new URLSearchParams({ reply: decodedThreadID ?? "" })}`);
  const replyAll = () =>
    nav(
      `/compose?${new URLSearchParams({
        reply: decodedThreadID ?? "",
        all: "1",
      })}`,
    );
  const forward = () =>
    nav(`/compose?${new URLSearchParams({ forward: decodedThreadID ?? "" })}`);
  const close = () => nav(inboxMailboxURL(mailboxID));

  // Thread-level delete / move act on every message id in the open
  // thread, then return to the list only when the server accepted the
  // whole thread. The hook prunes accepted ids; failures are logged,
  // not thrown.
  const { data: folders } = useFolderList();
  const { deleteEmails, moveEmails, isPending: actionPending } =
    useMailActions();
  const archiveFolder = (folders ?? []).find((f) => f.role === "archive");

  function runThreadAction(action: Promise<string[]>) {
    void action
      .then((accepted) => {
        if (accepted.length === seenIds.length) close();
      })
      .catch((err) => console.warn("thread action failed", err));
  }
  const onDelete = () => runThreadAction(deleteEmails(seenIds));
  const onArchive = () => {
    if (archiveFolder) runThreadAction(moveEmails(seenIds, archiveFolder.id));
  };
  const onMove = (target: string) =>
    runThreadAction(moveEmails(seenIds, target));

  useEffect(() => {
    const offs: Array<() => void> = [];
    offs.push(
      keyboard.register({
        combo: "r",
        scope: "inbox",
        handler: () =>
          nav(
            `/compose?${new URLSearchParams({ reply: decodedThreadID ?? "" })}`,
          ),
        description: "Reply",
      }),
    );
    offs.push(
      keyboard.register({
        combo: "Escape",
        scope: "inbox",
        handler: () => nav(inboxMailboxURL(mailboxID)),
        description: "Back to list",
      }),
    );
    return () => offs.forEach((o) => o());
  }, [nav, mailboxID, decodedThreadID]);

  const replyTarget = data?.messages.at(-1);

  return (
    <div className="flex h-full min-w-0 flex-col bg-background">
      <div className="flex items-center gap-2 border-b border-border bg-card/40 px-3 py-2 backdrop-blur">
        <div className="inline-flex items-center gap-0.5 rounded-lg border border-border bg-background p-0.5 shadow-sm">
          <button
            type="button"
            onClick={reply}
            aria-label="Reply"
            title="Reply"
            className="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ReplyIcon className="size-4" />
            <span className="hidden sm:inline">Reply</span>
          </button>
          <button
            type="button"
            onClick={replyAll}
            aria-label="Reply all"
            title="Reply all"
            className="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ReplyAllIcon className="size-4" />
            <span className="hidden md:inline">Reply all</span>
          </button>
          <button
            type="button"
            onClick={forward}
            aria-label="Forward"
            title="Forward"
            className="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ForwardIcon className="size-4" />
            <span className="hidden md:inline">Forward</span>
          </button>
        </div>
        <div className="ml-auto inline-flex items-center gap-0.5 rounded-lg border border-border bg-background p-0.5 shadow-sm">
          {archiveFolder && archiveFolder.id !== mailboxID && (
            <button
              type="button"
              onClick={onArchive}
              disabled={actionPending || seenIds.length === 0}
              aria-label="Archive"
              title="Archive"
              className="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50"
            >
              <ArchiveIcon className="size-4" />
              <span className="hidden md:inline">Archive</span>
            </button>
          )}
          <button
            type="button"
            onClick={onDelete}
            disabled={actionPending || seenIds.length === 0}
            aria-label="Delete"
            title="Delete"
            className="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50"
          >
            <TrashIcon className="size-4" />
            <span className="hidden md:inline">Delete</span>
          </button>
          <MoveMenu
            folders={folders ?? []}
            currentMailboxId={mailboxID}
            busy={actionPending || seenIds.length === 0}
            onMove={onMove}
            buttonClassName="flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50"
          />
          <button
            type="button"
            onClick={close}
            aria-label="Close"
            title="Close"
            className="flex items-center justify-center rounded-md p-1.5 text-foreground/70 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <CloseIcon className="size-4" />
          </button>
        </div>
      </div>

      {isLoading ? (
        <p className="flex-1 p-6 text-sm text-muted-foreground">Loading…</p>
      ) : (
        <>
          <div className="min-w-0 flex-1 overflow-y-auto overflow-x-hidden p-4 md:p-6">
            <div className="w-full min-w-0 space-y-4">
              {data?.messages.map((m) => (
                <MessageView key={m.id} message={m} allowRemoteImages={false} />
              ))}
            </div>
          </div>
          {replyTarget && decodedThreadID && (
            <QuickReply
              message={replyTarget}
              threadId={decodedThreadID}
              onSent={() =>
                void queryClient.invalidateQueries({
                  queryKey: ["thread", decodedThreadID],
                })
              }
            />
          )}
        </>
      )}
    </div>
  );
}

function acceptedEmailSetUpdates(body: EmailSetOut | undefined, ids: string[]) {
  const updated = new Set(body?.updated ?? []);
  return ids.filter((id) => updated.has(id));
}

function markCachedThreadRowsSeen(
  queryClient: QueryClient,
  seenIds: string[],
): void {
  if (seenIds.length === 0) return;
  const seen = new Set(seenIds);
  queryClient.setQueriesData<InfiniteData<ThreadListPageData>>(
    { queryKey: ["threadList"] },
    (old) => {
      if (!old?.pages) return old;
      return {
        ...old,
        pages: old.pages.map((page) => ({
          ...page,
          rows: page.rows.map((row) =>
            seen.has(row.email_id) && !row.flags.includes("\\Seen")
              ? { ...row, flags: [...row.flags, "\\Seen"] }
              : row,
          ),
        })),
      };
    },
  );
}
