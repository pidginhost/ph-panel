// Thread list pane (message-list column, region 3).
//
// Reads the route-safe `:mailbox` param (when present) and syncs it into
// the inbox store so a deep link to `/inbox/<id>` selects the right folder.
// Folder mode fetches paginated thread rows via `useThreadList`; search
// mode fetches rows from `useSearchResults`. A "Load more" button appears
// at the bottom while `hasNextPage` is true.
//
// Phase 1 design pass: the column owns a header bar with a select-all
// checkbox, the mail search box (moved here from the folder sidebar), and
// a filter funnel button. A floating Compose button sits bottom-right and
// replaces the old sidebar Compose button. The currently open thread
// (`:threadId` in the URL) is highlighted so the 3-pane layout shows which
// row the reading pane is displaying.
//
// Keyboard shortcuts registered while this view is mounted:
//   c -> navigate to /compose
//   / -> focus the search input
//
// React Router ships `useNavigate`, `useParams`, `useLocation`, and
// `Link` from the `react-router` package.

import { useEffect, useState, type FormEvent } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router";
import clsx from "clsx";
import { keyboard } from "@/lib/keyboard";
import {
  inboxThreadURL,
  mailboxIDFromRouteParam,
  threadIDFromRouteParam,
} from "@/lib/mailboxRoutes";
import { useSearch, useSearchResults } from "@/features/search/useSearch";
import { ComposeIcon, FilterIcon, SearchIcon } from "@/components/icons";
import { useFolderList, useThreadList, type ThreadRowData } from "./useInboxQuery";
import { useInbox } from "./inboxStore";
import { useMailActions } from "./mailActions";
import { SelectionActions } from "./SelectionActions";
import { ThreadRow } from "./ThreadRow";

interface ThreadListProps {
  mode?: "folder" | "search";
}

interface ThreadListPaneProps {
  rows: ThreadRowData[];
  selected: string[];
  currentMailboxId: string;
  activeThreadId: string;
  isLoading: boolean;
  isError: boolean;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  onLoadMore: () => void;
  onToggle: (emailId: string) => void;
  onOpen: (row: ThreadRowData) => void;
}

export function ThreadList({ mode = "folder" }: ThreadListProps) {
  if (mode === "search") {
    return <SearchThreadList />;
  }
  return <FolderThreadList />;
}

function FolderThreadList() {
  const { mailbox, threadId } = useParams();
  const routeMailbox = mailboxIDFromRouteParam(mailbox);
  const setMailbox = useInbox((s) => s.setMailbox);
  const mailboxId = useInbox((s) => s.currentMailboxId);
  const { data: folders } = useFolderList();

  // Resolve the active mailbox id. Real ids are "mbox-<digest>" (see the
  // backend), so the store's "mbox-inbox" seed never matches a real folder
  // and would leave the sidebar unhighlighted and the list querying a
  // non-existent mailbox. A route :mailbox always wins; otherwise, once
  // folders load, snap to the inbox-role folder (or the first one) whenever
  // the current id is not a real folder id.
  useEffect(() => {
    if (routeMailbox) {
      if (routeMailbox !== mailboxId) setMailbox(routeMailbox);
      return;
    }
    if (!folders || folders.length === 0) return;
    if (folders.some((f) => f.id === mailboxId)) return;
    const inbox = folders.find((f) => f.role === "inbox") ?? folders[0];
    if (inbox) setMailbox(inbox.id);
  }, [routeMailbox, folders, mailboxId, setMailbox]);

  const activeThreadId = threadIDFromRouteParam(threadId) ?? "";
  const selected = useInbox((s) => s.selectedEmailIds);
  const toggle = useInbox((s) => s.toggleSelection);
  const nav = useListShortcuts();

  const { data, fetchNextPage, hasNextPage, isLoading, isError, isFetchingNextPage } =
    useThreadList({ mailboxId });

  const rows = data?.pages.flatMap((p) => p.rows) ?? [];
  return (
    <ThreadListPane
      rows={rows}
      selected={selected}
      currentMailboxId={mailboxId}
      activeThreadId={activeThreadId}
      isLoading={isLoading}
      isError={isError}
      hasNextPage={Boolean(hasNextPage)}
      isFetchingNextPage={isFetchingNextPage}
      onLoadMore={() => {
        void fetchNextPage();
      }}
      onToggle={toggle}
      onOpen={(row) => nav(inboxThreadURL(mailboxId, row.thread_id))}
    />
  );
}

