import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

const quickReplyMock = vi.hoisted(() => vi.fn());
const rpcMock = vi.hoisted(() => vi.fn<(calls: unknown) => Promise<unknown>>());
const callMock = vi.hoisted(() => vi.fn());

function emptyThreadResponses() {
  return [
    ["Thread/get", { list: [{ id: "thread-1", email_ids: [] }] }, "0"],
    ["Email/get", { list: [] }, "1"],
  ];
}

vi.mock("./QuickReply", () => ({
  QuickReply: (props: { onSent?: () => void }) => {
    quickReplyMock(props);
    return (
      <button type="button" onClick={props.onSent}>
        mock quick sent
      </button>
    );
  },
}));

vi.mock("@/lib/rpc", () => ({
  rpc: (calls: unknown) => rpcMock(calls),
  call: (method: string, args?: unknown, id?: string) =>
    callMock(method, args, id),
}));

vi.mock("@/lib/keyboard", () => ({
  keyboard: {
    register: vi.fn(() => vi.fn()),
  },
}));

vi.mock("./PgpBody", () => ({
  PgpBody: ({ text }: { text: string }) => (
    <pre data-testid="pgp-body">{text}</pre>
  ),
}));

vi.mock("./OpenpgpTrustBadge", () => ({ OpenpgpTrustBadge: () => null }));

import ThreadView from "./ThreadView";

function threadWithMessagesResponses() {
  return [
    ["Thread/get", { list: [{ id: "thread-1", email_ids: [] }] }, "0"],
    [
      "Email/get",
      {
        list: [
          {
            id: "m:mbox-inbox:42:1",
            from: "Alice <alice@example.org>",
            to: "me@example.net",
            subject: "Hello",
          },
          {
            id: "m:mbox-inbox:42:2",
            from: "Alice <alice@example.org>",
            to: "me@example.net",
            subject: "Re: Hello",
          },
        ],
      },
      "1",
    ],
  ];
}

function newQueryClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
}

function renderThreadView(client = newQueryClient()) {
  const invalidateSpy = vi.spyOn(client, "invalidateQueries");
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/inbox/mbox-inbox/thread-1"]}>
        <Routes>
          <Route path="/inbox/:mailbox/:threadId" element={<ThreadView />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, invalidateSpy };
}

function seedThreadListCache(
  client: QueryClient,
  emailId = "m:mbox-inbox:42:1",
) {
  client.setQueryData(["threadList", "mbox-inbox", 50], {
    pages: [
      {
        rows: [
          {
            thread_id: "thread-1",
            email_id: emailId,
            from: "Alice <alice@example.org>",
            subject: "Hello",
            preview: "Preview",
            received_at: "",
            flags: [],
          },
        ],
        total: 1,
        next: 1,
      },
    ],
    pageParams: [0],
  });
}

