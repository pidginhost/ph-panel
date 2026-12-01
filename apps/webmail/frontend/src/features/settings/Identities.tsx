// Identities settings panel.
//
// Reads the user's identities via `Identity/get` (no filter -> full list)
// and renders one row per identity. Each row offers two side-effects:
//   - "Set default" promotes the row via `Identity/set` { update }
//   - Editing the plain-text signature on blur saves via the same mutation
//
// A small form below the list creates a new identity via `Identity/set`
// { create }. The temp id key is arbitrary and is only used by the server
// to echo back the created row.
//
// All mutations invalidate the `["identities"]` query so the UI re-fetches
// the canonical list once the server confirms.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { call } from "@/lib/rpc";

interface Identity {
  id: string;
  display_name: string;
  from_email: string;
  reply_to?: string;
  signature_html: string;
  signature_text: string;
  is_default: boolean;
}

interface IdentityGetResponse {
  list?: Identity[];
}

interface IdentityCreateInput {
  display_name: string;
  from_email: string;
  signature_text: string;
}

interface IdentityUpdatePatch {
  display_name?: string;
  from_email?: string;
  reply_to?: string;
  signature_html?: string;
  signature_text?: string;
  is_default?: boolean;
}

const EMPTY_DRAFT: IdentityCreateInput = {
  display_name: "",
  from_email: "",
  signature_text: "",
};

export function Identities() {
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ["identities"],
    queryFn: async () => {
      const res = await call<IdentityGetResponse>("Identity/get");
      return res?.list ?? [];
    },
  });

  const createMut = useMutation({
    mutationFn: (input: IdentityCreateInput) =>
      call("Identity/set", { create: { tmp: input } }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["identities"] }),
  });

  const updateMut = useMutation({
    mutationFn: ({ id, patch }: { id: string; patch: IdentityUpdatePatch }) =>
      call("Identity/set", { update: { [id]: patch } }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["identities"] }),
  });

  const [draft, setDraft] = useState<IdentityCreateInput>(EMPTY_DRAFT);

  function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (!draft.display_name || !draft.from_email) return;
    createMut.mutate(draft);
    setDraft(EMPTY_DRAFT);
  }

  return (
    <section>
      <h2 className="mb-3 text-lg font-semibold">Identities</h2>
      {isLoading && (
        <p className="text-sm text-muted-foreground">Loading identities…</p>
      )}
      {error && (
        <p className="text-sm text-destructive">Failed to load identities.</p>
      )}
      <ul className="space-y-2">
        {data?.map((i) => (
          <li
            key={i.id}
            className="rounded-lg border border-border bg-card p-3"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="truncate">
                <strong>{i.display_name}</strong>{" "}
                <span className="text-muted-foreground">&lt;{i.from_email}&gt;</span>
              </span>
              {i.is_default ? (
                <span className="rounded bg-primary px-2 py-0.5 text-xs text-primary-foreground">
                  default
                </span>
              ) : (
                <button
                  type="button"
                  onClick={() =>
                    updateMut.mutate({ id: i.id, patch: { is_default: true } })
                  }
                  className="rounded-md px-2 py-1 text-sm font-medium text-primary transition hover:bg-muted"
                >
                  Set default
                </button>
              )}
            </div>
            <label className="mt-2 block">
              <span className="text-xs text-muted-foreground">Plain-text signature</span>
              <textarea
                key={i.signature_text}
                defaultValue={i.signature_text}
                onBlur={(e) => {
                  const next = e.target.value;
                  if (next === i.signature_text) return;
                  updateMut.mutate({
                    id: i.id,
                    patch: { signature_text: next },
                  });
                }}
                className="mt-1 w-full rounded-lg border border-input bg-background px-2 py-1 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
                rows={3}
              />
            </label>
          </li>
        ))}
      </ul>
      <form onSubmit={onSubmit} className="mt-4 space-y-2">
        <h3 className="text-sm font-medium">Add identity</h3>
        <input
          value={draft.display_name}
          onChange={(e) =>
            setDraft({ ...draft, display_name: e.target.value })
          }
          placeholder="Display name"
          aria-label="Display name"
          className="w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
          required
        />
        <input
          value={draft.from_email}
          onChange={(e) => setDraft({ ...draft, from_email: e.target.value })}
          placeholder="From email"
          aria-label="From email"
          type="email"
          className="w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
          required
        />
        <textarea
          value={draft.signature_text}
          onChange={(e) =>
            setDraft({ ...draft, signature_text: e.target.value })
          }
          placeholder="Plain-text signature (optional)"
          aria-label="Plain-text signature"
          rows={3}
          className="w-full rounded-lg border border-input bg-background px-3 py-2 text-sm outline-none transition focus:border-ring focus:ring-2 focus:ring-ring/30"
        />
        <button
          type="submit"
          disabled={createMut.isPending}
          className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-60"
        >
          {createMut.isPending ? "Adding…" : "Add identity"}
        </button>
      </form>
    </section>
  );
}