function SearchThreadList() {
  const mailboxId = useSearch((s) => s.mailboxId);
  const selected = useInbox((s) => s.selectedEmailIds);
  const toggle = useInbox((s) => s.toggleSelection);
  const nav = useListShortcuts();
  const { data, fetchNextPage, hasNextPage, isLoading, isError, isFetchingNextPage } =
    useSearchResults();

  const rows = data?.pages.flatMap((p) => p.rows) ?? [];
  return (
    <ThreadListPane
      rows={rows}
      selected={selected}
      currentMailboxId={mailboxId}
      activeThreadId=""
      isLoading={isLoading}
      isError={isError}
      hasNextPage={Boolean(hasNextPage)}
      isFetchingNextPage={isFetchingNextPage}
      onLoadMore={() => {
        void fetchNextPage();
      }}
      onToggle={toggle}
      onOpen={(row) => nav(inboxThreadURL(mailboxId, row.thread_id))}
    />
  );
}

function useListShortcuts() {
  const nav = useNavigate();
  useEffect(() => {
    const offs: Array<() => void> = [];
    offs.push(
      keyboard.register({
        combo: "c",
        scope: "inbox",
        handler: () => nav("/compose"),
        description: "Compose",
      }),
    );
    offs.push(
      keyboard.register({
        combo: "/",
        scope: "inbox",
        handler: () =>
          (
            document.getElementById("search-input") as HTMLElement | null
          )?.focus(),
        description: "Search",
      }),
    );
    return () => {
      for (const off of offs) off();
    };
  }, [nav]);
  return nav;
}

// ListHeader carries the mail search box and the filter funnel. The search
// box owns the same submit behaviour the folder sidebar used to: it writes
// the live search text into the store and navigates to /search?q=... so the
// search loader picks the query up. The funnel opens the same search/filter
// surface without requiring text. Bulk selection no longer lives here; it
// surfaces in SelectionActions only once at least one row is ticked.
function ListHeader() {
  const nav = useNavigate();
  const location = useLocation();
  const searchText = useSearch((s) => s.text);
  const setSearchText = useSearch((s) => s.setText);
  const [query, setQuery] = useState(searchText);

  useEffect(() => {
    setQuery(searchText);
  }, [searchText]);

  function onSearch(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const text = query.trim();
    const target = text ? `/search?q=${encodeURIComponent(text)}` : "/search";
    setSearchText(text);
    if (`${location.pathname}${location.search}` === target) return;
    nav(target, { replace: location.pathname.startsWith("/search") });
  }

  function openFilters() {
    const text = query.trim();
    const target = text ? `/search?q=${encodeURIComponent(text)}` : "/search";
    setSearchText(text);
    if (`${location.pathname}${location.search}` === target) return;
    nav(target, { replace: location.pathname.startsWith("/search") });
  }

  return (
    <div className="flex items-center gap-2 border-b border-border bg-card px-3 py-2.5">
      <form onSubmit={onSearch} className="min-w-0 flex-1">
        <label className="relative block">
          <span className="sr-only">Search mail</span>
          <SearchIcon className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <input
            id="search-input"
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search mail"
            className="w-full rounded-lg border border-input bg-background py-2 pl-9 pr-3 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
          />
        </label>
      </form>
      <button
        type="button"
        title="Open filters"
        aria-label="Open filters"
        onClick={openFilters}
        className="flex size-9 shrink-0 items-center justify-center rounded-lg border border-border text-muted-foreground transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <FilterIcon className="size-4" />
      </button>
    </div>
  );
}

