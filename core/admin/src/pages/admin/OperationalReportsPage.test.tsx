/**
 * OperationalReportsPage. The toolbar must show translated labels, never
 * a raw locale key. A failed load must read as an error, never as an
 * empty list, and a report keeps the UTC day it was built for.
 */

import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList } = vi.hoisted(() => ({ mockList: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({
  operationalReports: { list: mockList },
}));

import { OperationalReportsPage } from "./OperationalReportsPage";

const REPORT = {
  id: "b2f6f1de-0b0c-4f0e-9a43-0f6f2f6f8b11",
  report_date: "2026-11-25T00:00:00Z",
  node_count: 3,
  event_count: 12,
  error_event_count: 1,
  warning_event_count: 2,
  service_down_count: 0,
  backup_failure_count: 0,
  event_type_counts: { service_down: 4 },
};

describe("OperationalReportsPage", () => {
  afterEach(async () => {
    mockList.mockReset();
    vi.unstubAllEnvs();
    await i18n.changeLanguage("en");
  });

  it("shows a failed load as an error with a retry, not as an empty list", async () => {
    mockList.mockRejectedValueOnce(new Error("Could not load operational reports"));
    mockList.mockResolvedValue({ data: { reports: [REPORT] } });
    render(<OperationalReportsPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load operational reports");
    expect(screen.queryByText("No reports yet")).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Service down: 4")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the reports on screen under the error when a refresh fails", async () => {
    mockList.mockResolvedValueOnce({ data: { reports: [REPORT] } }).mockRejectedValueOnce(new Error("Refresh failed"));
    render(<OperationalReportsPage />);

    await screen.findByText("Service down: 4");
    await userEvent.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("Service down: 4")).toBeInTheDocument();
  });

  it("says it is loading until the first answer arrives", async () => {
    mockList.mockReturnValue(new Promise(() => {}));
    render(<OperationalReportsPage />);

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByText("No reports yet")).not.toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("says there are no reports only after an empty answer", async () => {
    mockList.mockResolvedValue({ data: { reports: [] } });
    render(<OperationalReportsPage />);

    expect(await screen.findByRole("heading", { name: "No reports yet" })).toBeInTheDocument();
    expect(screen.getByText("A report is written for each day that has node events.")).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("labels a report with its UTC day west of UTC", async () => {
    vi.stubEnv("TZ", "America/New_York");
    mockList.mockResolvedValue({ data: { reports: [REPORT] } });
    render(<OperationalReportsPage />);

    const row = (await screen.findByText("Service down: 4")).closest("tr")!;
    expect(row.querySelector("td")).toHaveTextContent(/^Nov 25, 2026$/);
  });

  it("keeps an event type it has no text for as the server sent it", async () => {
    mockList.mockResolvedValue({ data: { reports: [{ ...REPORT, event_type_counts: { quota_exceeded: 2 } }] } });
    render(<OperationalReportsPage />);

    expect(await screen.findByText("quota_exceeded: 2")).toBeInTheDocument();
  });

  it("labels the refresh button", async () => {
    mockList.mockResolvedValue({ data: { reports: [] } });
    render(<OperationalReportsPage />);

    expect(await screen.findByRole("button", { name: "Refresh" })).toBeInTheDocument();
    expect(screen.queryByText(/common\./)).not.toBeInTheDocument();
  });

  it("names the period picker and the page in plain words", async () => {
    mockList.mockResolvedValue({ data: { reports: [] } });
    render(<OperationalReportsPage />);

    expect(await screen.findByRole("combobox", { name: "Period" })).toHaveTextContent("14 days");
    expect(screen.getByRole("heading", { name: "Operational reports" })).toBeInTheDocument();
  });

  it("writes the day the Romanian way in Romanian", async () => {
    await i18n.changeLanguage("ro");
    mockList.mockResolvedValue({ data: { reports: [REPORT] } });
    render(<OperationalReportsPage />);

    const row = (await screen.findByText("Serviciu oprit: 4")).closest("tr")!;
    expect(row.querySelector("td")).toHaveTextContent(/^25 nov\. 2026$/);
    expect(screen.getByRole("heading", { name: "Rapoarte operaționale" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("reports.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
