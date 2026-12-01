// Folder management mutations (Mailbox/set).
//
// Create / rename / delete a folder over the JMAP-shape Mailbox/set
// RPC. Each call uses a single-entry create/update/destroy batch keyed
// by a fixed id ("new" for create, the slug for rename/delete) and
// reads the matching accepted / Not* result back. A rejected op throws
// a human-readable Error so the sidebar can surface it; a success
// invalidates ["mailboxes"] so the folder list refetches with the new
// row, its computed role, and its counts.

import { useCallback, useState } from "react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { Mailbox, MailboxSetOut } from "@/lib/types";

const CREATE_KEY = "new";

type ProblemMap = Record<string, Record<string, unknown>> | undefined;

// problemMessage turns a Mailbox/set Not* entry into display text. The
// server emits a stable `type` plus an optional `detail`; we prefer the
// detail and fall back to a per-type message so the UI never shows a
// raw IMAP error or an empty string.
export function problemMessage(problem: Record<string, unknown> | undefined): string {
  if (!problem) return "The folder operation failed.";
  if (typeof problem.detail === "string" && problem.detail.trim() !== "") {
    return problem.detail;
  }
  switch (problem.type) {
    case "notFound":
      return "That folder no longer exists.";
    case "forbidden":
      return "This folder cannot be changed.";
    case "invalidName":
      return "The folder name is empty or contains a path separator.";
    default:
      return "The folder operation failed.";
  }
}

// firstProblem returns the single Not* entry for a one-item batch, or
// undefined when the map is empty.
function firstProblem(map: ProblemMap): Record<string, unknown> | undefined {
  if (!map) return undefined;
  for (const key of Object.keys(map)) return map[key];
  return undefined;
}

function invalidateFolders(qc: QueryClient): void {
  void qc.invalidateQueries({ queryKey: ["mailboxes"] });
}

export interface MailboxMutations {
  createFolder(name: string, parentId?: string): Promise<Mailbox>;
  renameFolder(id: string, name: string): Promise<Mailbox>;
  deleteFolder(id: string): Promise<void>;
  isPending: boolean;
}

export function useMailboxMutations(): MailboxMutations {
  const qc = useQueryClient();
  const [pending, setPending] = useState(0);

  const track = useCallback(async <T,>(fn: () => Promise<T>): Promise<T> => {
    setPending((n) => n + 1);
    try {
      return await fn();
    } finally {
      setPending((n) => n - 1);
    }
  }, []);

  const createFolder = useCallback(
    (name: string, parentId?: string) =>
      track(async () => {
        const body = await call<MailboxSetOut>("Mailbox/set", {
          create: { [CREATE_KEY]: { name, parent_id: parentId ?? "" } },
        });
        const made = body.created?.[CREATE_KEY];
        if (!made) throw new Error(problemMessage(firstProblem(body.not_created)));
        invalidateFolders(qc);
        return made;
      }),
    [qc, track],
  );

  const renameFolder = useCallback(
    (id: string, name: string) =>
      track(async () => {
        const body = await call<MailboxSetOut>("Mailbox/set", {
          update: { [id]: { name } },
        });
        const updated = body.updated?.[id];
        if (!updated) throw new Error(problemMessage(firstProblem(body.not_updated)));
        invalidateFolders(qc);
        return updated;
      }),
    [qc, track],
  );

  const deleteFolder = useCallback(
    (id: string) =>
      track(async () => {
        const body = await call<MailboxSetOut>("Mailbox/set", {
          destroy: [id],
        });
        if (!(body.destroyed ?? []).includes(id)) {
          throw new Error(problemMessage(firstProblem(body.not_destroyed)));
        }
        invalidateFolders(qc);
      }),
    [qc, track],
  );

  return { createFolder, renameFolder, deleteFolder, isPending: pending > 0 };
}
