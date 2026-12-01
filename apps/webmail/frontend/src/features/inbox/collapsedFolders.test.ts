// Pure-helper tests for the persisted folder-collapse set.
//
// The set of collapsed folder branches is stored in Pref under one key as
// a JSON array of folder tree keys. These helpers parse the stored value
// tolerantly and toggle membership.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {},
}));

import {
  clearCollapsedFoldersQuery,
  COLLAPSED_FOLDERS_QUERY_KEY,
  parseCollapsed,
  serializeCollapsed,
  toggleKey,
  useCollapsedFolders,
} from "./collapsedFolders";

function queryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  });
}

function wrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client }, children);
  };
}

beforeEach(() => {
  callMock.mockReset();
});

describe("parseCollapsed", () => {
  it("parses a JSON string array", () => {
    expect(parseCollapsed('["Projects","Work/2026"]')).toEqual([
      "Projects",
      "Work/2026",
    ]);
  });

  it("accepts an already-parsed array", () => {
    expect(parseCollapsed(["a", "b"])).toEqual(["a", "b"]);
  });

  it("returns empty for missing, malformed, or non-string entries", () => {
    expect(parseCollapsed(undefined)).toEqual([]);
    expect(parseCollapsed("not json")).toEqual([]);
    expect(parseCollapsed("{}")).toEqual([]);
    expect(parseCollapsed([1, "ok", null])).toEqual(["ok"]);
  });
});

describe("toggleKey", () => {
  it("adds a key that is absent", () => {
    expect(toggleKey(["a"], "b").sort()).toEqual(["a", "b"]);
  });

  it("removes a key that is present", () => {
    expect(toggleKey(["a", "b"], "a")).toEqual(["b"]);
  });

  it("round-trips through serialize/parse", () => {
    const next = toggleKey([], "Projects");
    expect(parseCollapsed(serializeCollapsed(next))).toEqual(["Projects"]);
  });
});

describe("collapsed folder query cache", () => {
  it("clears cached folder state on an auth boundary", () => {
    const client = queryClient();
    client.setQueryData<string[]>(COLLAPSED_FOLDERS_QUERY_KEY, ["Projects"]);

    clearCollapsedFoldersQuery(client);

    expect(client.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([]);
  });
});

describe("useCollapsedFolders", () => {
  it("keeps an optimistic toggle when the initial Pref/get resolves late", async () => {
    const client = queryClient();
    let resolvePrefGet:
      | ((value: { values: Record<string, string> }) => void)
      | undefined;
    callMock.mockImplementation((method: string) => {
      if (method === "Pref/get") {
        return new Promise((resolve) => {
          resolvePrefGet = resolve;
        });
      }
      return Promise.resolve({});
    });

    const { result } = renderHook(() => useCollapsedFolders(), {
      wrapper: wrapper(client),
    });

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith("Pref/get", {
        keys: ["inbox.collapsed_folders"],
      }),
    );
    act(() => result.current.toggle("Projects"));
    expect(client.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([
      "Projects",
    ]);

    act(() =>
      resolvePrefGet?.({
        values: { "inbox.collapsed_folders": "[]" },
      }),
    );

    await waitFor(() =>
      expect(client.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([
        "Projects",
      ]),
    );
  });

  it("serializes Pref/set writes so rapid toggles persist in order", async () => {
    const client = queryClient();
    const setArgs: Record<string, unknown>[] = [];
    const resolveSet: Array<() => void> = [];
    callMock.mockImplementation(
      (method: string, args: Record<string, unknown>) => {
        if (method === "Pref/get") return Promise.resolve({ values: {} });
        if (method === "Pref/set") {
          setArgs.push(args);
          return new Promise((resolve) => {
            resolveSet.push(() => resolve({ ok: true }));
          });
        }
        return Promise.resolve({});
      },
    );

    const { result } = renderHook(() => useCollapsedFolders(), {
      wrapper: wrapper(client),
    });
    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith("Pref/get", {
        keys: ["inbox.collapsed_folders"],
      }),
    );

    act(() => {
      result.current.toggle("Projects");
      result.current.toggle("Projects");
    });

    expect(client.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([]);
    await waitFor(() => expect(setArgs).toHaveLength(1));
    expect(setArgs[0]).toEqual({
      values: { "inbox.collapsed_folders": '["Projects"]' },
    });

    act(() => resolveSet[0]?.());
    await waitFor(() => expect(setArgs).toHaveLength(2));
    expect(setArgs[1]).toEqual({
      values: { "inbox.collapsed_folders": "[]" },
    });
    act(() => resolveSet[1]?.());
  });
});
