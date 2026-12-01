// Tests for the folder management mutations + problem-message helper.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {},
}));

import { problemMessage, useMailboxMutations } from "./useMailboxMutations";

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

describe("problemMessage", () => {
  it("prefers a non-empty detail", () => {
    expect(problemMessage({ type: "invalidName", detail: "bad name" })).toBe(
      "bad name",
    );
  });

  it("falls back to a per-type message", () => {
    expect(problemMessage({ type: "forbidden" })).toMatch(/cannot be changed/i);
    expect(problemMessage({ type: "notFound" })).toMatch(/no longer exists/i);
    expect(problemMessage(undefined)).toMatch(/failed/i);
  });
});

describe("useMailboxMutations", () => {
  it("creates a folder under a parent and invalidates the folder list", async () => {
    const client = queryClient();
    const invalidate = vi.spyOn(client, "invalidateQueries");
    callMock.mockResolvedValue({
      created: { new: { id: "mbox-x", name: "Work/2026", role: "other" } },
      not_created: {},
    });

    const { result } = renderHook(() => useMailboxMutations(), {
      wrapper: wrapper(client),
    });

    let made: unknown;
    await act(async () => {
      made = await result.current.createFolder("2026", "mbox-work");
    });

    expect(callMock).toHaveBeenCalledWith("Mailbox/set", {
      create: { new: { name: "2026", parent_id: "mbox-work" } },
    });
    expect(made).toMatchObject({ id: "mbox-x", name: "Work/2026" });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["mailboxes"] });
  });

  it("throws the server problem message when create is rejected", async () => {
    const client = queryClient();
    callMock.mockResolvedValue({
      created: {},
      not_created: { new: { type: "invalidName", detail: "no slashes" } },
    });

    const { result } = renderHook(() => useMailboxMutations(), {
      wrapper: wrapper(client),
    });

    await expect(
      act(async () => {
        await result.current.createFolder("a/b");
      }),
    ).rejects.toThrow("no slashes");
  });

  it("renames a folder", async () => {
    const client = queryClient();
    callMock.mockResolvedValue({
      updated: { "mbox-old": { id: "mbox-new", name: "Renamed", role: "other" } },
      not_updated: {},
    });

    const { result } = renderHook(() => useMailboxMutations(), {
      wrapper: wrapper(client),
    });

    let box: unknown;
    await act(async () => {
      box = await result.current.renameFolder("mbox-old", "Renamed");
    });

    expect(callMock).toHaveBeenCalledWith("Mailbox/set", {
      update: { "mbox-old": { name: "Renamed" } },
    });
    expect(box).toMatchObject({ id: "mbox-new", name: "Renamed" });
  });

  it("deletes a folder and throws when the server refuses", async () => {
    const client = queryClient();
    callMock.mockResolvedValueOnce({ destroyed: ["mbox-x"], not_destroyed: {} });

    const { result } = renderHook(() => useMailboxMutations(), {
      wrapper: wrapper(client),
    });

    await act(async () => {
      await result.current.deleteFolder("mbox-x");
    });
    expect(callMock).toHaveBeenCalledWith("Mailbox/set", {
      destroy: ["mbox-x"],
    });

    callMock.mockResolvedValueOnce({
      destroyed: [],
      not_destroyed: { "mbox-y": { type: "forbidden" } },
    });
    await expect(
      act(async () => {
        await result.current.deleteFolder("mbox-y");
      }),
    ).rejects.toThrow(/cannot be changed/i);
  });
});
