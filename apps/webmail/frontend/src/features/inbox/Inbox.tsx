// Inbox screen — the 3-region mail layout.
//
// Region 2 is the folder column (Sidebar). Region 3 is the message list
// (ThreadList) at a stable width. Region 4 is the reading pane, which is
// ALWAYS present: it shows a centered empty state when no thread is open,
// the ThreadView when the route carries `:threadId`, and the full composer
// when the route is under `/compose`. (The icon-only rail — region 1 —
// lives in AppChrome around the <Outlet/>.) The route table mounts this
// component for all inbox AND compose routes; keeping the composer in
// region 4 means the folder column and message list stay visible while
// writing, instead of the composer taking over the whole window.
// ThreadList reads `:mailbox` and keeps the store aligned so deep links
// land on the right folder.
//
// Inbox is also where the foreground live-state stream is mounted, so a
// delivery invalidates the open folder's thread list without a reload.

import { lazy, Suspense } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { inboxMailboxURL, threadIDFromRouteParam } from "@/lib/mailboxRoutes";
import ThreadView from "@/features/message/ThreadView";
import { EmptyReadingPane } from "./EmptyReadingPane";
import { Sidebar } from "./Sidebar";
import { ThreadList } from "./ThreadList";
import { SENT_COPY_NOTICE } from "@/features/compose/sentCopy";
import { useInbox } from "./inboxStore";
import { useFolderList } from "./useInboxQuery";
import { useLiveMailboxState } from "./useLiveMailboxState";

// Compose is heavy (rich-text editor + crypto libs), so it stays a
// separate chunk loaded only when the reading pane needs it.
const Compose = lazy(() => import("@/features/compose/Compose"));

export default function Inbox() {
  const { threadId } = useParams();
  const nav = useNavigate();
  const { pathname, state } = useLocation();
  const setMailbox = useInbox((s) => s.setMailbox);
  const mailboxId = useInbox((s) => s.currentMailboxId);
  const { data: folders } = useFolderList();
  const composing = pathname.startsWith("/compose");

  // The store starts with a route seed that is not a server mailbox id.
  // Wait for Mailbox/get to confirm the resolved id before asking the
  // server to mint a stream token for it.
  const liveMailboxId = folders?.some((folder) => folder.id === mailboxId)
    ? mailboxId
    : "";
  useLiveMailboxState(liveMailboxId);
  const hasOpenThread = threadIDFromRouteParam(threadId) !== undefined;

  return (
    <div className="flex h-full min-h-0 overflow-hidden bg-background text-foreground">
      <Sidebar
        onMailboxSelect={(mailboxID) => {
          setMailbox(mailboxID);
          if (!composing) {
            nav(inboxMailboxURL(mailboxID));
          }
        }}
      />
      <div className="flex min-h-0 min-w-0 w-[24rem] shrink-0 flex-col border-r border-border">
        <ThreadList />
      </div>
      <section
        aria-label={composing ? "Compose" : "Reading pane"}
        className="flex min-w-0 flex-1 flex-col overflow-hidden"
      >
        {state?.sentCopyMissing === true && (
          <p
            role="status"
            className="shrink-0 border-b border-border bg-muted px-4 py-2 text-sm text-foreground"
          >
            {SENT_COPY_NOTICE}
          </p>
        )}
        <div className="min-h-0 flex-1">
        {composing ? (
          <Suspense fallback={<div className="p-6">Loading…</div>}>
            <Compose />
          </Suspense>
        ) : hasOpenThread ? (
          <ThreadView />
        ) : (
          <EmptyReadingPane />
        )}
        </div>
      </section>
    </div>
  );
}
