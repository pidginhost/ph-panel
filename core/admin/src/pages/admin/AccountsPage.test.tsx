import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { api, auth, toast } = vi.hoisted(() => ({
  api: { accounts: vi.fn(), plans: vi.fn(), suspend: vi.fn(), activate: vi.fn(), terminate: vi.fn(), resellerAccounts: vi.fn(), resellerPlans: vi.fn() },
  auth: { user: { role: "owner" } },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({
  accounts: { listAll: api.accounts, suspend: api.suspend, activate: api.activate, terminate: api.terminate },
  plans: { list: api.plans },
  nodes: {},
  users: {},
}));
vi.mock("../../lib/api/reseller", () => ({
  accounts: { list: api.resellerAccounts, suspend: api.suspend, activate: api.activate },
  plans: { list: api.resellerPlans },
}));
vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (state: typeof auth) => unknown) => selector(auth),
}));
vi.mock("sonner", () => ({ toast }));

import { AccountsPage } from "./AccountsPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

const alice = { contact: { first_name: "Ana", last_name: "Șerban", email: "buyer@example.test" }, id: "a1", username: "alice", email: "alice@mail.example.test", main_domain: "shop.example.test", status: "active", plan_id: "p", reseller_username: "ana" };
const bob = { id: "a2", username: "bob", email: "bob@other.example.test", main_domain: "blog.example.test", status: "suspended", suspension_reason: "reseller", plan_id: "p", reseller_username: "anamaria" };

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset().mockResolvedValue({ data: [] });
  toast.success.mockReset();
  toast.error.mockReset();
  auth.user.role = "owner";
  api.accounts.mockResolvedValue({ data: [alice, bob] });
});

function renderPage() {
  return render(<MemoryRouter><TooltipProvider><AccountsPage /></TooltipProvider></MemoryRouter>);
}

describe("AccountsPage list", () => {
  it("explains how to lift a billing hold without offering a second suspension", async () => {
    api.accounts.mockResolvedValue({ data: [{ ...alice, billing_hold: true }] });
    renderPage();
    expect(await screen.findByText("Suspended")).toBeInTheDocument();
    expect(screen.getByText("Lift this hold in the billing system.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Activate" })).not.toBeInTheDocument();
  });

  it("says who suspended an account that its reseller suspended", async () => {
    renderPage();

    expect(await screen.findByText("By the reseller")).toBeInTheDocument();
    expect(screen.queryByText("reseller")).not.toBeInTheDocument();
  });

  it("shows the status in words with the colours the other lists use", async () => {
    renderPage();

    expect(await screen.findByText("Active")).toHaveAttribute("data-variant", "default");
    expect(screen.getByText("Suspended")).toHaveAttribute("data-variant", "destructive");
    expect(screen.queryByText("active")).not.toBeInTheDocument();
  });

  it("names the status filter choices and the role in words", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("alice");
    expect(screen.getAllByText("Customer")).toHaveLength(2);

    await user.click(screen.getAllByRole("combobox")[1]);
    await user.click(await screen.findByRole("option", { name: "Suspended" }));

    await waitFor(() => expect(screen.queryByText("alice")).not.toBeInTheDocument());
    expect(screen.getByText("bob")).toBeInTheDocument();
  });

  it("shows the dedicated addresses an account holds, to the owner and to a reseller", async () => {
    api.accounts.mockResolvedValue({ data: [{ ...alice, dedicated_ips: ["192.0.2.7", "2001:db8::7"] }, bob] });
    const { unmount } = renderPage();
    expect(await screen.findByText("192.0.2.7, 2001:db8::7")).toBeInTheDocument();
    unmount();

    auth.user.role = "reseller";
    api.resellerAccounts.mockResolvedValue({ data: [{ ...alice, dedicated_ips: ["192.0.2.7"] }] });
    renderPage();
    expect(await screen.findByText("192.0.2.7")).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Dedicated IP" })).toBeInTheDocument();
  });

  it("links each account to its restore page", async () => {
    renderPage();
    await screen.findByText("alice");

    const links = screen.getAllByRole("link", { name: "Restore selected files, databases or mail" });
    expect(links.map((link) => link.getAttribute("href"))).toEqual(["/tenants/a1/restore", "/tenants/a2/restore"]);
  });

  it("shows a reseller the usage in the largest fitting unit", async () => {
    auth.user.role = "reseller";
    api.resellerAccounts.mockResolvedValue({
      data: [{ id: "a3", main_domain: "client.example.test", status: "active", plan_id: "p", home_dir: "/home/c", disk_used_mb: 2048, bandwidth_used_mb: 512, redis_used_mb: 64, override_redis_max_memory_mb: 1024, cpu_pct_5min: 45 }],
    });
    renderPage();

    const row = (await screen.findByText("client.example.test")).closest("tr")!;
    expect(within(row).getByText("2 GB")).toBeInTheDocument();
    expect(within(row).getByText("512 MB")).toBeInTheDocument();
    expect(within(row).getByText("64 MB / 1 GB")).toBeInTheDocument();
    expect(within(row).getByText("45%")).toBeInTheDocument();
  });

  it("labels the unfiltered choice of each filter in plain words", async () => {
    renderPage();

    await screen.findByText("Active");
    expect(screen.getByText("All resellers")).toBeInTheDocument();
    expect(screen.getByText("All statuses")).toBeInTheDocument();
    expect(screen.queryByText("All Reseller")).not.toBeInTheDocument();
  });

  it.each([
    ["a domain", "shop.example"],
    ["an email address", "alice@mail.example.test"],
    ["a username", "ALI"],
    ["a customer", "ANA Șerban"],
    ["a billing email", "buyer@example.test"],
  ])("finds an account by %s", async (_what, query) => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("alice");

    await user.type(screen.getByPlaceholderText("Search by customer, email, username or domain"), query);

    await waitFor(() => expect(screen.queryByText("bob")).not.toBeInTheDocument());
    expect(screen.getByText("alice")).toBeInTheDocument();
  });

  it("lists only the picked reseller, not names that contain it", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("alice");

    await user.click(screen.getAllByRole("combobox")[0]);
    await user.click(await screen.findByRole("option", { name: "ana" }));

    await waitFor(() => expect(screen.queryByText("bob")).not.toBeInTheDocument());
    expect(screen.getByText("alice")).toBeInTheDocument();
  });
});

