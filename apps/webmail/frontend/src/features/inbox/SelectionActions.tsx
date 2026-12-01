// Bulk action bar shown above the message list once rows are ticked.
//
// Presentational only: it renders the select-all checkbox, the count,
// Archive / Delete / Move-to controls, and Clear. The owning list wires
// these callbacks to `useMailActions`. Move-to opens a small folder
// menu listing every folder except the one being viewed.

import { ArchiveIcon, TrashIcon } from "@/components/icons";
import { MoveMenu } from "./MoveMenu";
import type { MailboxSummary } from "./useInboxQuery";

export interface SelectionActionsProps {
  selectedCount: number;
  allSelected: boolean;
  onToggleAll: (checked: boolean) => void;
  onClear: () => void;
  folders: MailboxSummary[];
  currentMailboxId: string;
  busy: boolean;
  onDelete: () => void;
  onArchive: () => void;
  onMove: (targetMailboxId: string) => void;
}

export function SelectionActions({
  selectedCount,
  allSelected,
  onToggleAll,
  onClear,
  folders,
  currentMailboxId,
  busy,
  onDelete,
  onArchive,
  onMove,
}: SelectionActionsProps) {
  const archiveFolder = folders.find((f) => f.role === "archive");

  const iconButton =
    "flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50";

  return (
    <div className="flex items-center gap-2 border-b border-border bg-muted/40 px-3 py-2 text-sm">
      <input
        type="checkbox"
        aria-label="Select all conversations"
        checked={allSelected}
        onChange={(e) => onToggleAll(e.target.checked)}
        className="size-4 shrink-0 cursor-pointer rounded border-input accent-[hsl(var(--primary))] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      />
      <span className="font-medium text-foreground">
        {selectedCount} selected
      </span>

      <div className="ml-2 inline-flex items-center gap-0.5">
        {archiveFolder && archiveFolder.id !== currentMailboxId && (
          <button
            type="button"
            onClick={onArchive}
            disabled={busy}
            aria-label="Archive"
            title="Archive"
            className={iconButton}
          >
            <ArchiveIcon className="size-4" />
            <span className="hidden sm:inline">Archive</span>
          </button>
        )}
        <button
          type="button"
          onClick={onDelete}
          disabled={busy}
          aria-label="Delete"
          title="Delete"
          className={iconButton}
        >
          <TrashIcon className="size-4" />
          <span className="hidden sm:inline">Delete</span>
        </button>
        <MoveMenu
          folders={folders}
          currentMailboxId={currentMailboxId}
          busy={busy}
          onMove={onMove}
          buttonClassName={iconButton}
        />
      </div>

      <button
        type="button"
        onClick={onClear}
        className="ml-auto rounded-md px-2 py-1 text-xs font-medium text-muted-foreground transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        Clear
      </button>
    </div>
  );
}
