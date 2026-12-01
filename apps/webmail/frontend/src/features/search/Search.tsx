// Search surface.
//
// Lives inside the AppChrome shell, so it fills the remaining viewport
// with `h-full` (never `h-screen`, which would push content past the rail).
// Layout mirrors the inbox: the folder Sidebar on the left, then a results
// column whose header carries the FilterChips + DateRange controls and
// whose body is a ThreadList rendering useSearchResults output. Saved
// searches sit beside the results. /search opens the blank surface;
// /search/:savedId arrives with useSearch already hydrated by the loader.

import { useNavigate } from "react-router";
import { useTranslation } from "react-i18next";

import { Sidebar } from "@/features/inbox/Sidebar";
import { ThreadList } from "@/features/inbox/ThreadList";
import { CloseIcon } from "@/components/icons";

import { DateRange } from "./DateRange";
import { FilterChips } from "./FilterChips";
import { SavedSearches } from "./SavedSearches";
import { useSearch } from "./useSearch";

export default function Search() {
  const { t } = useTranslation();
  const nav = useNavigate();
  const mailboxId = useSearch((s) => s.mailboxId);
  const setMailbox = useSearch((s) => s.setMailbox);
  const clear = useSearch((s) => s.clear);

  function closeSearch() {
    clear();
    nav("/inbox");
  }

  return (
    <div className="flex h-full min-h-0 overflow-hidden bg-background text-foreground">
      <Sidebar currentMailboxId={mailboxId} onMailboxSelect={setMailbox} />
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border bg-card px-4 py-2.5">
          <h1 className="text-sm font-semibold text-foreground">
            {t("search.title")}
          </h1>
          <button
            type="button"
            onClick={closeSearch}
            aria-label={t("search.close")}
            title={t("search.backToInbox")}
            className="flex items-center gap-1.5 rounded-lg border border-border px-2.5 py-1.5 text-xs font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <CloseIcon className="size-4" />
            <span>{t("search.backToInbox")}</span>
          </button>
        </div>
        <div className="shrink-0 bg-card">
          <FilterChips />
          <DateRange />
        </div>
        <div className="flex min-h-0 flex-1">
          <div className="flex min-h-0 min-w-0 w-[24rem] shrink-0 flex-col border-r border-border">
            <ThreadList mode="search" />
          </div>
          <div className="min-h-0 min-w-0 flex-1 overflow-y-auto">
            <SavedSearches />
          </div>
        </div>
      </div>
    </div>
  );
}
