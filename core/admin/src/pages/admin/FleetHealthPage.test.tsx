import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDateTime } from "@phpanel/core-shared/lib/format";

const { mockHealth } = vi.hoisted(() => ({ mockHealth: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ fleet: { health: mockHealth } }));

import { FleetHealthPage } from "./FleetHealthPage";

function entry(over: Record<string, unknown> = {}) {
  return {
    node_id: "n1", name: "web-1", hostname: "web-1.example.test", ip_address: "192.0.2.10",
    status: "active", bootstrapped: true, revoked: false, received_at: "2026-11-20T09:59:55Z",
    uptime_seconds: 3600, tenant_count: 4, cpu_pct: 12, mem_pct: 30, disk_pct: 40, is_fresh: true,
    ...over,
  };
}

describe("FleetHealthPage", () => {
  beforeEach(() => {
    mockHealth.mockReset();
  });

  afterEach(async () => {
    vi.useRealTimers();
    await i18n.changeLanguage("en");
  });

  it("shows a failed first load with a retry, not the empty state", async () => {
    const user = userEvent.setup();
    mockHealth.mockRejectedValueOnce(new Error("Request failed (HTTP 502)"));
    mockHealth.mockResolvedValue({ data: [] });
    render(<FleetHealthPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Request failed (HTTP 502)");
    expect(screen.queryByText("No nodes registered yet")).not.toBeInTheDocument();
    expect(screen.queryByText(/updated/)).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("No nodes registered yet")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the cards and the time of the last good load when a poll fails", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const loadedAt = new Date("2026-11-20T10:00:00Z");
    vi.setSystemTime(loadedAt);
    mockHealth.mockResolvedValueOnce({ data: [entry()] });
    mockHealth.mockRejectedValue(new Error("Request failed (HTTP 502)"));
    render(<FleetHealthPage />);

    expect(await screen.findByText("web-1")).toBeInTheDocument();
    expect(screen.getByText(`updated ${formatDateTime(loadedAt, true)}`, { exact: false })).toBeInTheDocument();

    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });

    expect(await screen.findByRole("alert")).toHaveTextContent("Request failed (HTTP 502)");
    expect(screen.getByText("web-1")).toBeInTheDocument();
    expect(screen.getByText(`updated ${formatDateTime(loadedAt, true)}`, { exact: false })).toBeInTheDocument();
  });

  it("ignores a slow poll after newer fleet data arrives", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let finish!: (result: { data: ReturnType<typeof entry>[] }) => void;
    mockHealth.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    mockHealth.mockResolvedValue({ data: [entry({ name: "current" })] });
    render(<FleetHealthPage />);
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(await screen.findByText("current")).toBeInTheDocument();
    await act(async () => finish({ data: [entry({ name: "old" })] }));
    expect(screen.getByText("current")).toBeInTheDocument();
    expect(screen.queryByText("old")).not.toBeInTheDocument();
  });

  it("keeps a node that reports no load figures neutral", async () => {
    mockHealth.mockResolvedValue({
      data: [entry({ cpu_pct: undefined, mem_pct: undefined, disk_pct: undefined })],
    });
    render(<FleetHealthPage />);

    expect(await screen.findByText("No load data")).toHaveAttribute("data-variant", "outline");
  });

  it("marks a node that never sent a heartbeat as never connected, below real problems", async () => {
    mockHealth.mockResolvedValue({
      data: [
        entry({ node_id: "n-new", name: "a-new", received_at: undefined, is_fresh: false, cpu_pct: undefined, mem_pct: undefined, disk_pct: undefined }),
        entry({ node_id: "n-down", name: "z-down", is_fresh: false }),
        entry({ node_id: "n-warn", name: "m-warn", cpu_pct: 80 }),
      ],
    });
    render(<FleetHealthPage />);

    expect(await screen.findByText("Never connected")).toHaveAttribute("data-variant", "secondary");
    expect(screen.getAllByText("Offline")).toHaveLength(1);
    expect(screen.getByText("Offline")).toHaveAttribute("data-variant", "destructive");
    expect(screen.getByText("Warning")).toHaveAttribute("data-variant", "warning");
    expect(screen.getByText("Warning").querySelector("svg")).toHaveAttribute("aria-hidden", "true");
    const names = screen.getAllByText(/^(a-new|z-down|m-warn)$/).map((el) => el.textContent);
    expect(names).toEqual(["z-down", "m-warn", "a-new"]);
  });

  it("shows sizes, times and counts with the shared formats, in the panel language", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.setSystemTime(new Date("2026-11-20T10:00:00Z"));
    mockHealth.mockResolvedValue({
      data: [entry({ uptime_seconds: 90_000, cpu_pct: 45.34, cpu_count: 1, mem_total_bytes: 8 * 1024 ** 3, disk_total_bytes: 1536 * 1024 ** 3 })],
    });
    const { unmount } = render(<FleetHealthPage />);

    const card = (await screen.findByText("web-1")).closest("[data-slot=card]") as HTMLElement;
    expect(card).toHaveTextContent("5 seconds ago");
    expect(card).toHaveTextContent("1d 1h");
    expect(card).toHaveTextContent("1 core");
    expect(card).not.toHaveTextContent("1 cores");
    expect(card).toHaveTextContent("8 GB");
    expect(card).toHaveTextContent("1.5 TB");
    expect(card).toHaveTextContent("45.3%");
    unmount();

    await i18n.changeLanguage("ro");
    render(<FleetHealthPage />);
    const roCard = (await screen.findByText("web-1")).closest("[data-slot=card]") as HTMLElement;
    expect(screen.getByRole("heading", { name: "Starea flotei" })).toBeInTheDocument();
    expect(roCard).toHaveTextContent("Ultimul semnal");
    expect(roCard).toHaveTextContent("acum 5 secunde");
    expect(roCard).toHaveTextContent("1 z 1 h");
    expect(roCard).toHaveTextContent("1 nucleu");
    expect(roCard).toHaveTextContent("1,5 TB");
    expect(roCard).toHaveTextContent("45,3%");
    expect(roCard).toHaveTextContent("Sănătos");
    expect(rawKeys()).toEqual([]);
  });

  it("uses the shared placeholder for values a node has not reported", async () => {
    mockHealth.mockResolvedValue({
      data: [entry({ received_at: undefined, is_fresh: false, agent_version: "", cpu_pct: undefined, mem_pct: undefined, disk_pct: undefined })],
    });
    render(<FleetHealthPage />);

    const card = (await screen.findByText("web-1")).closest("[data-slot=card]") as HTMLElement;
    expect(card).not.toHaveTextContent("\u2014");
    expect(within(card).getAllByText("-")).toHaveLength(7);
  });

  it("explains a failure that carries no message", async () => {
    mockHealth.mockRejectedValue("boom");
    render(<FleetHealthPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the data. Try again.");
    expect(screen.queryByText("No nodes registered yet")).not.toBeInTheDocument();
  });
});