describe("ThreadView", () => {
  beforeEach(() => {
    quickReplyMock.mockClear();
    rpcMock.mockReset();
    callMock.mockReset();
    rpcMock.mockImplementation(async () => emptyThreadResponses());
    callMock.mockResolvedValue({
      updated: ["m:mbox-inbox:42:1", "m:mbox-inbox:42:2"],
      not_updated: {},
    });
  });

  it("requests the S/MIME and reply fields from Email/get", async () => {
    renderThreadView();

    await waitFor(() => expect(rpcMock).toHaveBeenCalled());
    const firstCall = rpcMock.mock.calls[0];
    const calls = (firstCall?.[0] ?? []) as Array<
      [string, Record<string, unknown>, string]
    >;
    const emailGet = calls.find(([method]) => method === "Email/get");
    expect(emailGet?.[1]).toMatchObject({
      properties: expect.arrayContaining([
        "mailbox_id",
        "uidvalidity",
        "uid",
        "message_id",
        "in_reply_to",
        "references",
        "reply_to",
      ]),
    });
  });

  it("renders the Email/get attachments as links to their download_url", async () => {
    rpcMock.mockImplementation(async () => [
      ["Thread/get", { list: [{ id: "thread-1", email_ids: [] }] }, "0"],
      [
        "Email/get",
        {
          list: [
            {
              id: "m:mbox-inbox:42:1",
              from: "Alice <alice@example.org>",
              to: "me@example.net",
              subject: "Invoice",
              body_text: "See attached.",
              attachments: [
                {
                  part_id: "2",
                  name: "invoice.pdf",
                  type: "application/pdf",
                  size: 2048,
                  download_url: "/api/attachment/mbox-inbox/42/1/2",
                },
              ],
            },
          ],
        },
        "1",
      ],
    ]);
    renderThreadView();

    const attachments = await screen.findByRole("list", {
      name: "Attachments",
    });
    const link = within(attachments).getByRole("link", { name: /invoice\.pdf/ });
    expect(link).toHaveAttribute("href", "/api/attachment/mbox-inbox/42/1/2");
    expect(link).toHaveAttribute("download", "invoice.pdf");
  });

  it("deletes every message in the open thread via Email/set destroy", async () => {
    rpcMock.mockImplementation(async () => threadWithMessagesResponses());
    callMock.mockImplementation(async (_method, args) => {
      if (args && typeof args === "object" && "destroy" in args) {
        return { destroyed: (args as { destroy: string[] }).destroy };
      }
      return { updated: [], not_updated: {} };
    });
    const user = userEvent.setup();
    renderThreadView();

    const deleteButton = await screen.findByRole("button", { name: "Delete" });
    await user.click(deleteButton);

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/set",
        { destroy: ["m:mbox-inbox:42:1", "m:mbox-inbox:42:2"] },
        undefined,
      ),
    );
  });

  it("keeps the thread open when delete is rejected", async () => {
    rpcMock.mockImplementation(async () => threadWithMessagesResponses());
    callMock.mockImplementation(async (_method, args) => {
      if (args && typeof args === "object" && "destroy" in args) {
        return {
          destroyed: [],
          not_destroyed: { "m:mbox-inbox:42:1": { type: "imapError" } },
        };
      }
      return {
        updated: ["m:mbox-inbox:42:1", "m:mbox-inbox:42:2"],
        not_updated: {},
      };
    });
    const user = userEvent.setup();
    renderThreadView();

    const deleteButton = await screen.findByRole("button", { name: "Delete" });
    await user.click(deleteButton);

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/set",
        { destroy: ["m:mbox-inbox:42:1", "m:mbox-inbox:42:2"] },
        undefined,
      ),
    );
    expect(screen.getByRole("button", { name: "Delete" })).toBeInTheDocument();
  });

  it("moves the open thread to a chosen folder via a mailbox_ids patch", async () => {
    rpcMock.mockImplementation(async (calls) => {
      const list = calls as Array<[string, unknown, string]>;
      if (list.some(([method]) => method === "Mailbox/get")) {
        return [
          [
            "Mailbox/get",
            {
              list: [
                { id: "mbox-inbox", name: "INBOX", role: "inbox", unread: 0, total: 2 },
                { id: "mbox-work", name: "Work", role: "", unread: 0, total: 0 },
              ],
            },
            "0",
          ],
        ];
      }
      return threadWithMessagesResponses();
    });
    callMock.mockImplementation(async (_method, args) => {
      if (args && typeof args === "object" && "update" in args) {
        return { updated: Object.keys((args as { update: object }).update) };
      }
      return { updated: [], not_updated: {} };
    });
    const user = userEvent.setup();
    renderThreadView();

    await user.click(
      await screen.findByRole("button", { name: "Move to folder" }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Work" }));

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/set",
        {
          update: {
            "m:mbox-inbox:42:1": { mailbox_ids: "mbox-work" },
            "m:mbox-inbox:42:2": { mailbox_ids: "mbox-work" },
          },
        },
        undefined,
      ),
    );
  });

  it("invalidates the open thread after QuickReply sends", async () => {
    rpcMock.mockImplementation(async () => threadWithMessagesResponses());
    const user = userEvent.setup();
    const { invalidateSpy } = renderThreadView();

    await screen.findByRole("button", { name: "mock quick sent" });
    expect(quickReplyMock).toHaveBeenLastCalledWith(
      expect.objectContaining({
        message: expect.objectContaining({ id: "m:mbox-inbox:42:2" }),
        threadId: "thread-1",
        onSent: expect.any(Function),
      }),
    );

    await user.click(screen.getByRole("button", { name: "mock quick sent" }));

    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: ["thread", "thread-1"],
      }),
    );
  });

  it("patches cached thread-list rows only for Email/set accepted ids", async () => {
    const emailId = "m:mbox-inbox:42:1";
    rpcMock.mockImplementation(async () => threadWithMessagesResponses());
    callMock.mockResolvedValueOnce({
      updated: [emailId, "m:mbox-inbox:42:2"],
      not_updated: {},
    });
    const client = newQueryClient();
    seedThreadListCache(client, emailId);

    renderThreadView(client);

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/set",
        {
          update: expect.objectContaining({
            [emailId]: { keywords: { "\\Seen": true } },
          }),
        },
        undefined,
      ),
    );
    await waitFor(() => {
      const cached = client.getQueryData<{
        pages: Array<{
          rows: Array<{
            email_id: string;
            subject: string;
            flags: string[];
          }>;
        }>;
        pageParams: unknown[];
      }>(["threadList", "mbox-inbox", 50]);
      expect(cached?.pages[0]?.rows[0]).toEqual(
        expect.objectContaining({
          email_id: emailId,
          subject: "Hello",
          flags: ["\\Seen"],
        }),
      );
      expect(cached?.pageParams).toEqual([0]);
    });
  });

  it("leaves cached unread flags alone when Email/set rejects the id", async () => {
    const emailId = "m:mbox-inbox:42:1";
    rpcMock.mockImplementation(async () => threadWithMessagesResponses());
    // Key on method: MessageView also fires Calendar/invite, so an
    // order-based once-mock would race it. Email/set rejects the id.
    callMock.mockImplementation(async (method: string) => {
      if (method === "Email/set") {
        return { updated: [], not_updated: { [emailId]: { type: "invalidId" } } };
      }
      return {};
    });
    const warnSpy = vi.spyOn(console, "warn").mockImplementation(() => {});
    const client = newQueryClient();
    seedThreadListCache(client, emailId);

    try {
      renderThreadView(client);

      await waitFor(() =>
        expect(warnSpy).toHaveBeenCalledWith("mark thread seen rejected", {
          [emailId]: { type: "invalidId" },
        }),
      );
      const cached = client.getQueryData<{
        pages: Array<{ rows: Array<{ flags: string[] }> }>;
        pageParams: unknown[];
      }>(["threadList", "mbox-inbox", 50]);
      expect(cached?.pages[0]?.rows[0]?.flags).toEqual([]);
      expect(cached?.pageParams).toEqual([0]);
    } finally {
      warnSpy.mockRestore();
    }
  });
});
