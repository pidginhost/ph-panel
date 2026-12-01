// A "Move to folder" dropdown shared by the bulk action bar and the
// thread toolbar. Lists every folder except the one being viewed and
// closes on selection, outside click, or Escape.

import { useEffect, useRef, useState } from "react";
import { FolderIcon } from "@/components/icons";
import type { MailboxSummary } from "./useInboxQuery";

export function folderLabel(f: MailboxSummary): string {
  switch (f.role) {
    case "inbox":
      return "Inbox";
    case "sent":
      return "Sent";
    case "drafts":
      return "Drafts";
    case "trash":
      return "Trash";
    case "archive":
      return "Archive";
    case "junk":
      return "Junk";
    default:
      return f.name;
  }
}

export interface MoveMenuProps {
  folders: MailboxSummary[];
  currentMailboxId: string;
  busy: boolean;
  onMove: (targetMailboxId: string) => void;
  buttonClassName: string;
}

export function MoveMenu({
  folders,
  currentMailboxId,
  busy,
  onMove,
  buttonClassName,
}: MoveMenuProps) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    function onPointer(e: PointerEvent) {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const targets = folders.filter((f) => f.id !== currentMailboxId);

  return (
    <div ref={ref} className="relative">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        disabled={busy || targets.length === 0}
        aria-label="Move to folder"
        aria-haspopup="menu"
        aria-expanded={open}
        title="Move to folder"
        className={buttonClassName}
      >
        <FolderIcon className="size-4" />
        <span className="hidden sm:inline">Move</span>
      </button>
      {open && (
        <div
          role="menu"
          className="absolute left-0 top-full z-10 mt-1 max-h-72 w-48 overflow-y-auto rounded-lg border border-border bg-popover py-1 shadow-lg"
        >
          {targets.map((f) => (
            <button
              key={f.id}
              type="button"
              role="menuitem"
              onClick={() => {
                setOpen(false);
                onMove(f.id);
              }}
              className="block w-full px-3 py-1.5 text-left text-sm text-foreground transition hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
            >
              {folderLabel(f)}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
