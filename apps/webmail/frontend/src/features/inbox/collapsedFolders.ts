// Persisted folder-collapse state.
//
// Which folder branches are collapsed in the sidebar is a per-mailbox
// preference, stored in Pref under one key as a JSON array of folder tree
// keys (the same stable `treeKey` buildFolderTree assigns each node). The
// sidebar seeds its expand/collapse state from this set on mount so a
// collapsed branch stays collapsed across navigation and reloads.

import { useCallback } from "react";
import {
  useMutation,
  useQuery,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";
import { call, RpcError } from "@/lib/rpc";

const PREF_KEY = "inbox.collapsed_folders";
const UNAUTHENTICATED_PROBLEM = "urn:phpanel:webmail:problem:unauthenticated";

export const COLLAPSED_FOLDERS_QUERY_KEY = ["pref", PREF_KEY] as const;

export function invalidateCollapsedFoldersQuery(
  queryClient: QueryClient,
): void {
  void queryClient.invalidateQueries({ queryKey: COLLAPSED_FOLDERS_QUERY_KEY });
}

export function clearCollapsedFoldersQuery(queryClient: QueryClient): void {
  void queryClient.cancelQueries({ queryKey: COLLAPSED_FOLDERS_QUERY_KEY });
  queryClient.setQueryData<string[]>(COLLAPSED_FOLDERS_QUERY_KEY, []);
}

interface PrefGetResponse {
  values?: Record<string, unknown>;
}

// parseCollapsed reads the stored value tolerantly: a JSON string array,
// an already-parsed array, or anything else (-> empty). Non-string
// entries are dropped so a corrupt value never throws in render.
export function parseCollapsed(raw: unknown): string[] {
  let candidate: unknown = raw;
  if (typeof raw === "string") {
    try {
      candidate = JSON.parse(raw);
    } catch {
      return [];
    }
  }
  if (!Array.isArray(candidate)) return [];
  return candidate.filter((v): v is string => typeof v === "string");
}

export function serializeCollapsed(keys: string[]): string {
  return JSON.stringify(keys);
}

// toggleKey returns a new array with key added if absent, removed if
// present. Order is not significant (membership is a set).
export function toggleKey(keys: string[], key: string): string[] {
  return keys.includes(key) ? keys.filter((k) => k !== key) : [...keys, key];
}

function isUnauthenticated(err: unknown): boolean {
  return (
    err instanceof RpcError &&
    (err.method === "auth" ||
      err.status === 401 ||
      err.problemType === UNAUTHENTICATED_PROBLEM)
  );
}

async function fetchCollapsed(): Promise<string[]> {
  try {
    const res = await call<PrefGetResponse>("Pref/get", { keys: [PREF_KEY] });
    return parseCollapsed(res?.values?.[PREF_KEY]);
  } catch (err) {
    if (isUnauthenticated(err)) return [];
    throw err;
  }
}

export interface CollapsedFolders {
  isCollapsed(treeKey: string): boolean;
  toggle(treeKey: string): void;
}

// useCollapsedFolders exposes the persisted collapse set plus a toggle
// that optimistically updates the cache and writes the new set back to
// Pref. Persist failures are swallowed: the optimistic state still
// reflects the user's intent for the session.
export function useCollapsedFolders(): CollapsedFolders {
  const qc = useQueryClient();
  const { data: keys = [] } = useQuery<string[]>({
    queryKey: COLLAPSED_FOLDERS_QUERY_KEY,
    queryFn: fetchCollapsed,
    staleTime: 5 * 60_000,
  });

  const mutation = useMutation({
    scope: { id: PREF_KEY },
    mutationFn: async (next: string[]) => {
      await call("Pref/set", {
        values: { [PREF_KEY]: serializeCollapsed(next) },
      });
    },
  });

  const toggle = useCallback(
    (treeKey: string) => {
      void qc.cancelQueries({ queryKey: COLLAPSED_FOLDERS_QUERY_KEY });
      const current =
        qc.getQueryData<string[]>(COLLAPSED_FOLDERS_QUERY_KEY) ?? [];
      const next = toggleKey(current, treeKey);
      qc.setQueryData<string[]>(COLLAPSED_FOLDERS_QUERY_KEY, next);
      mutation.mutate(next);
    },
    [qc, mutation],
  );

  return {
    isCollapsed: (treeKey: string) => keys.includes(treeKey),
    toggle,
  };
}
