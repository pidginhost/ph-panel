import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());
vi.mock("@/lib/rpc", () => ({ call: callMock }));

import { useContactMutations, useContacts } from "./useContacts";

function wrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
}

beforeEach(() => callMock.mockReset());

describe("useContacts", () => {
  it("lists and sorts contacts by name", async () => {
    callMock.mockResolvedValueOnce({
      list: [
        { id: "b", full_name: "Bob" },
        { id: "a", full_name: "alice" },
        { id: "z", full_name: "", emails: ["zed@x.io"] },
      ],
    });
    const { result } = renderHook(() => useContacts(), { wrapper: wrapper() });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.map((c) => c.id)).toEqual(["a", "b", "z"]);
  });
});

describe("useContactMutations", () => {
  it("create resolves when the server confirms", async () => {
    // The correlation id is random, so echo back whatever key was sent.
    callMock.mockImplementation(
      async (_method: string, args: { create?: Record<string, unknown> }) => {
        const id = Object.keys(args?.create ?? {})[0]!;
        return { created: { [id]: { id: "srv" } } };
      },
    );
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });
    await expect(
      result.current.create.mutateAsync({
        full_name: "New",
        emails: [],
        phones: [],
        organization: "",
      }),
    ).resolves.toBeUndefined();
  });

  it("create rejects with the server's reason for the same correlation id", async () => {
    callMock.mockImplementation(
      async (_method: string, args: { create?: Record<string, unknown> }) => {
        const id = Object.keys(args?.create ?? {})[0]!;
        return { not_created: { [id]: { detail: "vCard rejected" } } };
      },
    );
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });
    await expect(
      result.current.create.mutateAsync({
        full_name: "New",
        emails: [],
        phones: [],
        organization: "",
      }),
    ).rejects.toThrow("vCard rejected");
  });

  it("create requires the server to confirm the submitted correlation id", async () => {
    callMock.mockResolvedValueOnce({
      created: { different: { id: "srv" } },
    });
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });
    await expect(
      result.current.create.mutateAsync({
        full_name: "New",
        emails: [],
        phones: [],
        organization: "",
      }),
    ).rejects.toThrow("Contact was not created");
  });

  it("trims contact patches and filters blank email and phone rows", async () => {
    let sent: { create?: Record<string, unknown> } | undefined;
    callMock.mockImplementation(
      async (_method: string, args: { create?: Record<string, unknown> }) => {
        sent = args;
        const id = Object.keys(args?.create ?? {})[0]!;
        return { created: { [id]: { id: "srv" } } };
      },
    );
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });

    await result.current.create.mutateAsync({
      full_name: " Alice ",
      emails: [" alice@example.org ", "   "],
      phones: [" ", "+15550123 "],
      organization: " Example Co ",
    });

    const id = Object.keys(sent?.create ?? {})[0]!;
    expect(sent?.create?.[id]).toEqual({
      full_name: "Alice",
      emails: ["alice@example.org"],
      phones: ["+15550123"],
      organization: "Example Co",
    });
  });

  it("update rejects with the server's reason", async () => {
    callMock.mockResolvedValueOnce({
      not_updated: { c1: { detail: "revision conflict" } },
    });
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });
    await expect(
      result.current.update.mutateAsync({
        id: "c1",
        draft: { full_name: "X", emails: [], phones: [], organization: "" },
      }),
    ).rejects.toThrow("revision conflict");
  });

  it("update sends the last-seen contact etag as if_match", async () => {
    callMock.mockResolvedValueOnce({ updated: { c1: {} } });
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });

    await result.current.update.mutateAsync({
      id: "c1",
      etag: '"v1"',
      draft: { full_name: "Alice", emails: [], phones: [], organization: "" },
    });

    expect(callMock).toHaveBeenCalledWith("Contact/set", {
      update: {
        c1: {
          full_name: "Alice",
          emails: [],
          phones: [],
          organization: "",
          if_match: '"v1"',
        },
      },
    });
  });

  it("destroy throws when the id is not in destroyed", async () => {
    callMock.mockResolvedValueOnce({ destroyed: [] });
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });
    await expect(result.current.remove.mutateAsync("c1")).rejects.toThrow(
      /deleted/,
    );
  });

  it("destroy resolves only when the server echoes the requested id", async () => {
    callMock.mockResolvedValueOnce({ destroyed: ["c1"] });
    const { result } = renderHook(() => useContactMutations(), {
      wrapper: wrapper(),
    });

    await expect(
      result.current.remove.mutateAsync("c1"),
    ).resolves.toBeUndefined();
    expect(callMock).toHaveBeenCalledWith("Contact/set", { destroy: ["c1"] });
  });
});