function ThreadListPane({
  rows,
  selected,
  currentMailboxId,
  activeThreadId,
  isLoading,
  isError,
  hasNextPage,
  isFetchingNextPage,
  onLoadMore,
  onToggle,
  onOpen,
}: ThreadListPaneProps) {
  const clearSelection = useInbox((s) => s.clearSelection);
  const removeSelection = useInbox((s) => s.removeSelection);
  const { data: folders } = useFolderList();
  const { deleteEmails, moveEmails, isPending } = useMailActions();
  const allSelected =
    rows.length > 0 && rows.every((r) => selected.includes(r.email_id));
  const selectedCount = selected.length;

  // Select-all toggles every currently loaded row; clearing reuses the
  // same loaded-row set so selections outside this result set survive.
  function onToggleAll(checked: boolean) {
    for (const row of rows) {
      const rowSelected = selected.includes(row.email_id);
      if ((checked && !rowSelected) || (!checked && rowSelected)) {
        onToggle(row.email_id);
      }
    }
  }

  // Delete / move act on the selection, then remove only the ids the
  // server accepted. Failures are logged but never throw into render;
  // rejected ids stay selected and visible.
  function runAction(action: Promise<string[]>) {
    void action
      .then((accepted) => {
        if (accepted.length > 0) removeSelection(accepted);
      })
      .catch((err) => console.warn("mail action failed", err));
  }

  return (
    <div className="relative flex h-full min-h-0 flex-col bg-background">
      <ListHeader />
      {selectedCount > 0 && (
        <SelectionActions
          selectedCount={selectedCount}
          allSelected={allSelected}
          onToggleAll={onToggleAll}
          onClear={clearSelection}
          folders={folders ?? []}
          currentMailboxId={currentMailboxId}
          busy={isPending}
          onDelete={() => runAction(deleteEmails(selected))}
          onArchive={() => {
            const archive = (folders ?? []).find((f) => f.role === "archive");
            if (archive) runAction(moveEmails(selected, archive.id));
          }}
          onMove={(target) => runAction(moveEmails(selected, target))}
        />
      )}
      <section
        aria-label="Message list"
        className="flex min-h-0 flex-1 flex-col overflow-y-auto pb-20"
      >
        {isLoading ? (
          <p className="p-4 text-sm text-muted-foreground">Loading messages…</p>
        ) : isError ? (
          <div
            role="alert"
            className="flex flex-1 flex-col items-center justify-center gap-2 px-6 text-center"
          >
            <p className="text-sm font-medium text-foreground">
              Couldn’t load messages
            </p>
            <p className="text-xs text-muted-foreground">
              Check your connection and try again.
            </p>
          </div>
        ) : rows.length === 0 ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-2 px-6 text-center">
            <span aria-hidden="true" className="text-4xl opacity-40">
              ✉
            </span>
            <p className="text-sm font-medium text-foreground">No messages</p>
            <p className="text-xs text-muted-foreground">
              This folder is empty.
            </p>
          </div>
        ) : (
          <>
            <ul>
              {rows.map((row) => (
                <ThreadRow
                  key={row.email_id}
                  data={row}
                  selected={selected.includes(row.email_id)}
                  active={
                    activeThreadId !== "" && row.thread_id === activeThreadId
                  }
                  onToggle={() => onToggle(row.email_id)}
                  onOpen={() => onOpen(row)}
                />
              ))}
            </ul>
            {hasNextPage && (
              <button
                type="button"
                onClick={onLoadMore}
                disabled={isFetchingNextPage}
                className="w-full py-3 text-sm font-medium text-primary transition hover:bg-muted disabled:opacity-50"
              >
                {isFetchingNextPage ? "Loading…" : "Load more"}
              </button>
            )}
          </>
        )}
      </section>

      <Link
        to="/compose"
        title="Compose"
        aria-label="Compose"
        className={clsx(
          "absolute bottom-5 right-5 flex size-12 items-center justify-center rounded-full bg-primary text-primary-foreground shadow-lg transition",
          "hover:bg-primary/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background",
        )}
      >
        <ComposeIcon className="size-5" />
      </Link>
    </div>
  );
}
