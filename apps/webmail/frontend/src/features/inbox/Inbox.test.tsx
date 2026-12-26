// Inbox feature test.
//
// Mocks `@/lib/rpc` so the test never touches `fetch`. The mock inspects
// the first method name in the batch: a `Mailbox/get` call returns the
// folder list, anything else returns the `Email/query` + `Email/get` pair.
// We render the full Inbox under a MemoryRouter so the route-driven
// `useParams` hook in ThreadList works, then assert that the sidebar label
// "Inbox" and the seeded thread subject "hi" both appear in the DOM.
//
// React Router ships `MemoryRouter`, `Routes`, and `Route` from the
// `react-router` package; there is no `react-router-dom` peer.

import { beforeEach, describe, it, expect, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Routes, Route } from "react-router";

const callMock = vi.hoisted(() => vi.fn());

vi.mock("@/lib/rpc", () => ({
  call: callMock,
  RpcError: class extends Error {},
  rpc: vi.fn(async (calls: Array<[string, Record<string, unknown>, string]>) => {
    if (calls[0]?.[0] === "Mailbox/get") {
      return [
        [
          "Mailbox/get",
          {
            list: [
              {
                id: "mbox-real-inbox",
                name: "INBOX",
                role: "inbox",
                unread: 1,
                total: 5,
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
        { ids: ["m:mbox-inbox:1:1"], thread_ids: ["t-aa"], total: 1 },
        "0",
      ],
      [
        "Email/get",
        {
          list: [
            {
              id: "m:mbox-inbox:1:1",
              from: "a@x",
              subject: "hi",
              preview: "hello",
              received_at: "",
              flags: [],
            },
          ],
        },
        "1",
      ],
    ];
  }),
  ref: (n: string, ...p: string[]) =>
    `#${n}${p.length > 0 ? "/" + p.join("/") : ""}`,
}));

vi.mock("@/features/message/ThreadView", () => ({
  default: () => <div data-testid="thread-pane">Thread pane</div>,
}));

// Compose is heavy (editor + crypto); stub it so this test exercises the
// reading-pane routing decision, not the composer internals.
vi.mock("@/features/compose/Compose", () => ({
  default: () => <div data-testid="compose-pane">Compose pane</div>,
}));

// jsdom ships no EventSource. The live-state hook opens one, so the
// suite needs a stand-in that records what was opened.
class FakeEventSource {
  static instances: FakeEventSource[] = [];
  url: string;
  closed = false;
  constructor(url: string) {
    this.url = url;
    FakeEventSource.instances.push(this);
  }
  addEventListener() {}
  close() {
    this.closed = true;
  }
}

beforeEach(() => {
  useInbox.setState({
    currentMailboxId: "mbox-inbox",
    selectedThreadId: null,
    selectedEmailIds: [],
  });
  callMock.mockReset();
  callMock.mockResolvedValue({
    token: "tok-1",
    expires_at: new Date(Date.now() + 120_000).toISOString(),
  });
  FakeEventSource.instances = [];
  // @ts-expect-error — swap the global for the fake.
  global.EventSource = FakeEventSource;
});

import Inbox from "./Inbox";
import { useInbox } from "./inboxStore";

function renderInbox(
  initialEntry: string | { pathname: string; state: unknown } = "/inbox",
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path="/inbox" element={<Inbox />} />
          <Route path="/inbox/:mailbox" element={<Inbox />} />
          <Route path="/inbox/:mailbox/:threadId" element={<Inbox />} />
          <Route path="/compose" element={<Inbox />} />
          <Route path="/compose/:draftId" element={<Inbox />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("Inbox", () => {
  // Regression: useLiveMailboxState shipped fully written and fully
  // tested but was never imported by a component, so nothing in the app
  // ever opened the SSE stream and new mail only appeared on a manual
  // page reload. Inbox is the screen that owns the mailbox, so it is
  // where the stream belongs.
  it("waits for the real folder id before opening the live stream", async () => {
    renderInbox("/inbox");

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith("EventStreamToken/create", {
        mailbox_id: "mbox-real-inbox",
      }),
    );
    expect(callMock).not.toHaveBeenCalledWith("EventStreamToken/create", {
      mailbox_id: "mbox-inbox",
    });
    await waitFor(() =>
      expect(FakeEventSource.instances).not.toHaveLength(0),
    );
    expect(FakeEventSource.instances[0]?.url).toContain(
      "/api/events?stream_token=tok-1",
    );
  });

  it("renders folders and one thread row", async () => {
    renderInbox();
    await waitFor(() =>
      expect(screen.getByText("Inbox")).toBeInTheDocument(),
    );
    expect(await screen.findByText("hi")).toBeInTheDocument();
  });

  it("mounts the reading pane for a thread route and closes it on folder change", async () => {
    const user = userEvent.setup();

    renderInbox("/inbox/mbox-real-inbox/t-aa");

    expect(await screen.findByTestId("thread-pane")).toBeInTheDocument();
    expect(
      await screen.findByRole("button", {
        name: "Open thread from a@x: hi",
      }),
    ).toHaveAttribute("aria-current", "true");

    await user.click(screen.getByRole("button", { name: /^Inbox/ }));

    await waitFor(() =>
      expect(screen.queryByTestId("thread-pane")).not.toBeInTheDocument(),
    );
  });

  it("renders the composer in the reading pane with folders still visible", async () => {
    renderInbox("/compose");

    // Composer occupies region 4...
    expect(await screen.findByTestId("compose-pane")).toBeInTheDocument();
    // ...and the folder column stays mounted beside it (not a takeover).
    expect(await screen.findByText("Inbox")).toBeInTheDocument();
    // The reading pane is labelled for the compose context.
    expect(
      screen.getByRole("region", { name: "Compose" }),
    ).toBeInTheDocument();
    // No empty-state / thread pane while composing.
    expect(screen.queryByTestId("thread-pane")).not.toBeInTheDocument();
  });

  it("shows once that the copy of a sent message is missing", async () => {
    renderInbox({ pathname: "/inbox", state: { sentCopyMissing: true } });
    expect(screen.getByRole("status")).toHaveTextContent(/was sent.*not saved/i);
    await userEvent.click(await screen.findByRole("button", { name: /^Inbox/ }));
    expect(screen.queryByText(/was sent.*not saved/i)).toBeNull();
  });

  it("keeps the composer open when selecting a folder while composing", async () => {
    const user = userEvent.setup();

    renderInbox("/compose");

    expect(await screen.findByTestId("compose-pane")).toBeInTheDocument();

    await user.click(await screen.findByRole("button", { name: /^Inbox/ }));

    expect(screen.getByTestId("compose-pane")).toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: "Compose" }),
    ).toBeInTheDocument();
  });
});
