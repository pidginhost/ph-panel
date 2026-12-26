import { afterEach, describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query";
import { MemoryRouter, useLocation } from "react-router";

const callMock = vi.fn();
const editorPropsMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {
    public readonly method: string;
    public readonly detail: string;
    constructor(method: string, detail: string) {
      super(`${method}: ${detail}`);
      this.name = "RpcError";
      this.method = method;
      this.detail = detail;
    }
  },
}));

// Stub the heavy TipTap editor with a plain textarea that drives the
// same onChange(html, text) contract.
vi.mock("@/features/compose/Editor", () => ({
  Editor: (props: {
    html: string;
    autoFocus?: boolean;
    onChange: (html: string, text: string) => void;
  }) => {
    editorPropsMock(props);
    return (
      <textarea
        aria-label="reply body"
        autoFocus={props.autoFocus}
        onChange={(e) =>
          props.onChange(`<p>${e.target.value}</p>`, e.target.value)
        }
      />
    );
  },
}));

import { QuickReply } from "./QuickReply";
import type { MessageData } from "./MessageView";

function message(overrides: Partial<MessageData> = {}): MessageData {
  return {
    id: "m1",
    from: "Alice <alice@example.org>",
    to: ["me@example.net"],
    subject: "Hello",
    message_id: "<m1@example.org>",
    references: "<m0@example.org>",
    ...overrides,
  };
}

function Where() {
  const location = useLocation();
  const started = useQueryClient().getQueryData(["startedReply", location.state?.replyKey]);
  return <>
    <div data-testid="location">{JSON.stringify(location)}</div>
    <div data-testid="started">{JSON.stringify(started)}</div>
  </>;
}

