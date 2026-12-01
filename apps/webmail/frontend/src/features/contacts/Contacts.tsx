// Contacts screen: a master-detail address book. The left column is a
// searchable list; selecting an entry shows its full card in the detail
// pane on the right (all emails and phones, organization), with Edit /
// Delete actions. Create and edit go through the ContactModal. Lives
// inside the AppChrome shell.

import { useEffect, useMemo, useState, type ReactNode } from "react";

import { ContactModal } from "./ContactModal";
import {
  contactSortKey,
  useContacts,
  useContactMutations,
  type ContactWire,
} from "./useContacts";

type ModalState = { open: false } | { open: true; contact?: ContactWire };

export default function Contacts() {
  const { data: contacts = [], isLoading, isError } = useContacts();
  const { remove } = useContactMutations();
  const [query, setQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [modal, setModal] = useState<ModalState>({ open: false });

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return contacts;
    return contacts.filter((c) => {
      const hay = [
        c.full_name,
        c.organization ?? "",
        ...(c.emails ?? []),
        ...(c.phones ?? []),
      ]
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }, [contacts, query]);

  // Resolve the selected entry against the full list so the detail pane
  // survives a search that hides the row, and clears itself when the
  // contact is deleted elsewhere.
  const selected = useMemo(
    () => contacts.find((c) => c.id === selectedId) ?? null,
    [contacts, selectedId],
  );
  useEffect(() => {
    if (selectedId && !selected) {
      setSelectedId(null);
      setDeleteError(null);
    }
  }, [selectedId, selected]);

  function selectContact(id: string) {
    setSelectedId(id);
    setDeleteError(null);
  }

  function deleteSelected(contact: ContactWire) {
    if (!window.confirm(`Delete ${contact.full_name || "this contact"}?`)) {
      return;
    }
    setDeleteError(null);
    void remove
      .mutateAsync(contact.id)
      .then(() => {
        setSelectedId(null);
      })
      .catch((err: unknown) => {
        setDeleteError(
          err instanceof Error ? err.message : "Could not delete contact",
        );
      });
  }

  return (
    <div className="flex h-full min-h-0 flex-col overflow-hidden bg-background text-foreground md:flex-row">
      <div className="flex h-72 min-h-0 w-full shrink-0 flex-col border-b border-border md:h-auto md:w-80 md:border-b-0 md:border-r">
        <header className="flex shrink-0 items-center gap-2 border-b border-border bg-card px-4 py-2.5">
          <h1 className="text-base font-semibold">Contacts</h1>
          <button
            type="button"
            onClick={() => setModal({ open: true })}
            className="ml-auto shrink-0 rounded-lg bg-primary px-3 py-1.5 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90"
          >
            New contact
          </button>
        </header>
        <div className="shrink-0 border-b border-border bg-card px-3 py-2">
          <input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Search contacts"
            aria-label="Search contacts"
            className="w-full min-w-0 rounded-lg border border-input bg-background px-3 py-1.5 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
          />
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto">
          {isLoading ? (
            <p className="p-4 text-sm text-muted-foreground">
              Loading contacts…
            </p>
          ) : isError ? (
            <p role="alert" className="p-4 text-sm text-destructive">
              Couldn’t load contacts.
            </p>
          ) : filtered.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-2 p-8 text-center">
              <p className="text-sm font-medium">
                {contacts.length === 0 ? "No contacts yet" : "No matches"}
              </p>
              {contacts.length === 0 && (
                <p className="text-xs text-muted-foreground">
                  Add your first contact with “New contact”.
                </p>
              )}
            </div>
          ) : (
            <ul className="divide-y divide-border/60">
              {filtered.map((c) => {
                const active = c.id === selectedId;
                return (
                  <li key={c.id}>
                    <button
                      type="button"
                      aria-current={active}
                      onClick={() => selectContact(c.id)}
                      className={
                        "flex w-full items-center gap-3 px-4 py-3 text-left transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring " +
                        (active ? "bg-muted" : "hover:bg-muted/60")
                      }
                    >
                      <span
                        aria-hidden="true"
                        className="flex size-9 shrink-0 items-center justify-center rounded-full bg-primary/10 text-sm font-semibold text-primary"
                      >
                        {initials(c)}
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-foreground">
                          {c.full_name || c.emails?.[0] || "(no name)"}
                        </span>
                        {c.emails?.[0] && (
                          <span className="block truncate text-xs text-muted-foreground">
                            {c.emails[0]}
                          </span>
                        )}
                      </span>
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      </div>

      <section
        aria-label="Contact details"
        className="min-w-0 flex-1 overflow-y-auto"
      >
        {selected ? (
          <ContactDetail
            contact={selected}
            onEdit={() => {
              setDeleteError(null);
              setModal({ open: true, contact: selected });
            }}
            onDelete={() => deleteSelected(selected)}
            deleting={remove.isPending}
            deleteError={deleteError}
          />
        ) : (
          <div className="flex h-full flex-col items-center justify-center gap-2 p-10 text-center">
            <p className="text-sm font-medium text-muted-foreground">
              Select a contact
            </p>
            <p className="text-xs text-muted-foreground">
              Pick someone from the list to see their details.
            </p>
          </div>
        )}
      </section>

      {modal.open && (
        <ContactModal
          contact={modal.contact}
          onClose={() => setModal({ open: false })}
          onSaved={() => setModal({ open: false })}
        />
      )}
    </div>
  );
}

function ContactDetail({
  contact,
  onEdit,
  onDelete,
  deleting,
  deleteError,
}: {
  contact: ContactWire;
  onEdit: () => void;
  onDelete: () => void;
  deleting: boolean;
  deleteError: string | null;
}) {
  const emails = contact.emails?.filter(Boolean) ?? [];
  const phones = contact.phones?.filter(Boolean) ?? [];

  return (
    <div className="mx-auto flex max-w-2xl flex-col gap-6 p-8">
      <div className="flex items-start gap-4">
        <span
          aria-hidden="true"
          className="flex size-16 shrink-0 items-center justify-center rounded-full bg-primary/10 text-xl font-semibold text-primary"
        >
          {initials(contact)}
        </span>
        <div className="min-w-0 flex-1">
          <h2 className="truncate text-xl font-semibold text-foreground">
            {contact.full_name || emails[0] || "(no name)"}
          </h2>
          {contact.organization && (
            <p className="truncate text-sm text-muted-foreground">
              {contact.organization}
            </p>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <button
            type="button"
            onClick={onEdit}
            className="rounded-lg border border-border px-3 py-1.5 text-sm font-medium transition hover:bg-muted"
          >
            Edit
          </button>
          <button
            type="button"
            onClick={onDelete}
            disabled={deleting}
            className="rounded-lg border border-destructive/40 px-3 py-1.5 text-sm font-medium text-destructive transition hover:bg-destructive/10 disabled:opacity-50"
          >
            {deleting ? "Deleting…" : "Delete"}
          </button>
        </div>
      </div>

      {deleteError && (
        <p role="alert" className="text-sm text-destructive">
          {deleteError}
        </p>
      )}

      {emails.length > 0 && (
        <DetailGroup label="Email">
          {emails.map((addr, index) => (
            <a
              key={`${addr}-${index}`}
              href={`mailto:${addr}`}
              className="block truncate text-sm text-primary hover:underline"
            >
              {addr}
            </a>
          ))}
        </DetailGroup>
      )}

      {phones.length > 0 && (
        <DetailGroup label="Phone">
          {phones.map((num, index) => (
            <a
              key={`${num}-${index}`}
              href={`tel:${num}`}
              className="block truncate text-sm text-foreground hover:underline"
            >
              {num}
            </a>
          ))}
        </DetailGroup>
      )}

      {emails.length === 0 && phones.length === 0 && (
        <p className="text-sm text-muted-foreground">
          No email or phone on file.
        </p>
      )}
    </div>
  );
}

function DetailGroup({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <h3 className="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
        {label}
      </h3>
      <div className="flex flex-col gap-1">{children}</div>
    </div>
  );
}

function initials(c: ContactWire): string {
  const source = contactSortKey(c);
  const parts = source.split(/[.\s_@-]+/).filter(Boolean);
  const first = parts[0];
  if (!first) return "?";
  const second = parts[1];
  const out = second ? first[0]! + second[0]! : first.slice(0, 2);
  return out.toUpperCase();
}
