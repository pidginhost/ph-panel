import { describe, it, expect, beforeEach, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useParams } from "react-router";
import type { ReactNode } from "react";

const rpcMocks = vi.hoisted(() => ({
  call: vi.fn(),
  rpc: vi.fn(),
}));

vi.mock("@/lib/rpc", () => ({
  call: rpcMocks.call,
  rpc: rpcMocks.rpc,
  ref: (n: string, ...p: string[]) =>
    `#${n}${p.length > 0 ? "/" + p.join("/") : ""}`,
}));

import { useInbox } from "@/features/inbox/inboxStore";
import {
  mailboxIDFromRouteParam,
  threadIDFromRouteParam,
} from "@/lib/mailboxRoutes";
import { useSearch } from "./useSearch";
import Search from "./Search";

type RpcCall = [string, Record<string, unknown>, string];

function renderWithProviders(node: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/search"]}>
        <Routes>
          <Route path="/search" element={node} />
          <Route path="/inbox/:mailbox/:threadId" element={<OpenedThread />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function OpenedThread() {
  const { mailbox, threadId } = useParams();
  return (
    <p>
      Opened {mailboxIDFromRouteParam(mailbox)} {threadIDFromRouteParam(threadId)}
    </p>
  );
}

function emailQueryBatches(): RpcCall[][] {
  return rpcMocks.rpc.mock.calls
    .map(([calls]) => calls as RpcCall[])
    .filter((calls) => calls[0]?.[0] === "Email/query");
}

beforeEach(() => {
  vi.clearAllMocks();
  useInbox.setState({
    currentMailboxId: "mbox-inbox",
    selectedThreadId: null,
    selectedEmailIds: [],
  });
  useSearch.getState().clear();
  rpcMocks.call.mockResolvedValue({ list: [] });
  rpcMocks.rpc.mockImplementation(async (calls: RpcCall[]) => {
    if (calls[0]?.[0] === "Mailbox/get") {
      return [
        [
          "Mailbox/get",
          {
            list: [
              {
                id: "mbox-inbox",
                name: "INBOX",
                role: "inbox",
                unread: 0,
                total: 1,
              },
              {
                id: "mbox-sent",
                name: "Sent",
                role: "sent",
                unread: 0,
                total: 1,
              },
            ],
          },
          "0",
        ],
      ];
    }
    return [
      [
        "Email/query",
        { ids: ["m:mbox-inbox:7:41"], thread_ids: ["t-aa"], total: 1 },
        "0",
      ],
      [
        "Email/get",
        {
          list: [
            {
              id: "m:mbox-inbox:7:41",
              thread_id: "t-aa",
              from: "billing@example.com",
              subject: "Invoice",
              preview: "Due soon",
              received_at: "2026-05-23T10:00:00Z",
              flags: ["\\Seen"],
            },
          ],
        },
        "1",
      ],
    ];
  });
});

describe("Search", () => {
  it("uses the sidebar as the single free-text search input", () => {
    useSearch.getState().setText("invoice");

    renderWithProviders(<Search />);

    const inputs = screen.getAllByRole("searchbox", { name: "Search mail" });
    expect(inputs).toHaveLength(1);
    expect(inputs[0]).toHaveValue("invoice");
    expect(inputs[0]).toHaveAttribute("id", "search-input");
  });

  it("renders ThreadList in search mode and opens results in the thread view", async () => {
    const user = userEvent.setup();
    useSearch.getState().setText("invoice");

    renderWithProviders(<Search />);

    await screen.findByText("Invoice");
    const firstQuery = emailQueryBatches()[0]?.[0]?.[1];
    expect(firstQuery).toMatchObject({
      collapse_threads: true,
      filter: {
        in_mailbox: "mbox-inbox",
        operator: "OR",
      },
    });

    expect(
      screen.getByRole("button", {
        name: "Open thread from billing@example.com: Invoice",
      }),
    ).not.toHaveAttribute("aria-current");

    await user.click(screen.getByText("Invoice"));

    expect(
      await screen.findByText("Opened mbox-inbox t-aa"),
    ).toBeInTheDocument();
  });

  it("uses the search store, not the inbox store, for folder selection", async () => {
    const user = userEvent.setup();
    useSearch.getState().setText("invoice");

    renderWithProviders(<Search />);

    await screen.findByText("Invoice");
    await user.click(await screen.findByRole("button", { name: "Sent" }));

    await waitFor(() => {
      expect(
        emailQueryBatches().some(
          (batch) =>
            (batch[0]?.[1].filter as { in_mailbox?: string }).in_mailbox ===
            "mbox-sent",
        ),
      ).toBe(true);
    });
    expect(useSearch.getState().mailboxId).toBe("mbox-sent");
    expect(useInbox.getState().currentMailboxId).toBe("mbox-inbox");
  });
});