function renderQuickReply(
  msg: MessageData,
  props: { onSent?: () => void } = {},
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <QuickReply message={msg} threadId="t-1" onSent={props.onSent} />
        <Where />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function emailSendPayload(): Record<string, unknown> | undefined {
  const sendCall = callMock.mock.calls.find(
    ([method]) => method === "Email/send",
  );
  return sendCall?.[1] as Record<string, unknown> | undefined;
}

describe("QuickReply", () => {
  afterEach(() => { vi.unstubAllGlobals(); });

  beforeEach(() => {
    callMock.mockReset();
    editorPropsMock.mockClear();
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") {
        return Promise.resolve({
          list: [
            {
              id: "id-1",
              display_name: "Me",
              from_email: "me@example.net",
              is_default: true,
            },
          ],
        });
      }
      return Promise.resolve({});
    });
  });

  it("mounts the editor only after expand and focuses it", async () => {
    const user = userEvent.setup();
    renderQuickReply(message());

    expect(editorPropsMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: /reply to/i }));

    const body = await screen.findByLabelText("reply body");
    await waitFor(() => expect(body).toHaveFocus());
    expect(editorPropsMock).toHaveBeenCalledWith(
      expect.objectContaining({ autoFocus: true, html: "" }),
    );
  });

  it.each([true, false])("hands the started reply over with randomUUID available: %s", async (hasUUID) => {
    if (!hasUUID) {
      vi.stubGlobal("crypto", { getRandomValues: crypto.getRandomValues.bind(crypto) });
    }
    const user = userEvent.setup();
    renderQuickReply(message());
    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "thanks");
    await user.click(screen.getByRole("button", { name: /open in composer/i }));
    expect(JSON.parse(screen.getByTestId("location").textContent!)).toMatchObject(
      {
        pathname: "/compose",
        search: "?reply=t-1",
        state: { replyKey: expect.any(String) },
      },
    );
    expect(screen.getByTestId("location")).not.toHaveTextContent("thanks");
    expect(JSON.parse(screen.getByTestId("started").textContent!)).toEqual({
      bodyHtml: "<p>thanks</p>", bodyText: "thanks", cc: [], bcc: [],
    });
  });

  it("sends a reply with threading headers and a Re: subject", async () => {
    const user = userEvent.setup();
    renderQuickReply(message());

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "thanks");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    await waitFor(() => expect(emailSendPayload()).toBeDefined());
    expect(emailSendPayload()).toMatchObject({
      to: ["alice@example.org"],
      subject: "Re: Hello",
      in_reply_to: "<m1@example.org>",
      references: ["<m0@example.org>", "<m1@example.org>"],
      body_text: "thanks",
    });
    expect(emailSendPayload()).not.toHaveProperty("thread_refs");
  });

  it("uses Reply-To before From and handles comma-joined display names", async () => {
    const user = userEvent.setup();
    renderQuickReply(
      message({
        from: "Fallback <fallback@example.org>",
        reply_to: "Doe, Jane <jane@example.org>, Alice <alice@example.org>",
      }),
    );

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "ok");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    await waitFor(() => expect(emailSendPayload()).toBeDefined());
    expect(emailSendPayload()).toMatchObject({
      to: ["jane@example.org"],
    });
  });

  it("omits the replied-to id when the source message has no Message-ID", async () => {
    const user = userEvent.setup();
    renderQuickReply(
      message({
        message_id: undefined,
        references: ["<m0@example.org>"],
      }),
    );

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "ok");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    await waitFor(() => expect(emailSendPayload()).toBeDefined());
    expect(emailSendPayload()).toMatchObject({
      in_reply_to: "",
      references: ["<m0@example.org>"],
    });
    expect(emailSendPayload()).not.toEqual(
      expect.objectContaining({
        references: expect.arrayContaining([
          expect.stringContaining("undefined"),
        ]),
      }),
    );
  });

  it("does not duplicate an existing Re: prefix", async () => {
    const user = userEvent.setup();
    renderQuickReply(message({ subject: "Re: Hello" }));

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "ok");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Email/send",
        expect.objectContaining({ subject: "Re: Hello" }),
      ),
    );
  });

  it("refuses to send an empty body", async () => {
    const user = userEvent.setup();
    renderQuickReply(message());

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.click(screen.getByRole("button", { name: /^send/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /write a message/i,
    );
    expect(callMock).not.toHaveBeenCalledWith("Email/send", expect.anything());
  });

  it("requires a configured identity before sending", async () => {
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") return Promise.resolve({ list: [] });
      return Promise.resolve({});
    });
    const user = userEvent.setup();
    renderQuickReply(message());

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "ok");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      /configure a sender identity/i,
    );
    expect(callMock).not.toHaveBeenCalledWith("Email/send", expect.anything());
  });

  it("calls onSent after a successful send", async () => {
    const user = userEvent.setup();
    const onSent = vi.fn();
    renderQuickReply(message(), { onSent });

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "ok");
    await user.click(screen.getByRole("button", { name: /^send/i }));

    await waitFor(() => expect(onSent).toHaveBeenCalledTimes(1));
  });

  it("says when the copy in Sent is missing", async () => {
    callMock.mockImplementation(async (method: string) =>
      method === "Identity/get"
        ? { list: [{ id: "id-1", from_email: "me@example.net", is_default: true }] }
        : { sent_at: 1, email_id: "", sent_copy_saved: false },
    );
    renderQuickReply(message());
    await userEvent.click(screen.getByRole("button", { name: /reply/i }));
    await userEvent.type(await screen.findByLabelText("reply body"), "ok");
    await userEvent.click(screen.getByRole("button", { name: /^send$/i }));
    expect(await screen.findByRole("status")).toHaveTextContent(/was sent.*not saved/i);
  });

  it("collapses without sending on Escape", async () => {
    const user = userEvent.setup();
    renderQuickReply(message());

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.type(screen.getByLabelText("reply body"), "draft{Escape}");

    await waitFor(() =>
      expect(screen.queryByLabelText("reply body")).not.toBeInTheDocument(),
    );
    expect(callMock).not.toHaveBeenCalledWith("Email/send", expect.anything());
  });

  it("handles Escape without bubbling to parent shortcuts", async () => {
    const user = userEvent.setup();
    const parentKeyDown = vi.fn();
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <div onKeyDown={parentKeyDown}>
            <QuickReply message={message()} threadId="t-1" />
          </div>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await user.click(screen.getByRole("button", { name: /open in composer/i }));
    await user.keyboard("{Escape}");

    await waitFor(() =>
      expect(screen.queryByLabelText("reply body")).not.toBeInTheDocument(),
    );
    expect(parentKeyDown).not.toHaveBeenCalled();
  });

  it("sends on the modifier shortcut from the autofocused editor", async () => {
    const user = userEvent.setup();
    renderQuickReply(message());

    await user.click(screen.getByRole("button", { name: /reply to/i }));
    await waitFor(() =>
      expect(screen.getByLabelText("reply body")).toHaveFocus(),
    );
    await user.keyboard("keyboard body");
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() => expect(emailSendPayload()).toBeDefined());
    expect(emailSendPayload()).toMatchObject({ body_text: "keyboard body" });
  });
});
