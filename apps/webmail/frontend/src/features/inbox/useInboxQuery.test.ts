import { createElement, type ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { rpc } from "@/lib/rpc";
import { useThreadList } from "./useInboxQuery";

vi.mock("@/lib/rpc", () => ({
  rpc: vi.fn(),
  ref: (id: string, path: string) => ({ id, path }),
}));

const rpcMock = vi.mocked(rpc);

afterEach(() => rpcMock.mockReset());

it("keeps each row on its own message when one id is gone", async () => {
  rpcMock.mockResolvedValue([
    [
      "Email/query",
      {
        ids: ["m4", "m3", "m2"],
        thread_ids: ["t4", "t3", "t2"],
        total: 5,
      },
      "0",
    ],
    [
      "Email/get",
      {
        list: [
          { id: "m4", subject: "D" },
          { id: "m2", subject: "B" },
        ],
        not_found: ["m3"],
      },
      "1",
    ],
  ]);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const { result } = renderHook(
    () => useThreadList({ mailboxId: "mbox-inbox", pageSize: 3 }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    },
  );
  await waitFor(() => expect(result.current.isSuccess).toBe(true));
  const rows = result.current.data?.pages[0]?.rows ?? [];
  expect(rows.map((r) => [r.subject, r.email_id, r.thread_id])).toEqual([
    ["D", "m4", "t4"],
    ["B", "m2", "t2"],
  ]);

  await act(() => result.current.fetchNextPage());
  expect(rpcMock.mock.calls[1]?.[0][0]?.[1]).toMatchObject({ position: 3 });
});
