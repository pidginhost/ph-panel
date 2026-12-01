// Folder-column tests.
//
// The Sidebar no longer owns the search box or a Compose button (those
// moved to the message-list header and a floating action button in
// ThreadList). These tests cover what the folder column now renders: an
// account header derived from the signed-in owner email, the folder list
// with role-tinted icons, and the "unread / total" vs total-only counts.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode } from "react";
import { createMemoryRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { beforeEach, describe, expect, it, vi } from "vitest";

const rpcMock = vi.hoisted(() => vi.fn());
const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  rpc: rpcMock,
  call: callMock,
  ref: (callId: string, ...path: string[]) =>
    `#${callId}${path.length > 0 ? "/" + path.join("/") : ""}`,
  RpcError: class RpcError extends Error {},
}));

import { useAuth } from "@/features/auth/authStore";
import { useInbox } from "./inboxStore";
import { Sidebar } from "./Sidebar";

function providers(node: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return <QueryClientProvider client={qc}>{node}</QueryClientProvider>;
}

function renderSidebar() {
  const router = createMemoryRouter(
    [{ path: "/inbox", element: <Sidebar /> }],
    { initialEntries: ["/inbox"] },
  );
  render(providers(<RouterProvider router={router} />));
  return router;
}

beforeEach(() => {
  vi.clearAllMocks();
  useInbox.setState({
    currentMailboxId: "mbox-inbox",
    selectedThreadId: null,
    selectedEmailIds: [],
  });
  useAuth.setState({ ownerEmail: "jane.doe@example.com" });
  // Default: no collapsed folders persisted, Pref/set is a no-op.
  callMock.mockImplementation((method: string) => {
    if (method === "Pref/get") return Promise.resolve({ values: {} });
    return Promise.resolve({});
  });
  rpcMock.mockResolvedValue([
    [
      "Mailbox/get",
      {
        list: [
          { id: "mbox-inbox", name: "INBOX", role: "inbox", unread: 3, total: 10 },
          { id: "mbox-sent", name: "Sent", role: "sent", unread: 0, total: 5 },
        ],
      },
      "0",
    ],
  ]);
});

describe("Sidebar", () => {
  it("renders the account header from the signed-in owner email", async () => {
    renderSidebar();
    expect(await screen.findByText("jane.doe@example.com")).toBeInTheDocument();
    expect(screen.getByText("jane.doe")).toBeInTheDocument();
  });

  it("shows unread / total when there are unread, total only otherwise", async () => {
    renderSidebar();
    // The count badge can render a frame after the folder button under
    // CI load, so the badge assertions must await too (findBy*, a
    // bounded waitFor) — a bare getBy* here was a CI flake.
    const inbox = await screen.findByRole("button", { name: /Inbox/ });
    expect(await within(inbox).findByText("3 / 10")).toBeInTheDocument();

    const sent = screen.getByRole("button", { name: /Sent/ });
    expect(await within(sent).findByText("5")).toBeInTheDocument();
  });

  it("does not render a search box or a Compose link", async () => {
    renderSidebar();
    await screen.findByRole("button", { name: /Inbox/ });
    expect(
      screen.queryByRole("searchbox", { name: "Search mail" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: "Compose" }),
    ).not.toBeInTheDocument();
  });

  it("marks the active folder with aria-current", async () => {
    renderSidebar();
    const inbox = await screen.findByRole("button", { name: /Inbox/ });
    expect(inbox).toHaveAttribute("aria-current", "true");
  });
});

describe("Sidebar folder tree", () => {
  beforeEach(() => {
    rpcMock.mockResolvedValue([
      [
        "Mailbox/get",
        {
          list: [
            { id: "mbox-inbox", name: "INBOX", role: "inbox", unread: 0, total: 1 },
            { id: "mbox-p2026", name: "Projects/2026", unread: 1, total: 5 },
          ],
        },
        "0",
      ],
    ]);
  });

  it("nests a custom folder under its synthetic parent", async () => {
    renderSidebar();
    const parent = await screen.findByRole("button", { name: "Projects" });
    expect(parent).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "2026" })).toBeInTheDocument();
  });

  it("collapses and expands a branch when the parent toggle is clicked", async () => {
    const user = userEvent.setup();
    renderSidebar();
    const parent = await screen.findByRole("button", { name: "Projects" });
    expect(parent).toHaveAttribute("aria-expanded", "true");

    await user.click(parent);
    expect(parent).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "2026" })).not.toBeInTheDocument();

    await user.click(parent);
    expect(screen.getByRole("button", { name: "2026" })).toBeInTheDocument();
  });

  it("seeds collapse state from persisted Pref so a branch starts collapsed", async () => {
    callMock.mockImplementation((method: string) => {
      if (method === "Pref/get") {
        return Promise.resolve({
          values: { "inbox.collapsed_folders": '["Projects"]' },
        });
      }
      return Promise.resolve({});
    });
    renderSidebar();
    const parent = await screen.findByRole("button", { name: "Projects" });
    expect(parent).toHaveAttribute("aria-expanded", "false");
    expect(
      screen.queryByRole("button", { name: "2026" }),
    ).not.toBeInTheDocument();
  });

  it("persists a collapse toggle to Pref", async () => {
    const user = userEvent.setup();
    renderSidebar();
    const parent = await screen.findByRole("button", { name: "Projects" });
    await user.click(parent);

    expect(callMock).toHaveBeenCalledWith(
      "Pref/set",
      expect.objectContaining({
        values: { "inbox.collapsed_folders": '["Projects"]' },
      }),
    );
  });

  it("keeps selectable branch parents selectable and collapsible", async () => {
    const user = userEvent.setup();
    rpcMock.mockResolvedValue([
      [
        "Mailbox/get",
        {
          list: [
            { id: "mbox-inbox", name: "INBOX", role: "inbox", unread: 0, total: 1 },
            { id: "mbox-projects", name: "Projects", role: "", unread: 0, total: 2 },
            { id: "mbox-p2026", name: "Projects/2026", role: "", unread: 1, total: 5 },
          ],
        },
        "0",
      ],
    ]);

    renderSidebar();
    const parent = await screen.findByRole("button", { name: "Projects" });
    const toggle = screen.getByRole("button", { name: "Collapse Projects" });

    await user.click(parent);
    expect(useInbox.getState().currentMailboxId).toBe("mbox-projects");
    expect(screen.getByRole("button", { name: "2026" })).toBeInTheDocument();

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "2026" })).not.toBeInTheDocument();
  });
});
