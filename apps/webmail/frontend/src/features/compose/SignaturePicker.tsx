// Identity / signature picker.
//
// Fetches the user's identities via `Identity/get` and renders a <select>
// of "Display Name <from@example>". Selecting an option flips the compose
// store's `identityId`, which the autosave hook will persist into
// `webmail_draft.identity_id`. Signature HTML itself is composed by the
// backend at send time (so the canonical signature stays server-side); the
// picker here is purely a chooser.

import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { call } from "@/lib/rpc";

interface Identity {
  id: string;
  display_name: string;
  from_email: string;
  is_default: boolean;
}

interface IdentityGetBody {
  list?: Identity[];
}

interface Props {
  identityId: string | null;
  onChange(id: string): void;
}

export const identitiesQuery = {
  queryKey: ["identities"],
  queryFn: async () => {
    const body = await call<IdentityGetBody>("Identity/get");
    return body?.list ?? [];
  },
  staleTime: 5 * 60_000,
};

export function SignaturePicker({ identityId, onChange }: Props) {
  const { data } = useQuery(identitiesQuery);

  // Auto-select the default identity (or the first) once the list loads so
  // a send is never left with an empty identity_id, which the server
  // rejects. Only fires when nothing is selected yet, so it never
  // clobbers a draft's hydrated choice or a manual pick.
  useEffect(() => {
    if (identityId || !data || data.length === 0) return;
    const fallback = data.find((i) => i.is_default) ?? data[0];
    if (fallback) onChange(fallback.id);
  }, [identityId, data, onChange]);

  return (
    <label className="flex items-center gap-2 border-b border-border px-3 py-2 text-sm">
      <span className="w-12 shrink-0 text-muted-foreground">From</span>
      <select
        value={identityId ?? ""}
        onChange={(e) => onChange(e.target.value)}
        aria-label="From identity"
        className="flex-1 bg-transparent text-foreground outline-none"
      >
        {(data ?? []).map((identity) => (
          <option key={identity.id} value={identity.id}>
            {identity.display_name} {"<"}
            {identity.from_email}
            {">"}
          </option>
        ))}
      </select>
    </label>
  );
}