describe("AccountsPage confirmations", () => {
  it("names the account and says what stops before suspending it", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: "Suspend account alice?" })).toBeInTheDocument();
    expect(within(dialog).getByText(/websites go offline/)).toBeInTheDocument();
    expect(within(dialog).getByText(/mail/)).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Suspend" }));
    await waitFor(() => expect(api.suspend).toHaveBeenCalledExactlyOnceWith("a1"));
  });

  it("keeps the suspend dialog open with a pending button until the server answers", async () => {
    let finish!: () => void;
    api.suspend.mockImplementation(() => new Promise((resolve) => { finish = () => resolve({ data: null }); }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Suspend" }));

    expect(await within(screen.getByRole("alertdialog")).findByRole("button", { name: "Suspending..." })).toBeDisabled();
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Cancel" })).toBeDisabled();

    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Account suspended");
  });

  it("keeps the dialog open after a failed activation so it can be retried", async () => {
    api.activate.mockRejectedValueOnce(new Error("Node offline"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Activate" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Activate" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Node offline"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Activate" })).toBeEnabled();
  });

  it("names the account before activating it", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Activate" }));
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: "Activate account bob?" })).toBeInTheDocument();
  });

  it("names the account in the change plan dialog", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Change plan" }))[0]);
    expect(within(screen.getByRole("dialog")).getByRole("heading", { name: "Change plan for alice" })).toBeInTheDocument();
  });

  it("names a reseller's account by its domain", async () => {
    auth.user.role = "reseller";
    api.resellerAccounts.mockResolvedValue({ data: [{ id: "a3", main_domain: "client.example.test", status: "active", plan_id: "p" }] });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    expect(within(screen.getByRole("alertdialog")).getByRole("heading", { name: "Suspend account client.example.test?" })).toBeInTheDocument();
  });
});

