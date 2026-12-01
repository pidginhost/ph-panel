// Per-folder management menu (the sidebar kebab).
//
// Rendered on manageable (non special-use) folder rows. The kebab opens
// a small menu with New subfolder / Rename / Delete; Rename swaps in an
// inline text field and Delete swaps in a confirm prompt (folder delete
// removes the folder and the messages it holds, so it always confirms).
// The async callbacks come from useMailboxMutations; a rejected call
// surfaces its message inline and keeps the editor open.

import { useEffect, useRef, useState } from "react";

type Mode = "closed" | "menu" | "rename" | "confirmDelete";

export interface FolderManageMenuProps {
  folderLabel: string;
  busy: boolean;
  onRename: (name: string) => Promise<void>;
  onDelete: () => Promise<void>;
  onNewSubfolder: () => void;
}

export function FolderManageMenu({
  folderLabel,
  busy,
  onRename,
  onDelete,
  onNewSubfolder,
}: FolderManageMenuProps) {
  const [mode, setMode] = useState<Mode>("closed");
  const [name, setName] = useState(folderLabel);
  const [error, setError] = useState<string | null>(null);
  const wrapRef = useRef<HTMLDivElement>(null);

  function reset() {
    setMode("closed");
    setError(null);
  }

  useEffect(() => {
    if (mode === "closed") return;
    function onPointer(e: PointerEvent) {
      if (!wrapRef.current?.contains(e.target as Node)) reset();
    }
    function onKey(e: KeyboardEvent) {
      if (e.key === "Escape") reset();
    }
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [mode]);

  async function submitRename() {
    const trimmed = name.trim();
    if (trimmed === "" || trimmed === folderLabel) {
      reset();
      return;
    }
    try {
      await onRename(trimmed);
      reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Rename failed.");
    }
  }

  async function confirmDelete() {
    try {
      await onDelete();
      reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Delete failed.");
    }
  }

  return (
    <div ref={wrapRef} className="relative">
      <button
        type="button"
        onClick={() => {
          setName(folderLabel);
          setMode((m) => (m === "closed" ? "menu" : "closed"));
          setError(null);
        }}
        aria-label={`Manage ${folderLabel}`}
        aria-haspopup="menu"
        aria-expanded={mode !== "closed"}
        title={`Manage ${folderLabel}`}
        className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground opacity-0 transition hover:bg-muted hover:text-foreground focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring group-hover:opacity-100"
      >
        <span aria-hidden="true" className="text-base leading-none">
          &#8943;
        </span>
      </button>

      {mode === "menu" && (
        <div
          role="menu"
          className="absolute right-0 top-full z-20 mt-1 w-40 rounded-lg border border-border bg-popover py-1 shadow-lg"
        >
          <button
            type="button"
            role="menuitem"
            onClick={() => {
              reset();
              onNewSubfolder();
            }}
            className="block w-full px-3 py-1.5 text-left text-sm text-foreground transition hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
          >
            New subfolder
          </button>
          <button
            type="button"
            role="menuitem"
            onClick={() => {
              setName(folderLabel);
              setMode("rename");
            }}
            className="block w-full px-3 py-1.5 text-left text-sm text-foreground transition hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
          >
            Rename
          </button>
          <button
            type="button"
            role="menuitem"
            onClick={() => setMode("confirmDelete")}
            className="block w-full px-3 py-1.5 text-left text-sm text-destructive transition hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
          >
            Delete
          </button>
        </div>
      )}

      {mode === "rename" && (
        <div className="absolute right-0 top-full z-20 mt-1 w-56 rounded-lg border border-border bg-popover p-2 shadow-lg">
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void submitRename();
            }}
          >
            <label className="block">
              <span className="sr-only">New folder name</span>
              <input
                autoFocus
                type="text"
                value={name}
                onChange={(e) => setName(e.target.value)}
                aria-label="New folder name"
                className="w-full rounded-md border border-input bg-background px-2 py-1 text-sm outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
              />
            </label>
            {error && (
              <p role="alert" className="mt-1 text-xs text-destructive">
                {error}
              </p>
            )}
            <div className="mt-2 flex justify-end gap-1.5">
              <button
                type="button"
                onClick={reset}
                className="rounded-md px-2 py-1 text-xs text-muted-foreground transition hover:bg-muted"
              >
                Cancel
              </button>
              <button
                type="submit"
                disabled={busy}
                className="rounded-md bg-primary px-2 py-1 text-xs font-medium text-primary-foreground transition hover:bg-primary/90 disabled:opacity-50"
              >
                Save
              </button>
            </div>
          </form>
        </div>
      )}

      {mode === "confirmDelete" && (
        <div className="absolute right-0 top-full z-20 mt-1 w-56 rounded-lg border border-border bg-popover p-2 text-sm shadow-lg">
          <p className="text-foreground">
            Delete <span className="font-medium">{folderLabel}</span> and all
            its messages?
          </p>
          {error && (
            <p role="alert" className="mt-1 text-xs text-destructive">
              {error}
            </p>
          )}
          <div className="mt-2 flex justify-end gap-1.5">
            <button
              type="button"
              onClick={reset}
              className="rounded-md px-2 py-1 text-xs text-muted-foreground transition hover:bg-muted"
            >
              Cancel
            </button>
            <button
              type="button"
              onClick={() => void confirmDelete()}
              disabled={busy}
              className="rounded-md bg-destructive px-2 py-1 text-xs font-medium text-destructive-foreground transition hover:bg-destructive/90 disabled:opacity-50"
            >
              Delete
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
