/**
 * Reseller audit log: load failures, day filters, filter values and rows.
 */

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";

const list = vi.hoisted(() => vi.fn());

vi.mock("../../lib/api/reseller", () => ({ auditLogs: { list } }));

import { AuditLogPage } from "./AuditLogPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

function entry(over: Record<string, unknown> = {}) {
  return {
    id: "log-1", user_id: "u-1", role: "reseller", action: "impersonate", resource_type: "user",
    resource_id: "res-1", ip_address: "203.0.113.5", details: { username: "ionut" },
    created_at: "2026-11-25T10:00:00Z", ...over,
  };
}

function renderPage() {
  return render(<TooltipProvider><AuditLogPage /></TooltipProvider>);
}

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  list.mockReset().mockResolvedValue({ data: [entry()], meta: { page: 1, per_page: 25, total: 1 } });
});

describe("reseller audit log", () => {
  it("shows a failed load with a retry instead of loading forever", async () => {
    const user = userEvent.setup();
    list.mockRejectedValueOnce(new Error("Audit log unavailable"));
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Audit log unavailable");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("res-1")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("filters whole local days, including the chosen until day", async () => {
    renderPage();
    await screen.findByText("res-1");

    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-25" } });
    fireEvent.change(screen.getByLabelText("Until"), { target: { value: "2026-11-25" } });

    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({
      since: new Date("2026-11-25T00:00:00").toISOString(),
      until: new Date("2026-11-25T23:59:59").toISOString().replace(".000Z", ".999999Z"),
    })));
  });

  it("keeps the newest filter's rows when an older request answers late", async () => {
    let completeOld!: () => void;
    renderPage();
    await screen.findByText("res-1");
    list.mockImplementationOnce(() => new Promise((resolve) => {
      completeOld = () => resolve({ data: [entry({ id: "old", resource_id: "res-old" })], meta: { page: 1, per_page: 25, total: 1 } });
    })).mockResolvedValueOnce({ data: [entry({ id: "new", resource_id: "res-new" })], meta: { page: 1, per_page: 25, total: 1 } });

    fireEvent.change(screen.getByLabelText("Since"), { target: { value: "2026-11-24" } });
    await waitFor(() => expect(completeOld).toBeDefined());
    fireEvent.change(screen.getByLabelText("Until"), { target: { value: "2026-11-25" } });
    expect(await screen.findByText("res-new")).toBeInTheDocument();
    await act(async () => { completeOld(); });

    expect(screen.getByText("res-new")).toBeInTheDocument();
    expect(screen.queryByText("res-old")).not.toBeInTheDocument();
  });

  it("offers the actions and resources the panel logs", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("res-1");

    await user.click(screen.getByLabelText("Action"));
    expect(await screen.findByRole("option", { name: "Impersonation sign-in" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Impersonate" }));
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ action: "impersonate" })));

    await user.click(screen.getByLabelText("Resource"));
    expect(screen.getByRole("option", { name: "Mailbox" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "email account" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "Plan" }));
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ resource_type: "plan" })));
  });

  it("offers the choice of earlier versions of static sites", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("res-1");

    await user.click(screen.getByLabelText("Resource"));
    await user.click(await screen.findByRole("option", { name: "Earlier versions of static sites" }));
    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ resource_type: "static_revisions" })));
  });

  it("says who acted and shows details as readable pairs", async () => {
    list.mockResolvedValue({
      data: [
        entry({ details: { username: "ionut", account_id: "acc-9" } }),
        entry({ id: "log-2", role: "account", resource_id: "res-2", details: null }),
      ],
      meta: { page: 1, per_page: 25, total: 2 },
    });
    renderPage();

    expect(await screen.findByText("username: ionut, account id: acc-9")).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Role" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "Reseller" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "Customer" })).toBeInTheDocument();
  });

  it("names the user who acted, by username, then email, never by ID", async () => {
    list.mockResolvedValue({
      data: [
        entry({ username: "pat", user_email: "pat@example.test" }),
        entry({ id: "log-2", resource_id: "res-2", user_email: "sam@example.test" }),
        entry({ id: "log-3", resource_id: "res-3" }),
      ],
      meta: { page: 1, per_page: 25, total: 3 },
    });
    renderPage();

    const first = (await screen.findByText("res-1")).closest("tr")!;
    expect(screen.getByRole("columnheader", { name: "User" })).toBeInTheDocument();
    expect(within(first).getByRole("cell", { name: "pat" })).toBeInTheDocument();
    expect(within(screen.getByText("res-2").closest("tr")!).getByRole("cell", { name: "sam@example.test" })).toBeInTheDocument();
    // A deleted user has no name left; the role column still says what they were.
    const third = screen.getByText("res-3").closest("tr")!;
    expect(third).not.toHaveTextContent("u-1");
    expect(within(third).getByRole("cell", { name: "Reseller" })).toBeInTheDocument();
  });

  it("names the page buttons", async () => {
    const user = userEvent.setup();
    list.mockResolvedValue({ data: [entry()], meta: { page: 1, per_page: 25, total: 60 } });
    renderPage();
    await screen.findByText("res-1");

    expect(screen.getByRole("button", { name: "Previous page" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Next page" }));

    await waitFor(() => expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 2 })));
  });

  it("shows a loader while the first page loads", async () => {
    let finish!: () => void;
    list.mockImplementationOnce(() => new Promise((resolve) => {
      finish = () => resolve({ data: [entry()], meta: { page: 1, per_page: 25, total: 1 } });
    }));
    renderPage();

    expect(screen.getByRole("status")).toBeInTheDocument();
    await act(async () => { finish(); });
    expect(await screen.findByText("res-1")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("names actions and resources in the rows, and keeps a value it does not know readable", async () => {
    list.mockResolvedValue({
      data: [
        entry({ action: "login", resource_type: "email_account" }),
        entry({ id: "log-2", resource_id: "res-2", action: "bulk_move", resource_type: "new_thing" }),
      ],
      meta: { page: 1, per_page: 25, total: 2 },
    });
    renderPage();

    const first = (await screen.findByText("res-1")).closest("tr")!;
    expect(within(first).getByRole("cell", { name: "Sign in" })).toBeInTheDocument();
    expect(within(first).getByRole("cell", { name: "Mailbox" })).toBeInTheDocument();
    const second = screen.getByText("res-2").closest("tr")!;
    expect(within(second).getByRole("cell", { name: "bulk move" })).toBeInTheDocument();
    expect(within(second).getByRole("cell", { name: "new thing" })).toBeInTheDocument();
  });

  it("counts the entries next to the page number", async () => {
    list.mockResolvedValue({ data: [entry()], meta: { page: 1, per_page: 25, total: 60 } });
    renderPage();

    expect(await screen.findByText("Page 1 of 3, 60 entries")).toBeInTheDocument();
  });

  it("is fully translated and shows the time in the panel language", async () => {
    list.mockResolvedValue({ data: [entry({ action: "login", resource_type: "plan" })], meta: { page: 1, per_page: 25, total: 60 } });
    await i18n.changeLanguage("ro");
    try {
      renderPage();
      const row = (await screen.findByText("res-1")).closest("tr")!;

      for (const name of ["Data și ora", "Rol", "Acțiune", "Resursă", "ID resursă", "Adresă IP", "Detalii"]) {
        expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
      }
      expect(within(row).getByRole("cell", { name: "Autentificare" })).toBeInTheDocument();
      expect(within(row).getByRole("cell", {
        name: new Date("2026-11-25T10:00:00Z").toLocaleString("ro", { dateStyle: "medium", timeStyle: "medium" }),
      })).toBeInTheDocument();
      expect(screen.getByLabelText("Acțiune")).toHaveTextContent("Toate acțiunile");
      expect(screen.getByLabelText("Resursă")).toHaveTextContent("Toate resursele");
      expect(screen.getByLabelText("De la")).toBeInTheDocument();
      expect(screen.getByLabelText("Până la")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Resetați filtrele" })).toBeInTheDocument();
      expect(screen.getByText("Pagina 1 din 3, 60 de intrări")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Jurnal de audit" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Pagina anterioară" })).toBeDisabled();
      expect(screen.getByRole("button", { name: "Pagina următoare" })).toBeEnabled();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
