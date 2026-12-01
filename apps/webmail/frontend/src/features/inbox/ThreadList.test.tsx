// Message-list header + search tests.
//
// The search box moved from the folder sidebar into the message-list
// header, so the search-submit behaviour is now exercised here. The header
// also owns a select-all checkbox and a filter funnel button, and the
// column carries a floating Compose action.
//
// The thread-data hooks are mocked so these tests focus on the header /
// chrome the column now owns, without racing the real rpc + infinite
// query across the shared search store.

import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";

const threadListMock = vi.hoisted(() => vi.fn());
const callMock = vi.hoisted(() => vi.fn());

vi.mock("./useInboxQuery", () => ({
  useThreadList: threadListMock,
  // FolderThreadList now reads the folder list to resolve the active
  // mailbox id; return the seeded inbox so the resolver is a no-op here.
  useFolderList: () => ({
    data: [
      { id: "mbox-inbox", name: "INBOX", role: "inbox", unread: 0, total: 1 },
    ],
  }),
}));

vi.mock("@/lib/rpc", () => ({
  call: (method: string, args?: unknown, id?: string) =>
    callMock(method, args, id),
  RpcError: class RpcError extends Error {
    method = "";
    detail = "";
  },
}));

import { searchLoader } from "@/app/router";
import { useSearch } from "@/features/search/useSearch";
import { useInbox } from "./inboxStore";
import { ThreadList } from "./ThreadList";

const THREAD_PAGE = {
  pages: [
    {
      rows: [
        {
          thread_id: "t-aa",
          email_id: "m:mbox-inbox:1:1",
          from: "a@x",
          subject: "hi",
          preview: "hello",
          received_at: "",
          flags: [],
        },
      ],
      total: 1,
      next: 1,
    },
  ],
};

function provider(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return <QueryClientProvider client={client}>{node}</QueryClientProvider>;
}

function renderThreadListRouter() {
  const router = createMemoryRouter(
    [
      { path: "/inbox", element: <ThreadList /> },
      {
        path: "/search",
        loader: searchLoader,
        element: <p>Search page</p>,
      },
    ],
    { initialEntries: ["/inbox"] },
  );
  render(provider(<RouterProvider router={router} />));
  return router;
}

function renderSearchThreadListRouter() {
  const router = createMemoryRouter(
    [
      {
        path: "/search",
        loader: searchLoader,
        element: <ThreadList />,
      },
    ],
    { initialEntries: ["/search?q=old"] },
  );
  render(provider(<RouterProvider router={router} />));
  return router;
}

beforeEach(() => {
  vi.clearAllMocks();
  callMock.mockReset();
  callMock.mockResolvedValue({ destroyed: [], not_destroyed: {} });
  useInbox.setState({
    currentMailboxId: "mbox-inbox",
    selectedThreadId: null,
    selectedEmailIds: [],
  });
  useSearch.getState().clear();
  threadListMock.mockReturnValue({
    data: THREAD_PAGE,
    fetchNextPage: vi.fn(),
    hasNextPage: false,
    isLoading: false,
    isError: false,
    isFetchingNextPage: false,
  });
});

