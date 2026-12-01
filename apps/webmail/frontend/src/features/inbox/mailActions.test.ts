// Tests for the bulk mail-action hook (delete / move) and its pure
// cache helpers.
//
// Email/set already supports the `destroy` op and the `mailbox_ids`
// move patch server-side; these helpers turn an accepted server
// response into the cache edits the message list needs (drop the
// rows that left the current folder) without a full refetch.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { InfiniteData } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { ThreadListPageData } from "./useInboxQuery";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {},
}));

import {
  acceptedIds,
  removeRowsFromInfiniteData,
  useMailActions,
} from "./mailActions";

function row(id: string): ThreadListPageData["rows"][number] {
  return {
    thread_id: `t-${id}`,
    email_id: id,
    from: "a@b.c",
    subject: "s",
    preview: "p",
    received_at: "2026-06-01T00:00:00Z",
    flags: [],
  };
}

function pages(...ids: string[][]): InfiniteData<ThreadListPageData> {
  return {
    pageParams: ids.map((_, i) => i),
    pages: ids.map((rowIds) => ({
      rows: rowIds.map(row),
      total: rowIds.length,
      next: rowIds.length,
    })),
  };
}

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

describe("acceptedIds", () => {
  it("returns the requested ids the server confirmed in a list field", () => {
    expect(
      acceptedIds({ destroyed: ["a", "c"] }, ["a", "b", "c"], "destroyed"),
    ).toEqual(["a", "c"]);
  });

  it("returns empty when the field is missing", () => {
    expect(acceptedIds({}, ["a"], "updated")).toEqual([]);
  });

  it("ignores confirmed ids that were not requested", () => {
    expect(acceptedIds({ updated: ["x"] }, ["a"], "updated")).toEqual([]);
  });
});

describe("removeRowsFromInfiniteData", () => {
  it("drops only the named rows and prunes nothing else", () => {
    const next = removeRowsFromInfiniteData(pages(["a", "b"], ["c"]), [
      "b",
      "c",
    ]);
    expect(next?.pages.map((p) => p.rows.map((r) => r.email_id))).toEqual([
      ["a"],
      [],
    ]);
  });

  it("returns the input unchanged when no id matches", () => {
    const input = pages(["a"]);
    expect(removeRowsFromInfiniteData(input, ["zzz"])).toBe(input);
  });

  it("tolerates undefined cache data", () => {
    expect(removeRowsFromInfiniteData(undefined, ["a"])).toBeUndefined();
  });
});

