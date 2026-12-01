// Contacts data layer. The SPA talks to the Contact/get + Contact/set RPC
// facade (which bridges to the agent CardDAV backend); this hook wraps the
// query and the create/update/delete mutations and keeps the cache fresh.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { call } from "@/lib/rpc";

export interface ContactWire {
  id: string;
  etag?: string;
  full_name: string;
  emails?: string[];
  phones?: string[];
  organization?: string;
}

export interface ContactDraft {
  full_name: string;
  emails: string[];
  phones: string[];
  organization: string;
}

interface ContactGetOut {
  list?: ContactWire[];
}

interface ContactSetOut {
  created?: Record<string, { id?: string; etag?: string }>;
  updated?: Record<string, unknown>;
  destroyed?: string[];
  not_created?: Record<string, { type?: string; title?: string; detail?: string }>;
  not_updated?: Record<string, { type?: string; title?: string; detail?: string }>;
  not_destroyed?: Record<string, { type?: string; title?: string; detail?: string }>;
}

const CONTACTS_KEY = ["contacts"] as const;

export function useContacts() {
  return useQuery<ContactWire[]>({
    queryKey: CONTACTS_KEY,
    queryFn: async () => {
      const res = await call<ContactGetOut>("Contact/get", {});
      return (res?.list ?? []).slice().sort((a, b) =>
        contactSortKey(a).localeCompare(contactSortKey(b)),
      );
    },
    staleTime: 30 * 1000,
  });
}

export function useContactMutations() {
  const qc = useQueryClient();
  const invalidate = () =>
    qc.invalidateQueries({ queryKey: CONTACTS_KEY });

  const create = useMutation({
    mutationFn: async (draft: ContactDraft) => {
      const correlationID = "ui-" + Math.random().toString(36).slice(2, 10);
      const body = await call<ContactSetOut>("Contact/set", {
        create: { [correlationID]: toPatch(draft) },
      });
      assertAccepted(body, "create", correlationID);
    },
    onSuccess: invalidate,
  });

  const update = useMutation({
    mutationFn: async (args: {
      id: string;
      etag?: string;
      draft: ContactDraft;
    }) => {
      const body = await call<ContactSetOut>("Contact/set", {
        update: {
          [args.id]: { ...toPatch(args.draft), if_match: args.etag ?? "" },
        },
      });
      assertAccepted(body, "update", args.id);
    },
    onSuccess: invalidate,
  });

  const remove = useMutation({
    mutationFn: async (id: string) => {
      const body = await call<ContactSetOut>("Contact/set", {
        destroy: [id],
      });
      assertAccepted(body, "destroy", id);
    },
    onSuccess: invalidate,
  });

  return { create, update, remove };
}

export function contactSortKey(c: ContactWire): string {
  const name = c.full_name?.trim();
  if (name) return name.toLowerCase();
  return (c.emails?.[0] ?? c.id).toLowerCase();
}

function toPatch(draft: ContactDraft) {
  return {
    full_name: draft.full_name.trim(),
    emails: draft.emails.map((e) => e.trim()).filter(Boolean),
    phones: draft.phones.map((p) => p.trim()).filter(Boolean),
    organization: draft.organization.trim(),
  };
}

function assertAccepted(
  body: ContactSetOut,
  op: "create" | "update" | "destroy",
  id: string,
): void {
  const rejected =
    op === "create"
      ? body.not_created?.[id]
      : op === "update"
        ? body.not_updated?.[id]
        : body.not_destroyed?.[id];
  if (rejected) {
    throw new Error(rejected.detail || rejected.title || "Contact change failed");
  }
  const ok =
    op === "create"
      ? body.created && Object.prototype.hasOwnProperty.call(body.created, id)
      : op === "update"
        ? body.updated && Object.prototype.hasOwnProperty.call(body.updated, id)
        : body.destroyed?.includes(id);
  if (!ok) throw new Error(`Contact was not ${op === "destroy" ? "deleted" : op + "d"}`);
}