describe("ThreadList header", () => {
  it("renders the search box and filter button, and no select-all until a row is ticked", () => {
    renderThreadListRouter();
    // Bulk selection is off-screen until at least one row is selected, so
    // the search row stays uncluttered.
    expect(
      screen.queryByRole("checkbox", { name: "Select all conversations" }),
    ).not.toBeInTheDocument();
    const searchbox = screen.getByRole("searchbox", { name: "Search mail" });
    expect(searchbox).toBeInTheDocument();
    // The search input is the keyboard-shortcut focus target.
    expect(searchbox).toHaveAttribute("id", "search-input");
    expect(
      screen.getByRole("button", { name: "Open filters" }),
    ).toBeInTheDocument();
  });

  it("submits the search query through the /search loader", async () => {
    const user = userEvent.setup();
    const router = renderThreadListRouter();

    await user.type(
      screen.getByRole("searchbox", { name: "Search mail" }),
      "invoice",
    );
    await user.keyboard("{Enter}");

    await screen.findByText("Search page");
    await waitFor(() => expect(useSearch.getState().text).toBe("invoice"));
    expect(router.state.location.pathname).toBe("/search");
    expect(router.state.location.search).toBe("?q=invoice");
  });

  it("opens the filter surface with the current search text", async () => {
    const user = userEvent.setup();
    const router = renderThreadListRouter();

    await user.type(
      screen.getByRole("searchbox", { name: "Search mail" }),
      "invoice",
    );
    await user.click(screen.getByRole("button", { name: "Open filters" }));

    await screen.findByText("Search page");
    expect(router.state.location.pathname).toBe("/search");
    expect(router.state.location.search).toBe("?q=invoice");
    expect(useSearch.getState().text).toBe("invoice");
  });

  it("updates the search URL when submitting from the search route", async () => {
    const user = userEvent.setup();
    const router = renderSearchThreadListRouter();
    const input = await screen.findByRole("searchbox", {
      name: "Search mail",
    });

    await waitFor(() => expect(input).toHaveValue("old"));
    await user.clear(input);
    await user.type(input, "updated term");
    await user.keyboard("{Enter}");

    await waitFor(() =>
      expect(router.state.location.search).toBe("?q=updated%20term"),
    );
    expect(useSearch.getState().text).toBe("updated term");
  });

  it("reflects external search store changes in the input", () => {
    renderThreadListRouter();
    const input = screen.getByRole("searchbox", {
      name: "Search mail",
    }) as HTMLInputElement;

    act(() => {
      useSearch.getState().setText("renewal");
    });

    expect(input.value).toBe("renewal");
  });

  it("renders a Compose floating action link", () => {
    renderThreadListRouter();
    expect(screen.getByRole("link", { name: "Compose" })).toHaveAttribute(
      "href",
      "/compose",
    );
  });

  it("keeps bottom padding so the Compose action does not cover the last row", () => {
    renderThreadListRouter();
    expect(screen.getByRole("region", { name: "Message list" })).toHaveClass(
      "pb-20",
    );
  });

  it("reveals a selection bar with select-all once a row is ticked", async () => {
    const user = userEvent.setup();
    renderThreadListRouter();

    await user.click(
      screen.getByRole("checkbox", { name: "Select message from a@x" }),
    );

    const selectAll = await screen.findByRole("checkbox", {
      name: "Select all conversations",
    });
    expect(selectAll).toBeChecked();
    expect(screen.getByText("1 selected")).toBeInTheDocument();
    expect(useInbox.getState().selectedEmailIds).toEqual(["m:mbox-inbox:1:1"]);
  });

  it("select-all in the selection bar clears only loaded rows", async () => {
    const user = userEvent.setup();
    useInbox.setState({
      selectedEmailIds: ["m:mbox-inbox:1:1", "m:other:1:99"],
    });
    renderThreadListRouter();

    const checkbox = screen.getByRole("checkbox", {
      name: "Select all conversations",
    });
    expect(checkbox).toBeChecked();
    await user.click(checkbox);

    expect(useInbox.getState().selectedEmailIds).toEqual(["m:other:1:99"]);
  });

  it("Clear empties the entire selection", async () => {
    const user = userEvent.setup();
    useInbox.setState({
      selectedEmailIds: ["m:mbox-inbox:1:1", "m:other:1:99"],
    });
    renderThreadListRouter();

    await user.click(screen.getByRole("button", { name: "Clear" }));

    expect(useInbox.getState().selectedEmailIds).toEqual([]);
  });

  it("clears only server-accepted ids after a bulk delete", async () => {
    const user = userEvent.setup();
    callMock.mockResolvedValue({
      destroyed: ["m:mbox-inbox:1:1"],
      not_destroyed: { "m:other:1:99": { type: "imapError" } },
    });
    useInbox.setState({
      selectedEmailIds: ["m:mbox-inbox:1:1", "m:other:1:99"],
    });
    renderThreadListRouter();

    await user.click(screen.getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/set",
        { destroy: ["m:mbox-inbox:1:1", "m:other:1:99"] },
        undefined,
      ),
    );
    await waitFor(() =>
      expect(useInbox.getState().selectedEmailIds).toEqual(["m:other:1:99"]),
    );
  });

  it("renders thread rows from the list hook", () => {
    renderThreadListRouter();
    expect(
      screen.getByRole("button", { name: "Open thread from a@x: hi" }),
    ).toBeInTheDocument();
  });

  it("shows loading before query errors or an empty folder", () => {
    threadListMock.mockReturnValue({
      data: { pages: [{ rows: [], total: 0, next: 0 }] },
      fetchNextPage: vi.fn(),
      hasNextPage: false,
      isLoading: true,
      isError: true,
      isFetchingNextPage: false,
    });

    renderThreadListRouter();

    expect(screen.getByText("Loading messages…")).toBeInTheDocument();
    expect(screen.queryByText("Couldn’t load messages")).not.toBeInTheDocument();
    expect(screen.queryByText("No messages")).not.toBeInTheDocument();
  });

  it("shows query errors before the empty-folder state", () => {
    threadListMock.mockReturnValue({
      data: { pages: [{ rows: [], total: 0, next: 0 }] },
      fetchNextPage: vi.fn(),
      hasNextPage: false,
      isLoading: false,
      isError: true,
      isFetchingNextPage: false,
    });

    renderThreadListRouter();

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Couldn’t load messages",
    );
    expect(screen.queryByText("No messages")).not.toBeInTheDocument();
  });

  it("disables Load more while the next page is already fetching", async () => {
    const user = userEvent.setup();
    const fetchNextPage = vi.fn();
    threadListMock.mockReturnValue({
      data: THREAD_PAGE,
      fetchNextPage,
      hasNextPage: true,
      isLoading: false,
      isError: false,
      isFetchingNextPage: true,
    });

    renderThreadListRouter();

    const button = screen.getByRole("button", { name: "Loading…" });
    expect(button).toBeDisabled();
    await user.click(button);
    expect(fetchNextPage).not.toHaveBeenCalled();
  });
});
