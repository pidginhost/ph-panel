/**
 * AlertsPage. Every rule the evaluator runs must be selectable, or its
 * alerts can only be found by scrolling. A failed silence must keep the
 * dialog and the typed reason.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList, mockSilence, mockNodesList } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockSilence: vi.fn(),
  mockNodesList: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  alerts: { list: mockList, silence: mockSilence },
  nodes: { list: mockNodesList },
}));

import { AlertsPage } from "./AlertsPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const NODE_ID = "58ec2a36-7b15-4142-8f9c-494c858abf75";

const ALERT = {
  id: "a1", rule: "service_down", scope_key: `node:${NODE_ID}:service:nginx`, node_id: NODE_ID,
  severity: "error", state: "firing", message: "nginx is down", metadata: null,
  first_fired_at: "2026-11-01T00:00:00Z", last_fired_at: "2026-11-01T00:00:00Z", notify_count: 1,
};

const lastFilter = () => mockList.mock.calls[mockList.mock.calls.length - 1][0];

function renderPage(path = "/fleet/alerts") {
  render(
    <MemoryRouter initialEntries={[path]}>
      <TooltipProvider>
        <AlertsPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

describe("AlertsPage", () => {
  beforeEach(() => {
    mockList.mockReset();
    mockSilence.mockReset();
    mockNodesList.mockReset();
    mockList.mockResolvedValue({ data: { alerts: [], total: 0 } });
    mockNodesList.mockResolvedValue({ data: [] });
  });

  it("opens the dashboard link with only firing storage alerts selected", async () => {
    renderPage("/fleet/alerts?rule=static_storage_capacity");
    await waitFor(() => expect(lastFilter()).toMatchObject({ rule: "static_storage_capacity", state: "firing" }));
  });

  // One entry per rule in core/internal/alerts.
  it.each([
    ["cert_expiring", "Certificate expiring"],
    ["cert_renewal_failed", "Certificate renewal failed"],
    ["service_down", "Service down"],
    ["runtime_down", "Runtime down"],
    ["static_profile_missing", "Static profile missing"],
    ["static_storage_capacity", "Static storage capacity"],
    ["node_offline", "Node offline"],
    ["orphan_unresolved", "Unresolved orphan"],
    ["csm_finding", "Security finding"],
    ["dns_zone_expiring", "DNS zone expiring"],
    ["dns_cluster_zone_missing", "DNS cluster: zone missing"],
    ["dns_cluster_zone_lag", "DNS cluster: zone out of sync"],
    ["dns_cluster_zone_unknown", "DNS cluster: zone state unknown"],
    ["dns_cluster_apply_failed", "DNS cluster: apply failed"],
    ["dns_cluster_blocked", "DNS cluster: node blocked"],
    ["dns_cluster_health_stale", "DNS cluster: health check stale"],
  ])("filters by the %s rule", async (rule, label) => {
    const user = userEvent.setup();
    renderPage();

    await waitFor(() => expect(mockList).toHaveBeenCalled());
    await user.click(screen.getByRole("combobox", { name: "Rule" }));
    await user.click(await screen.findByRole("option", { name: label }));

    await waitFor(() => expect(lastFilter().rule).toBe(rule));
  });

  it("names the rule of each alert", async () => {
    mockList.mockResolvedValue({
      data: { alerts: [ALERT, { ...ALERT, id: "a2", rule: "future_rule", message: "something new" }], total: 2 },
    });
    renderPage();

    expect(await screen.findByText("Service down")).toBeInTheDocument();
    // A rule this build does not know keeps its id.
    expect(screen.getByText("future_rule")).toBeInTheDocument();
  });

  it("loads firing and resolved alerts together when the state is All", async () => {
    const user = userEvent.setup();
    renderPage();

    await waitFor(() => expect(mockList).toHaveBeenCalled());
    expect(lastFilter().state).toBe("firing");
    await user.click(screen.getByRole("combobox", { name: "State" }));
    await user.click(await screen.findByRole("option", { name: "All" }));

    await waitFor(() => expect(lastFilter().state).toBe(""));
    expect(screen.getByRole("combobox", { name: "State" })).toHaveTextContent("All");
  });

  it("filters by severity and back to any", async () => {
    const user = userEvent.setup();
    renderPage();

    await waitFor(() => expect(mockList).toHaveBeenCalled());
    await user.click(screen.getByRole("combobox", { name: "Severity" }));
    await user.click(await screen.findByRole("option", { name: "Error" }));
    await waitFor(() => expect(lastFilter().severity).toBe("error"));

    await user.click(screen.getByRole("combobox", { name: "Severity" }));
    await user.click(await screen.findByRole("option", { name: "Any severity" }));
    await waitFor(() => expect(lastFilter().severity).toBe(""));
  });

  it("filters by a node picked by name", async () => {
    mockNodesList.mockResolvedValue({ data: [{ id: NODE_ID, name: "web1" }] });
    const user = userEvent.setup();
    renderPage();

    await waitFor(() => expect(mockList).toHaveBeenCalled());
    expect(screen.queryByPlaceholderText("Node ID (UUID)")).not.toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Node" }));
    await user.click(await screen.findByRole("option", { name: "web1" }));
    await waitFor(() => expect(lastFilter().node_id).toBe(NODE_ID));

    await user.click(screen.getByRole("combobox", { name: "Node" }));
    await user.click(await screen.findByRole("option", { name: "Any node" }));
    await waitFor(() => expect(lastFilter().node_id).toBeFalsy());
  });

  it("never shows rows from a slower, older request", async () => {
    let finishResolved: (v: unknown) => void = () => {};
    mockList.mockImplementation((filter: { state?: string }) => {
      if (filter.state === "resolved") return new Promise((resolve) => { finishResolved = resolve; });
      if (filter.state === "") return Promise.resolve({ data: { alerts: [{ ...ALERT, message: "from all" }], total: 1 } });
      return Promise.resolve({ data: { alerts: [ALERT], total: 1 } });
    });
    const user = userEvent.setup();
    renderPage();
    expect(await screen.findByText("nginx is down")).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: "State" }));
    await user.click(await screen.findByRole("option", { name: "Resolved" }));
    // The firing rows must not stand in for the resolved view while it loads.
    await waitFor(() => expect(screen.queryByText("nginx is down")).not.toBeInTheDocument());

    await user.click(screen.getByRole("combobox", { name: "State" }));
    await user.click(await screen.findByRole("option", { name: "All" }));
    expect(await screen.findByText("from all")).toBeInTheDocument();

    await act(async () => {
      finishResolved({ data: { alerts: [{ ...ALERT, message: "from resolved" }], total: 1 } });
    });
    expect(screen.getByText("from all")).toBeInTheDocument();
    expect(screen.queryByText("from resolved")).not.toBeInTheDocument();
  });

  it("keeps the silence dialog open when silencing fails", async () => {
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    mockSilence.mockRejectedValue(new Error("Could not silence alert"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Silence" }));
    await user.type(screen.getByPlaceholderText("Reason for silencing"), "known outage");
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Silence" }));

    await waitFor(() => expect(mockSilence).toHaveBeenCalledWith("a1", "known outage"));
    expect(await within(screen.getByRole("alertdialog")).findByRole("button", { name: "Silence" })).toBeEnabled();
    expect(screen.getByPlaceholderText("Reason for silencing")).toHaveValue("known outage");
  });

  it("labels the silence reason", async () => {
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Silence" }));

    expect(within(screen.getByRole("alertdialog")).getByLabelText("Reason")).toHaveAttribute("placeholder", "Reason for silencing");
  });

  it("closes the silence dialog and reloads after silencing", async () => {
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    mockSilence.mockResolvedValue({ data: null });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Silence" }));
    await user.type(screen.getByPlaceholderText("Reason for silencing"), "known outage");
    const calls = mockList.mock.calls.length;
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Silence" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(mockList.mock.calls.length).toBeGreaterThan(calls);
  });

  it("shows the shared empty state when no alert matches", async () => {
    renderPage();

    expect(await screen.findByRole("heading", { name: "No alerts" })).toBeInTheDocument();
    expect(screen.getByText("No alerts match the current filters.")).toBeInTheDocument();
  });

  it("shows a failed load with a retry instead of the empty state", async () => {
    mockList.mockRejectedValueOnce(new Error("Could not load alerts"));
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    const user = userEvent.setup();
    renderPage();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Could not load alerts");
    expect(screen.queryByText("No alerts match the current filters.")).not.toBeInTheDocument();

    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("nginx is down")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says how long ago an alert last fired in plain words", async () => {
    const fired = new Date(Date.now() - 3 * 3_600_000 - 2_000).toISOString();
    mockList.mockResolvedValue({ data: { alerts: [{ ...ALERT, last_fired_at: fired }], total: 1 } });
    renderPage();

    expect(await screen.findByText("3 hours ago")).toHaveAttribute("title", formatDateTime(fired, true));
  });

  it("shows a missing fire time as empty instead of failing", async () => {
    mockList.mockResolvedValue({ data: { alerts: [{ ...ALERT, last_fired_at: "" }], total: 1 } });
    renderPage();

    const row = (await screen.findByText("nginx is down")).closest("tr")!;
    expect(within(row).getAllByRole("cell")[4]).toHaveTextContent(/^-$/);
  });

  it("marks a missing node and a row without actions the way other pages mark an empty cell", async () => {
    mockList.mockResolvedValue({
      data: { alerts: [{ ...ALERT, node_id: "", state: "resolved", message: "fleet check recovered" }], total: 1 },
    });
    renderPage();

    const cells = within((await screen.findByText("fleet check recovered")).closest("tr")!).getAllByRole("cell");
    expect(cells[2]).toHaveTextContent(/^-$/);
    expect(cells[5]).toHaveTextContent(/^-$/);
  });

  it("opens the runbook as a link in a new tab", async () => {
    mockList.mockResolvedValue({
      data: { alerts: [{ ...ALERT, metadata: { runbook_url: "https://docs.example.test/nginx-down" } }], total: 1 },
    });
    renderPage();

    const link = await screen.findByRole("link", { name: "Open runbook" });
    expect(link).toHaveAttribute("href", "https://docs.example.test/nginx-down");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
  });

  it("says when the node list could not load and loads it on retry", async () => {
    mockNodesList.mockRejectedValueOnce(new Error("Internal error"));
    mockNodesList.mockResolvedValue({ data: [{ id: NODE_ID, name: "web-1" }], meta: { page: 1, per_page: 25, total: 1 } });
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    const user = userEvent.setup();
    renderPage();

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Could not load the node list");
    expect(await screen.findByText(NODE_ID.slice(0, 8))).toBeInTheDocument();

    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("web-1")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the page loader until the alerts arrive", async () => {
    mockList.mockReturnValue(new Promise(() => {}));
    renderPage();

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByText("No alerts match the current filters.")).not.toBeInTheDocument();
  });

  it("colours a resolved and a failing alert like every other page", async () => {
    mockList.mockResolvedValue({
      data: {
        alerts: [
          ALERT,
          { ...ALERT, id: "a3", state: "resolved", message: "node back online" },
          { ...ALERT, id: "a4", severity: "warn", message: "disk is filling up" },
        ],
        total: 3,
      },
    });
    renderPage();

    const badge = async (message: string, text: string) =>
      within((await screen.findByText(message)).closest("tr")!).getByText(text);
    expect(await badge("nginx is down", "Error")).toHaveAttribute("data-variant", "destructive");
    expect(await badge("node back online", "Resolved")).toHaveAttribute("data-variant", "secondary");
    expect(await badge("disk is filling up", "Warning")).toHaveAttribute("data-variant", "warning");
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("translates the filters, the table and the silence dialog", async () => {
      await i18n.changeLanguage("ro");
      const fired = new Date(Date.now() - 3 * 3_600_000 - 2_000).toISOString();
      mockList.mockResolvedValue({
        data: { alerts: [{ ...ALERT, last_fired_at: fired }, { ...ALERT, id: "a3", state: "resolved", message: "node back online" }], total: 2 },
      });
      const user = userEvent.setup();
      renderPage();

      const row = (await screen.findByText("nginx is down")).closest("tr")!;
      expect(within(row).getByText("Serviciu oprit")).toBeInTheDocument();
      expect(within(row).getByText("acum 3 ore")).toBeInTheDocument();
      expect(within(screen.getByText("node back online").closest("tr")!).getByText("Rezolvată")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Reîncărcați" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Ultima declanșare" })).toBeInTheDocument();
      await user.click(within(row).getByRole("button", { name: "Opriți notificările" }));
      expect(await screen.findByRole("alertdialog")).toHaveTextContent("Opriți notificările pentru această alertă?");
      expect(rawKeys()).toEqual([]);
    });
  });

  it("labels the state column in plain words", async () => {
    mockList.mockResolvedValue({
      data: {
        alerts: [
          ALERT,
          { ...ALERT, id: "a2", severity: "warn", message: "cert expires soon" },
          { ...ALERT, id: "a3", state: "resolved", message: "node back online" },
        ],
        total: 3,
      },
    });
    renderPage();

    const cell = async (message: string) => {
      const row = (await screen.findByText(message)).closest("tr");
      if (!row) throw new Error("alert row not found");
      return within(row);
    };
    expect((await cell("nginx is down")).getByText("Error")).toBeInTheDocument();
    expect((await cell("cert expires soon")).getByText("Warning")).toBeInTheDocument();
    expect((await cell("node back online")).getByText("Resolved")).toBeInTheDocument();
  });

  it("names nodes beyond the first page of the node list", async () => {
    const firstPage = Array.from({ length: 25 }, (_, i) => ({ id: `node-${i}`, name: `web${i}` }));
    mockNodesList.mockImplementation((page = 1) =>
      Promise.resolve({
        data: page === 1 ? firstPage : [{ id: NODE_ID, name: "web-last" }],
        meta: { page, per_page: 25, total: 26 },
      }),
    );
    mockList.mockResolvedValue({ data: { alerts: [ALERT], total: 1 } });
    renderPage();

    const row = (await screen.findByText("nginx is down")).closest("tr");
    if (!row) throw new Error("alert row not found");
    expect(await within(row).findByText("web-last")).toBeInTheDocument();
  });

  describe("pagination", () => {
    const page = (offset: number, count: number, total: number) => ({
      data: {
        alerts: Array.from({ length: count }, (_, i) => ({
          ...ALERT, id: `a${offset + i}`, message: `alert ${offset + i + 1}`,
        })),
        total,
      },
    });

    it("pages through more alerts than one page holds", async () => {
      mockList.mockImplementation((f: { offset?: number }) => Promise.resolve(page(f.offset ?? 0, 100, 340)));
      const user = userEvent.setup();
      renderPage();

      expect(await screen.findByText("Showing 1 to 100 of 340")).toBeInTheDocument();
      expect(lastFilter()).toMatchObject({ limit: 100, offset: 0 });
      expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();

      await user.click(screen.getByRole("button", { name: "Next" }));
      expect(await screen.findByText("Showing 101 to 200 of 340")).toBeInTheDocument();
      expect(lastFilter()).toMatchObject({ limit: 100, offset: 100 });
      expect(screen.getByText("alert 101")).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Previous" }));
      expect(await screen.findByText("Showing 1 to 100 of 340")).toBeInTheDocument();
    });

    it("stops at the last page", async () => {
      mockList.mockImplementation((f: { offset?: number }) =>
        Promise.resolve(page(f.offset ?? 0, f.offset === 100 ? 20 : 100, 120)));
      const user = userEvent.setup();
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Next" }));
      expect(await screen.findByText("Showing 101 to 120 of 120")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
    });

    it("goes back to the first page when a filter changes", async () => {
      mockList.mockImplementation((f: { offset?: number }) => Promise.resolve(page(f.offset ?? 0, 100, 340)));
      const user = userEvent.setup();
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Next" }));
      await waitFor(() => expect(lastFilter().offset).toBe(100));
      await user.click(screen.getByRole("combobox", { name: "Severity" }));
      await user.click(await screen.findByRole("option", { name: "Error" }));

      await waitFor(() => expect(lastFilter()).toMatchObject({ severity: "error", offset: 0 }));
    });

    it("steps back when the open page has emptied", async () => {
      // The last alert on page 2 resolved since it was loaded.
      mockList.mockImplementation((f: { offset?: number }) =>
        Promise.resolve(f.offset === 100 ? page(100, 0, 100) : page(0, 100, 100)));
      mockList.mockImplementationOnce(() => Promise.resolve(page(0, 100, 101)));
      const user = userEvent.setup();
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Next" }));
      expect(await screen.findByText("Showing 1 to 100 of 100")).toBeInTheDocument();
      expect(screen.queryByText("No alerts match the current filters.")).not.toBeInTheDocument();
    });

    it("shows no pager when everything fits on one page", async () => {
      mockList.mockResolvedValue(page(0, 3, 3));
      renderPage();

      expect(await screen.findByText("Showing 1 to 3 of 3")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("alerts.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
