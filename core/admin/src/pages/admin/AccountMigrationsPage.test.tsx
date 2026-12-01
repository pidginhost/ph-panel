import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({ list: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ accountMigrations: { list: api.list } }));

import { AccountMigrationsPage } from "./AccountMigrationsPage";

const longError = "restore failed on the destination node: " + "tar: unexpected end of archive ".repeat(12).trim();
const row = {
  id: "m1",
  account_id: "a1",
  source_node_id: "n1",
  dest_node_id: "n2",
  status: "failed",
  phase: "restoring_destination",
  error: longError,
  started_at: "2026-01-01T10:00:00Z",
  created_at: "2026-01-01T10:00:00Z",
  updated_at: "2026-01-01T10:05:00Z",
  username: "moved-account",
};

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  api.list.mockReset().mockResolvedValue({ data: [row] });
});

describe("AccountMigrationsPage", () => {
  it("uses the same page heading level as the other admin pages", async () => {
    render(<AccountMigrationsPage />);

    expect(await screen.findByRole("heading", { level: 2, name: "Account migrations" })).toHaveClass("font-bold");
  });

  it("shows a failed first load as an error with a retry, not as an empty list", async () => {
    api.list.mockRejectedValueOnce(new Error("Migrations unavailable"));
    const user = userEvent.setup();
    render(<AccountMigrationsPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Migrations unavailable");
    expect(screen.queryByText("No account migrations")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("moved-account")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("reports a failed refresh and keeps the rows it already has", async () => {
    const user = userEvent.setup();
    render(<AccountMigrationsPage />);
    await screen.findByText("moved-account");

    api.list.mockRejectedValueOnce(new Error("Migrations unavailable"));
    await user.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Migrations unavailable");
    expect(screen.getByText("moved-account")).toBeInTheDocument();
  });

  it("shows the empty state only after a successful empty load", async () => {
    api.list.mockResolvedValue({ data: [] });
    render(<AccountMigrationsPage />);

    expect(await screen.findByText("No account migrations")).toBeInTheDocument();
    expect(screen.getByText(/use Move to another node on the Accounts page/)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("lets the operator read the whole failure reason", async () => {
    render(<AccountMigrationsPage />);

    expect(await screen.findByTitle(longError)).toHaveTextContent(longError);
  });

  it("labels the unfiltered choice of each filter in plain words", async () => {
    api.list.mockResolvedValue({
      data: [row, { ...row, id: "m2", status: "running", phase: "backing_up", error: "", username: "moving-account" }],
    });
    render(<AccountMigrationsPage />);

    await screen.findByText("moving-account");
    expect(screen.getAllByRole("combobox").map((filter) => filter.textContent)).toEqual(["All statuses", "All phases"]);
  });

  it("shows status, phase and times in words, not as backend values", async () => {
    api.list.mockResolvedValue({
      data: [row, { ...row, id: "m2", status: "success", phase: "completed", error: "", username: "done-account", finished_at: "2026-01-01T10:09:00Z" }],
    });
    render(<AccountMigrationsPage />);

    const failed = (await screen.findByText("moved-account")).closest("tr")!;
    expect(within(failed).getByText("Failed")).toHaveAttribute("data-variant", "destructive");
    expect(within(failed).getByText("Restoring destination")).toBeInTheDocument();
    expect(within(failed).getByText(formatDateTime(row.started_at))).toBeInTheDocument();
    expect(within(failed).getByText(`Updated ${formatDateTime(row.updated_at)}`)).toBeInTheDocument();
    const done = screen.getByText("done-account").closest("tr")!;
    expect(within(done).getAllByText("Completed")[0]).toHaveAttribute("data-variant", "default");
    expect(within(done).getByText(formatDateTime("2026-01-01T10:09:00Z"))).toBeInTheDocument();
    expect(screen.queryByText("failed")).not.toBeInTheDocument();
  });

  it("translates the whole list into Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      render(<AccountMigrationsPage />);

      const failed = (await screen.findByText("moved-account")).closest("tr")!;
      expect(within(failed).getByText("Eșuat")).toBeInTheDocument();
      expect(within(failed).getByText("Restaurare pe destinație")).toBeInTheDocument();
      expect(within(failed).getByText(formatDateTime(row.started_at))).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Migrări de conturi" })).toBeInTheDocument();
      // The same word as the status column of the other lists and as this page's filter.
      expect(screen.getByRole("columnheader", { name: "Stare" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("says the account is being switched to the new node, not that a pointer moves", async () => {
    api.list.mockResolvedValue({ data: [{ ...row, status: "running", phase: "moving_panel_pointer", error: "" }] });
    render(<AccountMigrationsPage />);

    expect(await screen.findByText("Switching account to new node")).toBeInTheDocument();
    await i18n.changeLanguage("ro");
    try {
      expect(await screen.findByText("Trecere cont pe noul nod")).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows a phase this build does not know as sent, with spaces", async () => {
    api.list.mockResolvedValue({ data: [{ ...row, status: "running", phase: "syncing_dns_zone", error: "" }] });
    render(<AccountMigrationsPage />);

    expect(await screen.findByText("syncing dns zone")).toBeInTheDocument();
  });

  it("names the filter choices in words", async () => {
    api.list.mockResolvedValue({
      data: [row, { ...row, id: "m2", status: "running", phase: "backing_up", error: "", username: "moving-account" }],
    });
    const user = userEvent.setup();
    render(<AccountMigrationsPage />);
    await screen.findByText("moving-account");

    await user.click(screen.getAllByRole("combobox")[0]);
    expect(await screen.findByRole("option", { name: "Failed" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Running" }));
    expect(screen.queryByText("moved-account")).not.toBeInTheDocument();

    await user.click(screen.getAllByRole("combobox")[1]);
    expect(await screen.findByRole("option", { name: "Backing up" })).toBeInTheDocument();
  });

  it("lists migrations beyond the first page of the server answer", async () => {
    api.list.mockImplementation(({ page }: { page: number }) => Promise.resolve(page === 1
      ? { data: [row], meta: { page: 1, per_page: 1, total: 2 } }
      : { data: [{ ...row, id: "m2", username: "older-account" }], meta: { page: 2, per_page: 1, total: 2 } }));
    render(<AccountMigrationsPage />);

    expect(await screen.findByText("older-account")).toBeInTheDocument();
    expect(screen.getByText("moved-account")).toBeInTheDocument();
  });

  it("stays on the page being read when the list refreshes", async () => {
    api.list.mockImplementation(() => Promise.resolve({
      data: Array.from({ length: 12 }, (_, i) => ({ ...row, id: `m${i}`, username: `account-${i}` })),
    }));
    const user = userEvent.setup();
    render(<AccountMigrationsPage />);
    await screen.findByText("account-0");

    await user.click(screen.getByRole("button", { name: "Next page" }));
    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByText("Page 2 of 2")).toBeInTheDocument();
    expect(api.list).toHaveBeenCalledTimes(2);
    expect(screen.getByText("account-11")).toBeInTheDocument();
  });

  it("stops refreshing once the page is left", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const { unmount } = render(<AccountMigrationsPage />);
      await screen.findByText("moved-account");
      await vi.advanceTimersByTimeAsync(15000);
      expect(api.list).toHaveBeenCalledTimes(2);

      unmount();
      await vi.advanceTimersByTimeAsync(60000);
      expect(api.list).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });
});