describe("AccountsPage in Romanian", () => {
  it("translates the owner list and the terminate question", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("De către reseller")).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Cont nou" })).toBeInTheDocument();
      expect(screen.getByPlaceholderText("Căutați după client, email, utilizator sau domeniu")).toBeInTheDocument();
      expect(screen.getByText("Toți resellerii")).toBeInTheDocument();
      expect(screen.getAllByRole("button", { name: "Schimbați planul" })).toHaveLength(2);

      await user.click(screen.getAllByRole("button", { name: "Ștergeți definitiv" })[0]);
      const dialog = screen.getByRole("alertdialog");
      expect(within(dialog).getByRole("heading", { name: "Ștergeți definitiv contul alice?" })).toBeInTheDocument();
      expect(dialog).toHaveTextContent("Acțiunea nu poate fi anulată.");
      expect(rawKeys([alice.main_domain, bob.main_domain])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the list a reseller sees", async () => {
    auth.user.role = "reseller";
    api.resellerAccounts.mockResolvedValue({
      data: [{ id: "a3", main_domain: "client.example.test", status: "suspended", plan_id: "p", home_dir: "/home/c", disk_used_mb: 2048, error_count_5min: 2 }],
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByRole("button", { name: /Spațiu utilizat/ })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: /Erori \(5 min\)/ })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Activați" })).toBeInTheDocument();
      expect(screen.getByText("Suspendat")).toBeInTheDocument();
      expect(rawKeys(["client.example.test"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("AccountsPage wording", () => {
  it("says what a termination deletes without naming internal services", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Terminate" }))[0]);
    const dialog = screen.getByRole("alertdialog");
    expect(dialog).toHaveTextContent("Permanently deletes the account with its websites, databases, mailboxes and files.");
    expect(dialog).not.toHaveTextContent(/tenant|agent|php-fpm/);
  });

  it("says what comes back before activating an account", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Activate" }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Its websites come back online, mail delivery resumes and the user can sign in again.");
  });

  it("says sign in, not log in, in the suspend question", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("the user cannot sign in");
  });
});

describe("AccountsPage terminate", () => {
  it("keeps the dialog open with a pending button until the account is terminated", async () => {
    let finish!: () => void;
    api.terminate.mockImplementation(() => new Promise((resolve) => { finish = () => resolve({ data: null }); }));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Terminate" }))[0]);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Terminate" }));

    const pending = await within(screen.getByRole("alertdialog")).findByRole("button", { name: "Terminating..." });
    expect(pending).toBeDisabled();
    expect(api.terminate).toHaveBeenCalledExactlyOnceWith("a1");

    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Account terminated");
    await waitFor(() => expect(api.accounts).toHaveBeenCalledTimes(2));
  });

  it("keeps the dialog open after a failed termination so it can be retried", async () => {
    api.terminate.mockRejectedValueOnce(new Error("Node offline"));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Terminate" }))[0]);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Terminate" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Node offline"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Terminate" })).toBeEnabled();
  });

  it("names an account that has no username by its domain", async () => {
    api.accounts.mockResolvedValue({ data: [{ id: "a4", main_domain: "nouser.example.test", status: "active", plan_id: "p" }] });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Terminate" }));
    expect(within(screen.getByRole("alertdialog")).getByRole("heading", { name: "Terminate account nouser.example.test?" })).toBeInTheDocument();
  });
});

describe("account action errors", () => {
  it.each(["en", "ro"])("have a message for every code the account handlers return (%s)", (lng) => {
    for (const code of ["suspend_failed", "activate_failed", "terminate_failed", "plan_change_failed", "no_eligible_node", "runtime_not_available_on_node"]) {
      expect(i18n.exists(`errors.${code}`, { lng, fallbackLng: [] }), `${lng} errors.${code}`).toBe(true);
    }
  });
});

describe("AccountsPage paging", () => {
  it("stays on the page of the account that was just suspended", async () => {
    const many = Array.from({ length: 12 }, (_, i) => ({ ...alice, id: `a${i}`, username: `user-${String(i).padStart(2, "0")}` }));
    api.accounts.mockResolvedValue({ data: many });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("user-00");

    await user.click(screen.getByRole("button", { name: "Next page" }));
    const row = screen.getByText("user-11").closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Suspend" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Suspend" }));

    await waitFor(() => expect(api.accounts).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    expect(screen.getByText("user-11")).toBeInTheDocument();
  });

  it("keeps the rows under the error when the reload after an action fails", async () => {
    api.accounts.mockResolvedValueOnce({ data: [alice, bob] }).mockRejectedValueOnce(new Error("List unavailable"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("alice")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Suspend" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Suspend" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("List unavailable");
    expect(screen.getByText("alice")).toBeInTheDocument();
    expect(screen.getByText("bob")).toBeInTheDocument();
  });
});

describe("AccountsPage missing values", () => {
  it("shows the shared placeholder for an account without a domain, plan or reseller", async () => {
    api.accounts.mockResolvedValue({ data: [{ id: "a3", username: "carol", status: "active" }] });
    renderPage();

    const row = (await screen.findByText("carol")).closest("tr")!;
    expect(within(row).getAllByText("-").length).toBeGreaterThanOrEqual(2);
    expect(row).not.toHaveTextContent("\u2014");
  });
});
