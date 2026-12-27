/**
 * AuditLogPage. An audit search that silently drops entries is worse than
 * none: the date bounds must cover the whole local day, every resource the
 * backend writes must be selectable, and a failed load must say so.
 */

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { mockList } = vi.hoisted(() => ({ mockList: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({
  auditLogs: { list: mockList },
}));

import { AuditLogPage } from "./AuditLogPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const USER_ID = "58ec2a36-7b15-4142-8f9c-494c858abf75";

const ENTRY = {
  id: "l1", user_id: USER_ID, role: "owner", action: "delete", resource_type: "database",
  resource_id: "db-1", ip_address: "192.0.2.10", details: { name: "shop_db" },
  created_at: "2026-11-25T10:00:00Z",
};

const lastParams = () => mockList.mock.calls[mockList.mock.calls.length - 1][0];

describe("AuditLogPage", () => {
  beforeEach(() => {
    mockList.mockReset();
    mockList.mockResolvedValue({ data: [], meta: { page: 1, per_page: 25, total: 0 } });
  });

  it("searches the whole local day for both date bounds", async () => {
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-25" } });
    fireEvent.change(screen.getByLabelText("Until"), { target: { value: "2026-11-25" } });

    await waitFor(() => expect(lastParams().until).toBe(new Date(2026, 10, 25, 23, 59, 59).toISOString().replace(".000Z", ".999999Z")));
    expect(lastParams().since).toBe(new Date(2026, 10, 25).toISOString());
  });

  it("shows a failed load with a retry instead of loading forever", async () => {
    mockList.mockRejectedValueOnce(new Error("Could not load the audit log"));
    mockList.mockResolvedValue({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 1 } });
    const user = userEvent.setup();
    render(<AuditLogPage />);

    const banner = await screen.findByRole("alert");
    expect(banner).toHaveTextContent("Could not load the audit log");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();

    await user.click(within(banner).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("db-1")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the page loader until the entries arrive", async () => {
    mockList.mockReturnValue(new Promise(() => {}));
    render(<AuditLogPage />);

    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("never shows rows from a slower, older request", async () => {
    let resolveSlow: (v: unknown) => void = () => {};
    mockList.mockReturnValueOnce(new Promise((resolve) => { resolveSlow = resolve; }));
    mockList.mockResolvedValue({ data: [], meta: { page: 1, per_page: 25, total: 0 } });
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalledTimes(1));

    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-25" } });
    await waitFor(() => expect(mockList).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText("Loading...")).not.toBeInTheDocument());

    await act(async () => resolveSlow({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 1 } }));
    expect(screen.queryByText("db-1")).not.toBeInTheDocument();
  });

  it("offers the choice of earlier versions, made in the panel or by billing", async () => {
    const user = userEvent.setup();
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByLabelText("Action"));
    expect(await screen.findByRole("option", { name: "Turn on earlier versions" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Turn off earlier versions" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ action: "service.revisions.off" }));

    await user.click(screen.getByLabelText("Resource"));
    await user.click(await screen.findByRole("option", { name: "Earlier versions of static sites" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ resource_type: "static_revisions" }));
  });

  it("labels every filter and names the pager buttons", async () => {
    mockList.mockResolvedValue({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 60 } });
    render(<AuditLogPage />);

    expect(await screen.findByRole("button", { name: "Next page" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled();
    expect(screen.getByRole("combobox", { name: "Action" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Resource" })).toBeInTheDocument();
    expect(screen.getByLabelText("Since")).toHaveAttribute("type", "date");
    expect(screen.getByLabelText("Until")).toHaveAttribute("type", "date");
  });

  it("starts again from the first page when a filter changes", async () => {
    mockList.mockResolvedValue({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 60 } });
    const user = userEvent.setup();
    render(<AuditLogPage />);

    await user.click(await screen.findByRole("button", { name: "Next page" }));
    await waitFor(() => expect(lastParams().page).toBe(2));

    await user.click(screen.getByRole("combobox", { name: "Action" }));
    await user.click(await screen.findByRole("option", { name: "Delete" }));
    await waitFor(() => expect(lastParams()).toMatchObject({ action: "delete", page: 1 }));
  });

  it("filters by resources the backend writes", async () => {
    const user = userEvent.setup();
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("combobox", { name: "Resource" }));
    expect(await screen.findByRole("option", { name: "CSM block" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "App registry" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Database" }));

    await waitFor(() => expect(lastParams().resource_type).toBe("database"));
  });

  it("filters by impersonation", async () => {
    const user = userEvent.setup();
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("combobox", { name: "Action" }));
    await user.click(await screen.findByRole("option", { name: "Impersonate" }));

    await waitFor(() => expect(lastParams().action).toBe("impersonate"));
  });

  it("says who acted", async () => {
    mockList.mockResolvedValue({
      data: [
        { ...ENTRY, username: "ops", user_email: "ops@example.test" },
        { ...ENTRY, id: "l2", resource_id: "db-2", user_email: "old@example.test" },
        { ...ENTRY, id: "l3", resource_id: "db-3" },
      ],
      meta: { page: 1, per_page: 25, total: 3 },
    });
    render(<AuditLogPage />);

    expect(await screen.findByText("ops")).toHaveAttribute("title", "ops@example.test");
    expect(screen.queryByText("ops@example.test")).not.toBeInTheDocument();
    expect(screen.getByText("old@example.test")).toBeInTheDocument();
    // A deleted user has no name or address left; the ID still tells actors apart.
    expect(screen.getByText(USER_ID)).toBeInTheDocument();
    expect(screen.getAllByText("Administrator")).toHaveLength(3);
  });

  it("opens the full entry as readable JSON", async () => {
    mockList.mockResolvedValue({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 1 } });
    const user = userEvent.setup();
    render(<AuditLogPage />);

    await user.click(await screen.findByRole("button", { name: "View" }));

    const dialog = await screen.findByRole("dialog");
    expect(dialog.querySelector("pre")).toHaveTextContent(JSON.stringify(ENTRY, null, 2), { normalizeWhitespace: false });
  });

  it("names actions, resources and times in plain words", async () => {
    mockList.mockResolvedValue({
      data: [ENTRY, { ...ENTRY, id: "l2", action: "future.action", resource_type: "future_thing", resource_id: "x-2" }],
      meta: { page: 1, per_page: 25, total: 60 },
    });
    render(<AuditLogPage />);

    const row = (await screen.findByText("db-1")).closest("tr")!;
    expect(within(row).getByText("Delete")).toBeInTheDocument();
    expect(within(row).getByText("Database")).toBeInTheDocument();
    expect(within(row).getByText(formatDateTime(ENTRY.created_at, true))).toBeInTheDocument();
    // A value this build has no text for is shown as the API sent it.
    const unknown = screen.getByText("x-2").closest("tr")!;
    expect(within(unknown).getByText("future.action")).toBeInTheDocument();
    expect(within(unknown).getByText("future thing")).toBeInTheDocument();
    expect(screen.getByText("Page 1 of 3, 60 entries")).toBeInTheDocument();
    for (const name of ["Time", "User", "Action", "Resource", "Resource ID", "IP", "Details"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
  });

  it("has a text for every action and resource it can filter by", async () => {
    const user = userEvent.setup();
    render(<AuditLogPage />);
    await waitFor(() => expect(mockList).toHaveBeenCalled());

    await user.click(screen.getByRole("combobox", { name: "Resource" }));
    const resources = (await screen.findAllByRole("option")).map((option) => option.textContent ?? "");
    expect(resources).toHaveLength(78);
    expect(resources).toEqual(expect.arrayContaining(["Billing integration", "Billing credential", "Managed account"]));
    // Raw names are lower case; a translated one starts with a capital, a digit or a brand name.
    expect(resources.filter((label) => /^[a-z]/.test(label) && !/^cPanel/.test(label))).toEqual([]);
    expect(resources.slice(1)).toEqual([...resources.slice(1)].sort((a, b) => a.localeCompare(b, "en")));
  });

  describe("in Romanian", () => {
    afterEach(async () => {
      await i18n.changeLanguage("en");
    });

    it("translates the filters, the table and the pager", async () => {
      await i18n.changeLanguage("ro");
      mockList.mockResolvedValue({ data: [ENTRY], meta: { page: 1, per_page: 25, total: 60 } });
      render(<AuditLogPage />);

      const row = (await screen.findByText("db-1")).closest("tr")!;
      expect(within(row).getByText("Ștergere")).toBeInTheDocument();
      expect(within(row).getByText("Bază de date")).toBeInTheDocument();
      expect(screen.getByLabelText("De la")).toHaveAttribute("type", "date");
      expect(screen.getByRole("columnheader", { name: "Data și ora" })).toBeInTheDocument();
      expect(screen.getByText("Pagina 1 din 3, 60 de intrări")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Resetați filtrele" })).toBeInTheDocument();
      expect(rawKeys(["192.0.2.10"])).toEqual([]);
    });
  });

  it("has Romanian text for every English string of this page", () => {
    const ro = i18n.getResourceBundle("ro", "translation");
    const missing = Object.keys(i18n.getResourceBundle("en", "translation"))
      .filter((key) => key.startsWith("auditLog.") && !(key in ro));
    expect(missing).toEqual([]);
  });
});
