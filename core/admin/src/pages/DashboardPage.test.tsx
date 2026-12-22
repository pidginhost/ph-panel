/**
 * DashboardPage layout tests.
 *
 * The Administration section holds five feature tiles. Its responsive
 * grid collapses tracks that have no tile, but keeps the established
 * track widths when the tiles wrap onto another row.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const { mockStatsGet, mockNameservers, mockAlerts } = vi.hoisted(() => ({
  mockAlerts: vi.fn(),
  mockStatsGet: vi.fn(),
  mockNameservers: vi.fn(),
}));

vi.mock("../lib/api/admin", () => ({
  alerts: { list: mockAlerts },
  stats: { get: mockStatsGet },
  dns: { nameservers: mockNameservers },
}));

import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { DashboardPage } from "./DashboardPage";

function renderDashboard() {
  return render(
    <MemoryRouter>
      <DashboardPage />
    </MemoryRouter>,
  );
}

describe("DashboardPage", () => {
  beforeEach(() => {
    mockAlerts.mockReset().mockResolvedValue({ data: { alerts: [], total: 0 } });
    mockStatsGet.mockReset();
    mockStatsGet.mockResolvedValue({
      data: {
        total_accounts: 3,
        total_resellers: 1,
        total_disk_used_mb: 100,
        total_bandwidth_used_mb: 200,
      },
    });
    mockNameservers.mockReset();
    mockNameservers.mockResolvedValue({ data: { revision: 2, entries: [] } });
  });

  it.each([
    [70, "Plan additional capacity"],
    [80, "Expand storage manually"],
    [90, "Critical storage pressure"],
    [95, "New orders are paused"],
  ])("shows the Owner the %i%% storage warning and the filtered alert link", async (threshold, action) => {
    const before = useAuthStore.getState();
    useAuthStore.setState({ user: { id: "owner", role: "owner" } as typeof before.user });
    try {
      mockAlerts.mockResolvedValue({ data: { total: 2, alerts: [{
        state: "firing", rule: "static_storage_capacity", severity: threshold >= 80 ? "error" : "warn",
        metadata: { node_name: "static-01", threshold, space_percent: threshold, inode_percent: 5, volume: { roles: ["releases"] } },
      }] } });
      renderDashboard();
      const alert = await screen.findByRole("alert");
      expect(mockAlerts).toHaveBeenCalledWith({ rule: "static_storage_capacity", state: "firing", limit: 1 });
      expect(alert).toHaveTextContent("static-01");
      expect(alert).toHaveTextContent(action);
      expect(alert).toHaveTextContent(threshold + "%");
      expect(within(alert).getByRole("link")).toHaveAttribute("href", "/fleet/alerts?rule=static_storage_capacity");
    } finally {
      useAuthStore.setState(before, true);
    }
  });

  it("keeps the Romanian warning on refresh failure and clears it after recovery", async () => {
    const before = useAuthStore.getState();
    const language = i18n.language;
    useAuthStore.setState({ user: { id: "owner", role: "owner" } as typeof before.user });
    await i18n.changeLanguage("ro");
    vi.useFakeTimers();
    try {
      mockAlerts.mockResolvedValueOnce({ data: { total: 1, alerts: [{
        severity: "error", metadata: { node_name: "static-01", threshold: 80, space_percent: 36, inode_percent: 81 },
      }] } }).mockRejectedValueOnce(new Error("network"));
      const page = renderDashboard();
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(screen.getByRole("alert")).toHaveTextContent("Extindeți manual");
      expect(screen.getByRole("alert")).toHaveTextContent("81%");
      await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
      expect(screen.getByRole("alert")).toHaveTextContent("static-01");
      expect(screen.getByRole("alert")).toHaveTextContent("Nu s-au putut actualiza");
      await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      page.unmount();
    } finally {
      vi.useRealTimers();
      useAuthStore.setState(before, true);
      await i18n.changeLanguage(language);
    }
  });

  it("does not fetch Owner storage alerts for resellers", async () => {
    const before = useAuthStore.getState();
    useAuthStore.setState({ user: { id: "r", role: "reseller" } as typeof before.user });
    try {
      renderDashboard();
      await waitFor(() => expect(mockNameservers).toHaveBeenCalled());
      expect(mockAlerts).not.toHaveBeenCalled();
    } finally {
      useAuthStore.setState(before, true);
    }
  });

  it("warns that zones are not created while the nameservers are unset", async () => {
    mockNameservers.mockResolvedValue({ data: { revision: 0, entries: [] } });
    renderDashboard();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("DNS zones are not being created until nameservers are set");
    expect(screen.getByRole("link", { name: "Set nameservers" })).toHaveAttribute("href", "/settings?tab=fleet");
  });

  it("shows no nameserver warning once they are set", async () => {
    renderDashboard();

    await screen.findByRole("link", { name: /plans/i });
    await waitFor(() => expect(mockNameservers).toHaveBeenCalled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("collapses unused Administration tile tracks", async () => {
    renderDashboard();

    const plansTile = await screen.findByRole("link", { name: /plans/i });
    const grid = plansTile.parentElement;
    expect(grid).not.toBeNull();

    expect(grid).toHaveClass(
      "[grid-template-columns:repeat(auto-fit,minmax(9rem,1fr))]",
    );
    expect(grid?.className).not.toContain("auto-fill");
    expect(grid).not.toHaveClass("grid-cols-3");
    expect(grid).not.toHaveClass("grid-cols-2");
  });

  it("renders every Administration tile", async () => {
    renderDashboard();

    await waitFor(() => expect(screen.getByRole("link", { name: /plans/i })).toBeInTheDocument());
    const grid = screen.getByRole("link", { name: /plans/i }).parentElement;
    expect(grid?.querySelectorAll("a")).toHaveLength(5);
  });

  it("shows disk and bandwidth in the largest unit that fits", async () => {
    mockStatsGet.mockResolvedValue({
      data: {
        total_accounts: 3,
        total_resellers: 1,
        total_disk_used_mb: 2097152,
        total_bandwidth_used_mb: 1536,
      },
    });
    renderDashboard();

    expect(await screen.findByText("2 TB")).toBeInTheDocument();
    expect(screen.getByText("1.5 GB")).toBeInTheDocument();
    expect(screen.getByText("Disk used")).toBeInTheDocument();
    expect(screen.getByText("Bandwidth used")).toBeInTheDocument();
    expect(screen.queryByText(/2097152/)).not.toBeInTheDocument();
  });

  it("keeps small usage in megabytes and shows zero when nothing is used", async () => {
    mockStatsGet.mockResolvedValue({
      data: { total_accounts: 0, total_resellers: 0, total_disk_used_mb: 100, total_bandwidth_used_mb: 0 },
    });
    renderDashboard();

    expect(await screen.findByText("100 MB")).toBeInTheDocument();
    expect(screen.getByText("0 MB")).toBeInTheDocument();
  });

  it("loads the statistics once and shows each number once", async () => {
    renderDashboard();

    expect(await screen.findByText("100 MB")).toBeInTheDocument();
    await waitFor(() => expect(mockNameservers).toHaveBeenCalled());
    expect(mockStatsGet).toHaveBeenCalledTimes(1);
    expect(screen.getAllByText("Accounts")).toHaveLength(2); // stat card and the Administration tile
    expect(screen.queryByText("Statistics")).not.toBeInTheDocument();
  });

  it("tells assistive technology whether the Administration section is open", async () => {
    const user = userEvent.setup();
    renderDashboard();

    const toggle = await screen.findByRole("button", { name: "Administration" });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(toggle).toHaveAttribute("type", "button");

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(document.body).queryByRole("link", { name: /plans/i })).not.toBeInTheDocument();
  });

  it("shows a loader until the statistics arrive", async () => {
    let resolve: (value: unknown) => void = () => undefined;
    mockStatsGet.mockReturnValue(new Promise((r) => { resolve = r; }));
    renderDashboard();

    expect(screen.getByRole("status")).toHaveTextContent("Loading...");
    resolve({ data: { total_accounts: 3, total_resellers: 1, total_disk_used_mb: 100, total_bandwidth_used_mb: 0 } });
    expect(await screen.findByText("100 MB")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("offers a retry when the statistics fail to load", async () => {
    mockStatsGet.mockRejectedValueOnce(new Error("boom"));
    renderDashboard();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load dashboard statistics");
    await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("100 MB")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(mockStatsGet).toHaveBeenCalledTimes(2);
  });

  it("names the role in words, not as the stored value", async () => {
    const before = useAuthStore.getState();
    useAuthStore.setState({ user: { id: "u1", username: "root", role: "owner" } as typeof before.user });
    try {
      renderDashboard();

      await screen.findByText("100 MB");
      expect(screen.getByText("Administrator")).toBeInTheDocument();
      expect(screen.queryByText("owner")).not.toBeInTheDocument();
    } finally {
      useAuthStore.setState(before, true);
    }
  });

  it("writes its headings in sentence case", async () => {
    renderDashboard();

    expect(await screen.findByRole("heading", { name: "Server overview" })).toBeInTheDocument();
    expect(screen.getByText("General information")).toBeInTheDocument();
    expect(screen.getByText("Current user")).toBeInTheDocument();
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockNameservers.mockResolvedValue({ data: { revision: 0, entries: [] } });
    await i18n.changeLanguage("ro");
    try {
      renderDashboard();

      expect(await screen.findByRole("heading", { name: "Prezentare server" })).toBeInTheDocument();
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Zonele DNS nu sunt create până când nu setați serverele de nume.",
      );
      expect(screen.getByRole("link", { name: "Setați serverele de nume" })).toBeInTheDocument();
      expect(screen.getByText("Informații generale")).toBeInTheDocument();
      expect(screen.getByText("Spațiu utilizat")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Noduri" })).toHaveAttribute("href", "/nodes");
      for (const english of ["Accounts", "Resellers", "Nodes", "Plans", "Administration", "Role"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("reports a failed load in Romanian", async () => {
    mockStatsGet.mockRejectedValue(new Error("boom"));
    await i18n.changeLanguage("ro");
    try {
      renderDashboard();

      expect(await screen.findByRole("alert")).toHaveTextContent("Statisticile panoului nu au putut fi încărcate");
      expect(screen.getByRole("button", { name: "Reîncercați" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
