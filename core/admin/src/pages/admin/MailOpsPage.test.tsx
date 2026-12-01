/**
 * MailOpsPage node names, load errors, polling and queue actions. The node
 * list is paginated, so reading only its first page left every later node
 * shown as an id fragment.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import i18n from "@phpanel/core-shared/i18n";

const { mockMetrics, mockNodesList, mockQueueAction, mockLearn } = vi.hoisted(() => ({
  mockMetrics: vi.fn(),
  mockNodesList: vi.fn(),
  mockQueueAction: vi.fn(),
  mockLearn: vi.fn(),
}));

vi.mock("../../lib/api/admin", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api/admin")>()),
  fleet: { metrics: mockMetrics },
  mailOps: { queueAction: mockQueueAction, learn: mockLearn },
  nodes: { list: mockNodesList },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { toast } from "sonner";
import { MailOpsPage } from "./MailOpsPage";

const NODE_ID = "58ec2a36-7b15-4142-8f9c-494c858abf75";

function message(id: number) {
  return {
    id, node_id: NODE_ID, event_id: `m${id}`, metric_type: "mail_queue_message", metric_key: `Q${id}`,
    sampled_at: "2026-11-01T00:00:00Z", received_at: "2026-11-01T00:00:00Z",
    metadata: {
      queue_id: `Q${id}`, queue_name: "deferred", sender: `sender${id}@example.test`,
      recipients: ["rcpt@example.test"], message_size_bytes: "2048",
    },
  };
}

// The queue scan the API keeps answering with until a test replaces it.
let messages: ReturnType<typeof message>[] = [];

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderPage() {
  return render(<TooltipProvider><MailOpsPage /></TooltipProvider>);
}

function messageRow(queueID: string) {
  return screen.getByText(queueID, { selector: "code" }).closest("tr")!;
}

describe("MailOpsPage", () => {
  beforeEach(() => {
    mockMetrics.mockReset();
    mockNodesList.mockReset();
    mockQueueAction.mockReset();
    mockLearn.mockReset();
    vi.mocked(toast.success).mockReset();
    vi.mocked(toast.error).mockReset();
    messages = [];
    mockMetrics.mockImplementation((type: string) =>
      Promise.resolve({
        data: {
          metric_type: type,
          metrics: type === "mail_queue_metrics"
            ? [{
              id: 1, node_id: NODE_ID, event_id: "e1", metric_type: type, metric_key: "",
              sampled_at: "2026-11-01T00:00:00Z", received_at: "2026-11-01T00:00:00Z",
              metadata: { queue_total: "3" },
            }]
            : type === "mail_queue_message" ? messages : [],
        },
      }),
    );
    const firstPage = Array.from({ length: 25 }, (_, i) => ({ id: `node-${i}`, name: `mail${i}` }));
    mockNodesList.mockImplementation((page = 1) =>
      Promise.resolve({
        data: page === 1 ? firstPage : [{ id: NODE_ID, name: "mail-last" }],
        meta: { page, per_page: 25, total: 26 },
      }),
    );
  });

  it("names nodes beyond the first page of the node list", async () => {
    renderPage();

    expect(await screen.findByText("mail-last")).toBeInTheDocument();
    expect(screen.queryByText(NODE_ID.slice(0, 8))).not.toBeInTheDocument();
  });

  it("does not reload the node list on refresh", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("mail-last");
    const nodeCalls = mockNodesList.mock.calls.length;
    const metricCalls = mockMetrics.mock.calls.length;

    await user.click(screen.getByRole("button", { name: "Refresh" }));

    await waitFor(() => expect(mockMetrics.mock.calls.length).toBeGreaterThan(metricCalls));
    expect(mockNodesList.mock.calls.length).toBe(nodeCalls);
  });

  it("shows a failed first load with a retry instead of an empty queue", async () => {
    const user = userEvent.setup();
    const ok = mockMetrics.getMockImplementation()!;
    mockMetrics.mockRejectedValue(new Error("Internal error"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load mail queue data: Internal error");
    expect(screen.queryByText("No mail queue data yet")).not.toBeInTheDocument();

    mockMetrics.mockImplementation(ok);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("mail-last")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the tables and reports the error when a refresh fails", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("mail-last");

    mockMetrics.mockRejectedValue(new Error("Internal error"));
    await user.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load mail queue data: Internal error");
    expect(screen.getByText("mail-last")).toBeInTheDocument();
  });

  it("stays on the current page when a poll brings the same queue scan", async () => {
    const user = userEvent.setup();
    messages = Array.from({ length: 25 }, (_, i) => message(i + 1));
    const timers = vi.spyOn(window, "setInterval");
    renderPage();
    await screen.findAllByText("mail-last");

    const pager = (await screen.findByText(/Page 1 of 3/)).parentElement!.parentElement!;
    await user.click(within(pager).getByRole("button", { name: "Next page" }));
    expect(screen.getByText(/Page 2 of 3/)).toBeInTheDocument();

    const poll = timers.mock.calls.find((call) => call[1] === 15000)![0] as () => void;
    const calls = mockMetrics.mock.calls.length;
    messages = messages.map((m) => ({ ...m }));
    await act(async () => { poll(); });
    await waitFor(() => expect(mockMetrics.mock.calls.length).toBeGreaterThan(calls));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    expect(screen.getByText(/Page 2 of 3/)).toBeInTheDocument();
    timers.mockRestore();
  });

  it("names the message in the delete confirmation and drops the row once deleted", async () => {
    const user = userEvent.setup();
    messages = [message(1), message(2)];
    mockQueueAction.mockResolvedValue({ data: { success: true, message: "" } });
    renderPage();
    await screen.findAllByText("mail-last");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Delete" }));
    const confirm = await screen.findByRole("alertdialog");
    expect(confirm).toHaveTextContent("Q1");
    expect(confirm).toHaveTextContent("sender1@example.test");
    expect(confirm).toHaveTextContent("rcpt@example.test");
    expect(confirm).toHaveTextContent("mail-last");

    await user.click(within(confirm).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(mockQueueAction).toHaveBeenCalledWith(NODE_ID, "Q1", "delete"));
    await waitFor(() => expect(toast.success).toHaveBeenCalled());
    // The API still answers with the scan taken before the delete.
    await waitFor(() => expect(screen.queryByText("Q1", { selector: "code" })).not.toBeInTheDocument());
    expect(screen.getByText("Q2", { selector: "code" })).toBeInTheDocument();
  });

  it("marks a held message as updating until the next queue scan", async () => {
    const user = userEvent.setup();
    messages = [message(1), message(2)];
    mockQueueAction.mockResolvedValue({ data: { success: true, message: "" } });
    renderPage();
    await screen.findAllByText("mail-last");
    expect(screen.getByText(/Last queue scan/)).toHaveTextContent("about every five minutes");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Hold" }));

    expect(await within(messageRow("Q1")).findByText("Updating")).toBeInTheDocument();
    expect(within(messageRow("Q1")).queryByText("Deferred")).not.toBeInTheDocument();
    expect(within(messageRow("Q2")).getByText("Deferred")).toBeInTheDocument();
  });

  it("says in plain words that an action failed and keeps the server's reason below", async () => {
    const user = userEvent.setup();
    messages = [message(1)];
    mockQueueAction.mockRejectedValueOnce(
      Object.assign(new Error("mangled"), { code: "agent_dial_failed: connection refused" }),
    );
    mockQueueAction.mockResolvedValueOnce({ data: { success: false, message: "", stderr: "postsuper: Q1: no such message" } });
    renderPage();
    await screen.findAllByText("mail-last");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Hold" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not complete the mail action", { description: "connection refused" },
    ));

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Hold" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not complete the mail action", { description: "postsuper: Q1: no such message" },
    ));
    expect(within(messageRow("Q1")).getByText("Deferred")).toBeInTheDocument();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("keeps the delete confirmation open when the delete fails", async () => {
    const user = userEvent.setup();
    messages = [message(1)];
    mockQueueAction.mockRejectedValue(
      Object.assign(new Error("mangled"), { code: "rpc error: code = Unavailable desc = connection error" }),
    );
    renderPage();
    await screen.findAllByText("mail-last");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Delete" }));
    const confirm = await screen.findByRole("alertdialog");
    await user.click(within(confirm).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not complete the mail action", { description: "rpc error: code = Unavailable desc = connection error" },
    ));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Q1");
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" })).toBeEnabled();
  });

  it("says in plain words that learning failed", async () => {
    const user = userEvent.setup();
    messages = [message(1)];
    mockLearn.mockRejectedValue(
      Object.assign(new Error("mangled"), { code: "agent_dial_failed: connection refused" }),
    );
    renderPage();
    await screen.findAllByText("mail-last");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Learn as spam" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith(
      "Could not learn the message", { description: "connection refused" },
    ));
  });

  it("says the message was learned", async () => {
    const user = userEvent.setup();
    messages = [message(1)];
    mockLearn.mockResolvedValue({ data: { success: true, message: "" } });
    renderPage();
    await screen.findAllByText("mail-last");

    await user.click(within(messageRow("Q1")).getByRole("button", { name: "Learn as not spam" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Message learned"));
    expect(mockLearn).toHaveBeenCalledWith(NODE_ID, "Q1", "ham");
  });

  it("marks missing recipients and a missing size the same way", async () => {
    messages = [{ ...message(1), metadata: { ...message(1).metadata, recipients: [], message_size_bytes: "" } }];
    renderPage();
    await screen.findAllByText("mail-last");

    const cells = within(messageRow("Q1")).getAllByRole("cell");
    expect(cells[4]).toHaveTextContent(/^-$/);
    expect(cells[5]).toHaveTextContent(/^-$/);
  });

  it("says when the node list could not load and loads it on retry", async () => {
    const ok = mockNodesList.getMockImplementation()!;
    mockNodesList.mockReset();
    mockNodesList.mockRejectedValueOnce(new Error("Internal error"));
    const user = userEvent.setup();
    renderPage();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Could not load the node list");
    expect(screen.getByText(NODE_ID.slice(0, 8))).toBeInTheDocument();

    mockNodesList.mockImplementation(ok);
    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("mail-last")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says there is no data only after an empty answer", async () => {
    mockMetrics.mockResolvedValue({ data: { metric_type: "", metrics: [] } });
    renderPage();

    expect(await screen.findByText("No mail queue data yet")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Mail queue" })).toBeInTheDocument();
  });

  it("stays on the current page after a message on it is deleted", async () => {
    const user = userEvent.setup();
    messages = Array.from({ length: 25 }, (_, i) => message(i + 1));
    mockQueueAction.mockResolvedValue({ data: { success: true, message: "" } });
    renderPage();
    await screen.findAllByText("mail-last");

    const pager = (await screen.findByText(/Page 1 of 3/)).parentElement!.parentElement!;
    await user.click(within(pager).getByRole("button", { name: "Next page" }));
    await user.click(within(messageRow("Q11")).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.queryByText("Q11", { selector: "code" })).not.toBeInTheDocument());
    expect(screen.getByText(/Page 2 of 3/)).toBeInTheDocument();
  });

  it("shows sizes, queue names and times the way the rest of the panel does", async () => {
    const user = userEvent.setup();
    messages = [message(1), { ...message(2), metadata: { ...message(2).metadata, queue_name: "hold", message_size_bytes: "" } }];
    renderPage();
    await screen.findAllByText("mail-last");

    expect(within(messageRow("Q1")).getByText("2 KB")).toBeInTheDocument();
    expect(within(messageRow("Q1")).getByText("Deferred")).toBeInTheDocument();
    expect(within(messageRow("Q1")).getByText(formatDateTime("2026-11-01T00:00:00Z"))).toBeInTheDocument();
    // A scan that gave no size is not a message of zero bytes.
    expect(within(messageRow("Q2")).queryByText("0 B")).not.toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: "Queue" }));
    expect(await screen.findByRole("option", { name: "Hold" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "All queues" })).toBeInTheDocument();
  });

  it("says when the list holds only the newest messages", async () => {
    messages = Array.from({ length: 200 }, (_, i) => message(i + 1));
    renderPage();
    await screen.findAllByText("mail-last");

    expect(screen.getByText(/Only the newest queued messages are listed/)).toBeInTheDocument();
  });

  it("does not say the list is cut when every message fits", async () => {
    messages = [message(1)];
    renderPage();
    await screen.findAllByText("mail-last");

    expect(screen.queryByText(/Only the newest queued messages are listed/)).not.toBeInTheDocument();
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("translates every label and writes dates the Romanian way", async () => {
      await i18n.changeLanguage("ro");
      messages = [message(1)];
      renderPage();
      await screen.findAllByText("mail-last");

      expect(screen.getByRole("heading", { name: "Coada de mail" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Expeditor" })).toBeInTheDocument();
      expect(within(messageRow("Q1")).getByText("Amânate")).toBeInTheDocument();
      expect(within(messageRow("Q1")).getByText(formatDateTime("2026-11-01T00:00:00Z"))).toHaveTextContent("nov.");
      expect(rawKeys(["rcpt@example.test"])).toEqual([]);
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("mailOps.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
