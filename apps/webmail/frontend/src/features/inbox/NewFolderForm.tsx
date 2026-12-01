// New-folder form shown under the sidebar "Folders" heading.
//
// A name field plus an optional parent picker (any manageable folder).
// The parent defaults to the value the caller seeds (empty for a
// top-level folder, or a folder slug when launched from a row's
// "New subfolder" action). Submit calls onCreate(name, parentId); a
// rejected create surfaces its message inline and keeps the form open.

import { useEffect, useState, type FormEvent } from "react";
import type { MailboxSummary } from "./useInboxQuery";

export interface NewFolderFormProps {
  folders: MailboxSummary[];
  initialParentId?: string;
  busy: boolean;
  onCreate: (name: string, parentId: string) => Promise<void>;
  onCancel: () => void;
}

export function NewFolderForm({
  folders,
  initialParentId = "",
  busy,
  onCreate,
  onCancel,
}: NewFolderFormProps) {
  const [name, setName] = useState("");
  const [parentId, setParentId] = useState(initialParentId);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setParentId(initialParentId);
  }, [initialParentId]);

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const trimmed = name.trim();
    if (trimmed === "") {
      setError("Enter a folder name.");
      return;
    }
    try {
      await onCreate(trimmed, parentId);
      setName("");
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not create folder.");
    }
  }

  return (
    <form
      onSubmit={submit}
      className="mx-2 mb-2 rounded-lg border border-border bg-background p-2"
    >
      <label className="block">
        <span className="sr-only">Folder name</span>
        <input
          autoFocus
          type="text"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="Folder name"
          aria-label="Folder name"
          className="w-full rounded-md border border-input bg-background px-2 py-1 text-sm outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
      </label>
      <label className="mt-2 block">
        <span className="sr-only">Parent folder</span>
        <select
          value={parentId}
          onChange={(e) => setParentId(e.target.value)}
          aria-label="Parent folder"
          className="w-full rounded-md border border-input bg-background px-2 py-1 text-sm outline-none focus:border-ring focus:ring-2 focus:ring-ring/30"
        >
          <option value="">No parent (top level)</option>
          {folders.map((f) => (
            <option key={f.id} value={f.id}>
              {f.name}
            </option>
          ))}
        </select>
      </label>
      {error && (
        <p role="alert" className="mt-1 text-xs text-destructive">
          {error}
        </p>
      )}
      <div className="mt-2 flex justify-end gap-1.5">
        <button
          type="button"
          onClick={onCancel}
          className="rounded-md px-2 py-1 text-xs text-muted-foreground transition hover:bg-muted"
        >
          Cancel
        </button>
        <button
          type="submit"
          disabled={busy}
          className="rounded-md bg-primary px-2 py-1 text-xs font-medium text-primary-foreground transition hover:bg-primary/90 disabled:opacity-50"
        >
          Create
        </button>
      </div>
    </form>
  );
}
