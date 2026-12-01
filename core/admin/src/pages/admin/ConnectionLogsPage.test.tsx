/**
 * ConnectionLogsPage. The date bounds must cover the whole local day, a
 * failed load must say so, and the summary counts must not take the rows
 * down with them.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList, mockStats } = vi.hoisted(() => ({ mockList: vi.fn(), mockStats: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({
  connectionLogs: { list: mockList, stats: mockStats },
}));

import { ConnectionLogsPage } from "./ConnectionLogsPage";

const LOG = {
  id: "c1", level: "error", node_name: "web1", target: "agent", method: "POST", path: "/v1/apply",
  status: 502, duration_ms: 41, message: "agent unreachable", created_at: "2026-11-25T10:00:00Z",
};

const lastParams = () => mockList.mock.calls[mockList.mock.calls.length - 1][0];

describe("ConnectionLogsPage", () => {
  beforeEach(() => {
    mockList.mockReset();
    mockStats.mockReset();
    mockList.mockResolvedValue({ data: [LOG], meta: { page: 1, per_page: 25, total: 60 } });
    mockStats.mockResolvedValue({ data: { total: 9, success: 5, warning: 1, errors: 3 } });
  });

  it("searches the whole local day for both date bounds", async () => {
    render(<ConnectionLogsPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-25" } });
    fireEvent.change(screen.getByLabelText("Until"), { target: { value: "2026-11-25" } });

    await waitFor(() => expect(lastParams().until).toBe(new Date(2026, 10, 25, 23, 59, 59).toISOString().replace(".000Z", ".999999Z")));
    expect(lastParams().since).toBe(new Date(2026, 10, 25).toISOString());
  });

  it("shows a failed load with a retry instead of loading forever", async () => {
    mockList.mockReset();
    mockList.mockRejectedValueOnce(new Error("Could not load the connection logs"));
    mockList.mockResolvedValue({ data: [LOG], meta: { page: 1, per_page: 25, total: 1 } });
    const user = userEvent.setup();
    render(<ConnectionLogsPage />);

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Could not load the connection logs");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    expect(screen.queryByText(/No connection logs yet/)).not.toBeInTheDocument();

    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("agent unreachable")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the rows when only the summary counts fail", async () => {
    mockStats.mockRejectedValue(new Error("stats down"));
    render(<ConnectionLogsPage />);

    expect(await screen.findByText("agent unreachable")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // No counts are better than a made-up "0 errors".
    expect(screen.queryByText("errors")).not.toBeInTheDocument();
  });

  it("keeps the latest counts when the previous summary arrives late", async () => {
    let finish!: (result: { data: { errors: number } }) => void;
    mockStats.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    render(<ConnectionLogsPage />);
    await screen.findByText("agent unreachable");
    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-25" } });
    expect((await screen.findByText("errors")).parentElement).toHaveTextContent("3");
    await act(async () => finish({ data: { errors: 2 } }));
    expect(screen.getByText("errors").parentElement).toHaveTextContent("3");
  });

  it("labels the filters, the pager buttons and the level of each row", async () => {
    render(<ConnectionLogsPage />);

    const row = (await screen.findByText("agent unreachable")).closest("tr")!;
    expect(within(row).getByText("Error")).toBeInTheDocument();
    expect(screen.getByText("errors").parentElement).toHaveTextContent("3");
    expect(screen.getByRole("columnheader", { name: "Level" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Level" })).toBeInTheDocument();
    expect(screen.getByLabelText("Since")).toHaveAttribute("type", "date");
    expect(screen.getByLabelText("Until")).toHaveAttribute("type", "date");
    expect(screen.getByRole("button", { name: "Next page" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled();
  });

  it("shows the page loader until the logs arrive", async () => {
    mockList.mockReturnValue(new Promise(() => {}));
    render(<ConnectionLogsPage />);

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("marks a missing node and status the way other pages mark an empty cell", async () => {
    mockList.mockResolvedValue({
      data: [{ ...LOG, node_name: "", status: 0 }], meta: { page: 1, per_page: 25, total: 1 },
    });
    render(<ConnectionLogsPage />);

    const cells = within((await screen.findByText("agent unreachable")).closest("tr")!).getAllByRole("cell");
    expect(cells[2]).toHaveTextContent(/^-$/);
    expect(cells[4]).toHaveTextContent(/^-$/);
  });

  it("lets a wide table scroll sideways instead of clipping it", async () => {
    render(<ConnectionLogsPage />);

    await screen.findByText("agent unreachable");
    expect(screen.getByRole("table").parentElement).toHaveClass("overflow-x-auto");
  });

  it("names the columns, the counts and the time in plain words", async () => {
    render(<ConnectionLogsPage />);

    const row = (await screen.findByText("agent unreachable")).closest("tr")!;
    expect(within(row).getByText(formatDateTime(LOG.created_at, true))).toBeInTheDocument();
    expect(within(row).getByText("502")).toHaveAttribute("data-variant", "destructive");
    for (const name of ["Time", "Node", "Request", "Status", "Duration", "Message"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
    expect(screen.getByText("successful calls").parentElement).toHaveTextContent("5");
    expect(screen.getByText("warning").parentElement).toHaveTextContent("1");
    expect(screen.getByText("Page 1 of 3, 60 entries")).toBeInTheDocument();
    expect(screen.getByText("41ms")).toBeInTheDocument();
  });

  it("shows the shared empty state in place of an empty table", async () => {
    mockList.mockResolvedValue({ data: [], meta: { page: 1, per_page: 25, total: 0 } });
    render(<ConnectionLogsPage />);

    expect(await screen.findByRole("heading", { name: "No connection logs yet" })).toBeInTheDocument();
    expect(screen.getByText("Logs appear when the panel communicates with a node.")).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("marks a slow or retried call in the warning colour", async () => {
    mockList.mockResolvedValue({ data: [{ ...LOG, level: "warning", status: 200 }], meta: { total: 1 } });
    render(<ConnectionLogsPage />);

    expect(await screen.findByText("200")).toHaveAttribute("data-variant", "warning");
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("translates the filters, the table and the pager", async () => {
      await i18n.changeLanguage("ro");
      render(<ConnectionLogsPage />);

      await screen.findByText("agent unreachable");
      expect(screen.getByRole("heading", { name: "Jurnale de conexiuni" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Durată" })).toBeInTheDocument();
      expect(screen.getByLabelText("Până la")).toHaveAttribute("type", "date");
      expect(screen.getByText("erori").parentElement).toHaveTextContent("3");
      expect(screen.getByText("Pagina 1 din 3, 60 de intrări")).toBeInTheDocument();
      expect(screen.getByText("41 ms")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Resetați filtrele" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("connLogs.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
