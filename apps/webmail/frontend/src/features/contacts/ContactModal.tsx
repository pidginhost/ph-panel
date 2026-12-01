// Create / edit modal for a single contact. Mirrors the calendar event
// modal's a11y (Escape closes, backdrop click closes, focus is trapped
// and restored).

import { useLayoutEffect, useRef, useState } from "react";

import {
  useContactMutations,
  type ContactDraft,
  type ContactWire,
} from "./useContacts";

interface Props {
  // Absent => new-contact flow.
  contact?: ContactWire;
  onClose: () => void;
  onSaved: () => void;
}

const fieldClass =
  "mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-sm text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30";

const FOCUSABLE_SELECTOR =
  'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

function draftFrom(contact: ContactWire | undefined): ContactDraft {
  return {
    full_name: contact?.full_name ?? "",
    emails: contact?.emails?.length ? [...contact.emails] : [""],
    phones: contact?.phones?.length ? [...contact.phones] : [""],
    organization: contact?.organization ?? "",
  };
}

export function ContactModal({ contact, onClose, onSaved }: Props) {
  const { create, update, remove } = useContactMutations();
  const [draft, setDraft] = useState<ContactDraft>(() => draftFrom(contact));
  const [error, setError] = useState<string | null>(null);
  const dialogRef = useRef<HTMLDivElement>(null);
  const nameRef = useRef<HTMLInputElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useLayoutEffect(() => {
    const active = document.activeElement;
    const previouslyFocused =
      active instanceof HTMLElement ? active : null;
    nameRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onCloseRef.current();
        return;
      }
      if (e.key !== "Tab") return;
      const node = dialogRef.current;
      if (!node) return;
      const focusables = node.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR);
      if (focusables.length === 0) return;
      const first = focusables[0]!;
      const last = focusables[focusables.length - 1]!;
      if (!node.contains(document.activeElement)) {
        e.preventDefault();
        first.focus();
        return;
      }
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", onKey, true);
    return () => {
      document.removeEventListener("keydown", onKey, true);
      if (previouslyFocused && document.contains(previouslyFocused)) {
        previouslyFocused.focus();
      }
    };
  }, []);

  const busy = create.isPending || update.isPending || remove.isPending;

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!draft.full_name.trim() && draft.emails.every((x) => !x.trim())) {
      setError("Add a name or at least one email.");
      return;
    }
    setError(null);
    try {
      if (contact) {
        await update.mutateAsync({ id: contact.id, etag: contact.etag, draft });
      } else {
        await create.mutateAsync(draft);
      }
      onSaved();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not save contact");
    }
  }

  async function destroy() {
    if (!contact) return;
    if (!window.confirm(`Delete ${contact.full_name || "this contact"}?`)) return;
    setError(null);
    try {
      await remove.mutateAsync(contact.id);
      onSaved();
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not delete contact");
    }
  }

  return (
    <div
      ref={dialogRef}
      role="dialog"
      aria-modal="true"
      aria-label={contact ? "Edit contact" : "New contact"}
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-center justify-center bg-foreground/40 p-4"
    >
      <form
        onSubmit={save}
        className="max-h-[90vh] w-full max-w-md space-y-3 overflow-y-auto rounded-xl border border-border bg-card p-4 text-card-foreground shadow-xl"
      >
        <h2 className="text-base font-semibold">
          {contact ? "Edit contact" : "New contact"}
        </h2>

        <label className="block">
          <span className="text-sm">Name</span>
          <input
            ref={nameRef}
            value={draft.full_name}
            onChange={(e) => setDraft({ ...draft, full_name: e.target.value })}
            className={fieldClass}
          />
        </label>

        <ListField
          label="Email"
          type="email"
          values={draft.emails}
          onChange={(emails) => setDraft({ ...draft, emails })}
        />
        <ListField
          label="Phone"
          type="tel"
          values={draft.phones}
          onChange={(phones) => setDraft({ ...draft, phones })}
        />

        <label className="block">
          <span className="text-sm">Organization</span>
          <input
            value={draft.organization}
            onChange={(e) =>
              setDraft({ ...draft, organization: e.target.value })
            }
            className={fieldClass}
          />
        </label>

        {error && (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        )}

        <div className="flex justify-between pt-2">
          {contact ? (
            <button
              type="button"
              onClick={destroy}
              disabled={busy}
              className="rounded-md border border-border px-3 py-1 text-sm text-destructive transition hover:bg-muted disabled:opacity-50"
            >
              Delete
            </button>
          ) : (
            <span />
          )}
          <div className="flex gap-2">
            <button
              type="button"
              onClick={onClose}
              disabled={busy}
              className="rounded-md border border-border px-3 py-1 text-sm disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={busy}
              className="rounded-md bg-primary px-3 py-1 text-sm text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
            >
              {busy ? "Saving…" : "Save"}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
}

function ListField({
  label,
  type,
  values,
  onChange,
}: {
  label: string;
  type: "email" | "tel";
  values: string[];
  onChange: (next: string[]) => void;
}) {
  const rows = values.length > 0 ? values : [""];
  const setAt = (i: number, v: string) => {
    const next = [...rows];
    next[i] = v;
    onChange(next);
  };
  const removeAt = (i: number) => {
    const next = rows.filter((_, idx) => idx !== i);
    onChange(next.length > 0 ? next : [""]);
  };
  return (
    <div className="block">
      <span className="text-sm">{label}</span>
      <div className="mt-1 space-y-1">
        {rows.map((v, i) => (
          <div key={i} className="flex items-center gap-1">
            <input
              type={type}
              value={v}
              aria-label={`${label} ${i + 1}`}
              onChange={(e) => setAt(i, e.target.value)}
              className="block w-full rounded-md border border-input bg-background px-2 py-1 text-sm text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
            />
            <button
              type="button"
              onClick={() => removeAt(i)}
              aria-label={`Remove ${label.toLowerCase()} ${i + 1}`}
              className="shrink-0 rounded-md border border-border px-2 py-1 text-xs text-muted-foreground transition hover:bg-muted"
            >
              ✕
            </button>
          </div>
        ))}
        <button
          type="button"
          onClick={() => onChange([...rows, ""])}
          className="text-xs font-medium text-primary hover:underline"
        >
          + Add {label.toLowerCase()}
        </button>
      </div>
    </div>
  );
}
