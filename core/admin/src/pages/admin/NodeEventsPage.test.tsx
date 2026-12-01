/**
 * NodeEventsPage filter defaults.
 *
 * One node with one tenant wrote ~120 events an hour, nearly all of it
 * drift_fixed / service_up / runtime_progress from a healthy node. The
 * feed still holds them, but it does not open on them.
 */

import { afterEach, beforeAll, describe, expect, it, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderToString } from "react-dom/server";
import { MemoryRouter } from "react-router";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDateTime } from "@phpanel/core-shared/lib/format";

const { mockEvents, mockNodesList } = vi.hoisted(() => ({
  mockEvents: vi.fn(),
  mockNodesList: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  fleet: { events: mockEvents },
  nodes: { list: mockNodesList },
}));

import { NodeEventsPage } from "./NodeEventsPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function event(over: Record<string, unknown> = {}) {
  return {
    id: "e1", node_id: "node-id-1", event_id: "ev1", event_type: "service_down", severity: "error",
    resource_type: "", resource_id: "", message: "nginx is down", metadata: {},
    occurred_at: "2026-11-20T10:00:00Z", received_at: "2026-11-20T10:00:00Z", ...over,
  };
}

describe("NodeEventsPage", () => {
  beforeEach(() => {
    mockEvents.mockReset();
    mockNodesList.mockReset();
    mockEvents.mockResolvedValue({ data: { events: [], total: 0 } });
    mockNodesList.mockResolvedValue({ data: [] });
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("shows a loader, not the empty text, before the first request starts", () => {
    // Effects do not run in a server render, so this is the first paint.
    const html = renderToString(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    expect(html).toContain('role="status"');
    expect(html).not.toContain("No events match the current filter.");
  });

  it("hides routine events on first load", async () => {
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    expect(mockEvents.mock.calls[0][0]).toMatchObject({ hide_routine: true });
  });

  it("lets the operator ask for them back", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    await user.click(screen.getByRole("checkbox"));
    await user.click(screen.getByRole("button", { name: /apply/i }));

    await waitFor(() => {
      const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
      expect(last.hide_routine).toBeUndefined();
    });
  });

  it("keeps routine events hidden when filters are cleared", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    await user.click(screen.getByRole("checkbox"));
    await user.click(screen.getByRole("button", { name: /apply/i }));
    await waitFor(() => {
      const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
      expect(last.hide_routine).toBeUndefined();
    });

    const callsBeforeClear = mockEvents.mock.calls.length;
    await user.click(screen.getByRole("button", { name: /clear/i }));

    await waitFor(() => {
      expect(mockEvents.mock.calls.length).toBeGreaterThan(callsBeforeClear);
      const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
      expect(last.hide_routine).toBe(true);
    });
    expect(screen.getByRole("checkbox")).toBeChecked();
  });

  // The agent reports runtime and secondary-zone health as node events;
  // the type filter must offer them so an operator can find them.
  it.each(["runtime_degraded", "runtime_recovered", "dns_zone_expiring", "dns_zone_ok"])(
    "filters by %s",
    async (eventType) => {
      const user = userEvent.setup();
      render(
        <MemoryRouter>
          <NodeEventsPage />
        </MemoryRouter>,
      );

      await waitFor(() => expect(mockEvents).toHaveBeenCalled());
      const typeSelect = screen.getAllByRole("combobox").find((el) => el.textContent === "Any type");
      if (!typeSelect) throw new Error("event type select not found");
      await user.click(typeSelect);
      await user.click(await screen.findByRole("option", { name: eventType }));
      await user.click(screen.getByRole("button", { name: /apply/i }));

      await waitFor(() => {
        const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
        expect(last.event_type).toBe(eventType);
      });
    },
  );

  // The type filter offers the names the agent and the panel actually
  // write. A name nothing sends (cert_renewal_succeeded, reconciler_drift)
  // filters to an empty feed.
  it("offers exactly the event types that reach the feed", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    const typeSelect = screen.getAllByRole("combobox").find((el) => el.textContent === "Any type");
    if (!typeSelect) throw new Error("event type select not found");
    await user.click(typeSelect);
    const options = (await screen.findAllByRole("option")).map((o) => o.textContent);
    expect(options).toEqual([
      "Any type",
      "agent_update_started",
      "agent_update_succeeded",
      "agent_update_failed",
      "backup_started",
      "backup_completed",
      "backup_failed",
      "backup_progress",
      "backup_forget_started",
      "backup_forget_completed",
      "backup_forget_failed",
      "backup_forget_progress",
      "restore_started",
      "restore_completed",
      "restore_failed",
      "restore_progress",
      "cert_renewal_started",
      "cert_renewed",
      "cert_renewal_failed",
      "dns_zone_expiring",
      "dns_zone_ok",
      "drift_fixed",
      "reconcile_failed",
      "orphan_detected",
      "resource_missing",
      "runtime_progress",
      "runtime_degraded",
      "runtime_recovered",
      "service_down",
      "service_up",
      "state_key_unavailable",
    ]);
  });

  it("reads every page of nodes for the filter and the Node column", async () => {
    const user = userEvent.setup();
    const firstPage = Array.from({ length: 25 }, (_, i) => ({ id: `node-id-${i + 1}`, name: `node-${i + 1}`, hostname: `h${i + 1}` }));
    mockNodesList.mockImplementation(async (page = 1) =>
      page === 1
        ? { data: firstPage, meta: { page: 1, per_page: 25, total: 27 } }
        : {
            data: [
              { id: "node-id-26", name: "node-26", hostname: "h26" },
              { id: "node-id-27", name: "", hostname: "unnamed.example.test" },
            ],
            meta: { page: 2, per_page: 25, total: 27 },
          },
    );
    mockEvents.mockResolvedValue({ data: { events: [event({ node_id: "node-id-26" })], total: 1 } });
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    expect(await screen.findByRole("cell", { name: "node-26" })).toBeInTheDocument();
    const nodeSelect = screen.getAllByRole("combobox").find((el) => el.textContent === "Any node");
    if (!nodeSelect) throw new Error("node select not found");
    await user.click(nodeSelect);
    expect(await screen.findByRole("option", { name: "node-26" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "unnamed.example.test" })).toBeInTheDocument();
  });

  it("replaces the old rows with the error and a retry when a query fails", async () => {
    const user = userEvent.setup();
    mockEvents.mockResolvedValueOnce({ data: { events: [event({ message: "old row" })], total: 1 } });
    mockEvents.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    mockEvents.mockResolvedValue({ data: { events: [event({ message: "fresh row" })], total: 1 } });
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    expect(await screen.findByText("old row")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /apply/i }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Request failed (HTTP 502)");
    expect(screen.queryByText("old row")).not.toBeInTheDocument();
    expect(screen.queryByText("No events match the current filter.")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("fresh row")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("disables the query buttons while a query runs", async () => {
    const user = userEvent.setup();
    mockEvents.mockResolvedValueOnce({ data: { events: [event()], total: 120 } });
    let finish!: (value: unknown) => void;
    mockEvents.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await screen.findByText("nginx is down");
    await user.click(screen.getByRole("button", { name: "Next" }));

    for (const name of ["Next", "Previous", "Apply", "Refresh"]) {
      expect(screen.getByRole("button", { name })).toBeDisabled();
    }
    await act(async () => { finish({ data: { events: [event()], total: 120 } }); });
    for (const name of ["Next", "Previous", "Apply", "Refresh"]) {
      expect(screen.getByRole("button", { name })).toBeEnabled();
    }
  });

  it("applies the filters on Enter and trims the resource ID", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    const resource = screen.getByLabelText("Resource ID");
    await user.type(resource, " example.com {Enter}");

    await waitFor(() => {
      const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
      expect(last.resource_id).toBe("example.com");
    });
    expect(resource).toHaveValue("example.com");
  });

  it("says when the node list did not load and loads it on retry", async () => {
    const user = userEvent.setup();
    mockNodesList.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    mockNodesList.mockResolvedValue({ data: [{ id: "node-id-1", name: "web-1", hostname: "h1" }] });
    mockEvents.mockResolvedValue({ data: { events: [event()], total: 1 } });
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the node list, so events show node IDs and the node filter is empty.");
    expect(await screen.findByRole("cell", { name: "node-id-" })).toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("cell", { name: "web-1" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("explains a failed query that carries no message", async () => {
    mockEvents.mockRejectedValue("boom");
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the data. Try again.");
  });

  it("shows when an event arrived and how severe it is in the panel language", async () => {
    const receivedAt = new Date(Date.now() - 5 * 60_000 - 500).toISOString();
    mockEvents.mockResolvedValue({ data: { events: [event({ received_at: receivedAt, severity: "warn" })], total: 1 } });
    const { unmount } = render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    const when = await screen.findByText("5 minutes ago");
    expect(when).toHaveAttribute("title", formatDateTime(receivedAt, true));
    const row = when.closest("tr")!;
    expect(within(row).getByText("Warning")).toHaveAttribute("data-variant", "warning");
    expect(within(row).getByText("Warning").querySelector("svg")).toHaveAttribute("aria-hidden", "true");
    expect(within(row).getByText("-")).toBeInTheDocument();
    unmount();

    await i18n.changeLanguage("ro");
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );
    const roRow = (await screen.findByText("acum 5 minute")).closest("tr")!;
    expect(within(roRow).getByText("Avertisment")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Evenimente noduri" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Severitate" })).toBeInTheDocument();
    expect(screen.getByLabelText("Ascundeți evenimentele de rutină")).toBeChecked();
    expect(screen.getByRole("button", { name: "Aplicați" })).toBeInTheDocument();
    expect(screen.getByPlaceholderText("Potrivire exactă, de exemplu example.com")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("names the severities in the filter", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <NodeEventsPage />
      </MemoryRouter>,
    );

    await waitFor(() => expect(mockEvents).toHaveBeenCalled());
    const severity = screen.getAllByRole("combobox").find((el) => el.textContent === "Any severity");
    if (!severity) throw new Error("severity select not found");
    await user.click(severity);
    expect((await screen.findAllByRole("option")).map((o) => o.textContent)).toEqual(["Any severity", "Info", "Warning", "Error"]);
    await user.click(screen.getByRole("option", { name: "Warning" }));
    await user.click(screen.getByRole("button", { name: /apply/i }));

    await waitFor(() => {
      const last = mockEvents.mock.calls[mockEvents.mock.calls.length - 1][0];
      expect(last.severity).toBe("warn");
    });
  });
});