describe("useMailActions", () => {
  it("destroys ids and removes the accepted rows from every thread list", async () => {
    const client = queryClient();
    client.setQueryData<InfiniteData<ThreadListPageData>>(
      ["threadList", "mbox-inbox", 50],
      pages(["a", "b", "c"]),
    );
    callMock.mockResolvedValue({ destroyed: ["a", "b"], not_destroyed: {} });

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    let accepted: string[] = [];
    await act(async () => {
      accepted = await result.current.deleteEmails(["a", "b"]);
    });

    expect(callMock).toHaveBeenCalledWith("Email/set", {
      destroy: ["a", "b"],
    });
    expect(accepted).toEqual(["a", "b"]);
    const cached = client.getQueryData<InfiniteData<ThreadListPageData>>([
      "threadList",
      "mbox-inbox",
      50,
    ]);
    expect(cached?.pages[0]?.rows.map((r) => r.email_id)).toEqual(["c"]);
  });

  it("removes accepted rows from cached search results too", async () => {
    const client = queryClient();
    client.setQueryData<InfiniteData<ThreadListPageData>>(
      ["searchResults", { in_mailbox: "mbox-inbox", subject: "invoice" }, 50],
      pages(["a", "b"]),
    );
    callMock.mockResolvedValue({ destroyed: ["a"], not_destroyed: {} });

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    await act(async () => {
      await result.current.deleteEmails(["a"]);
    });

    const cached = client.getQueryData<InfiniteData<ThreadListPageData>>([
      "searchResults",
      { in_mailbox: "mbox-inbox", subject: "invoice" },
      50,
    ]);
    expect(cached?.pages[0]?.rows.map((r) => r.email_id)).toEqual(["b"]);
  });

  it("invalidates list, search, mailbox, and thread caches after accepted ids", async () => {
    const client = queryClient();
    const invalidate = vi.spyOn(client, "invalidateQueries");
    callMock.mockResolvedValue({ destroyed: ["a"], not_destroyed: {} });

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    await act(async () => {
      await result.current.deleteEmails(["a"]);
    });

    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["threadList"] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["searchResults"] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["mailboxes"] });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["thread"] });
  });

  it("moves ids with a mailbox_ids patch and drops them from the source list", async () => {
    const client = queryClient();
    client.setQueryData<InfiniteData<ThreadListPageData>>(
      ["threadList", "mbox-inbox", 50],
      pages(["a", "b"]),
    );
    callMock.mockResolvedValue({ updated: ["a"], not_updated: {} });

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    let accepted: string[] = [];
    await act(async () => {
      accepted = await result.current.moveEmails(["a"], "mbox-archive");
    });

    expect(callMock).toHaveBeenCalledWith("Email/set", {
      update: { a: { mailbox_ids: "mbox-archive" } },
    });
    expect(accepted).toEqual(["a"]);
    const cached = client.getQueryData<InfiniteData<ThreadListPageData>>([
      "threadList",
      "mbox-inbox",
      50,
    ]);
    expect(cached?.pages[0]?.rows.map((r) => r.email_id)).toEqual(["b"]);
  });

  it("keeps server-rejected rows in the cache", async () => {
    const client = queryClient();
    client.setQueryData<InfiniteData<ThreadListPageData>>(
      ["threadList", "mbox-inbox", 50],
      pages(["a", "b"]),
    );
    callMock.mockResolvedValue({
      destroyed: [],
      not_destroyed: { a: { type: "imapError" }, b: { type: "imapError" } },
    });

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    let accepted: string[] = ["sentinel"];
    await act(async () => {
      accepted = await result.current.deleteEmails(["a", "b"]);
    });

    expect(accepted).toEqual([]);
    const cached = client.getQueryData<InfiniteData<ThreadListPageData>>([
      "threadList",
      "mbox-inbox",
      50,
    ]);
    expect(cached?.pages[0]?.rows.map((r) => r.email_id)).toEqual(["a", "b"]);
  });

  it("no-ops on an empty id list without calling the server", async () => {
    const client = queryClient();
    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    let accepted: string[] = ["sentinel"];
    await act(async () => {
      accepted = await result.current.deleteEmails([]);
    });

    expect(accepted).toEqual([]);
    expect(callMock).not.toHaveBeenCalled();
  });

  it("surfaces a thrown rpc error and leaves the cache intact", async () => {
    const client = queryClient();
    client.setQueryData<InfiniteData<ThreadListPageData>>(
      ["threadList", "mbox-inbox", 50],
      pages(["a"]),
    );
    callMock.mockRejectedValue(new Error("network down"));

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    await expect(
      act(async () => {
        await result.current.deleteEmails(["a"]);
      }),
    ).rejects.toThrow("network down");

    const cached = client.getQueryData<InfiniteData<ThreadListPageData>>([
      "threadList",
      "mbox-inbox",
      50,
    ]);
    expect(cached?.pages[0]?.rows.map((r) => r.email_id)).toEqual(["a"]);
  });

  it("reports pending state across an in-flight action", async () => {
    const client = queryClient();
    let resolveCall: ((v: unknown) => void) | undefined;
    callMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveCall = resolve;
        }),
    );

    const { result } = renderHook(() => useMailActions(), {
      wrapper: wrapper(client),
    });

    let pending: Promise<string[]>;
    act(() => {
      pending = result.current.deleteEmails(["a"]);
    });
    await waitFor(() => expect(result.current.isPending).toBe(true));

    await act(async () => {
      resolveCall?.({ destroyed: ["a"] });
      await pending;
    });
    await waitFor(() => expect(result.current.isPending).toBe(false));
  });
});
