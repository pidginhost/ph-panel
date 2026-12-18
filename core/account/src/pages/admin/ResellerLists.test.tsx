/**
 * Reseller panel lists.
 *
 * Reseller list endpoints return 25 rows a page; reading only the first page
 * hid every account, domain, mailbox and plan after it.
 */

import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";

const { api } = vi.hoisted(() => ({
  api: {
    accounts: vi.fn(), domains: vi.fn(), emails: vi.fn(), plans: vi.fn(), get: vi.fn(), update: vi.fn(),
    suspend: vi.fn(), activate: vi.fn(), deletePlan: vi.fn(),
  },
}));

vi.mock("../../lib/api/reseller", () => ({
  accounts: { list: api.accounts, get: api.get, update: api.update, suspend: api.suspend, activate: api.activate },
  resellerDomains: { list: api.domains },
  resellerEmails: { list: api.emails },
  plans: { list: api.plans, delete: api.deletePlan },
}));
vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (state: { user: { role: string } }) => unknown) => selector({ user: { role: "reseller" } }),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { AccountsPage } from "./AccountsPage";
import { AccountFormPage } from "./AccountFormPage";
import { DomainsPage } from "./DomainsPage";
import { EmailsPage } from "./EmailsPage";
import { PlansPage } from "./PlansPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset().mockResolvedValue({ data: [] });
});

function twoPages(load: ReturnType<typeof vi.fn>, row: Record<string, unknown>) {
  load.mockImplementation(async (page: number) => ({
    data: [{ ...row, id: `row-${page}` }],
    meta: { page, per_page: 1, total: 2 },
  }));
}

describe.each([
  { name: "accounts", Page: AccountsPage, load: api.accounts, row: { main_domain: "site.example.test", status: "active" }, label: "site.example.test" },
  { name: "domains", Page: DomainsPage, load: api.domains, row: { name: "domain.example.test", type: "addon", status: "active" }, label: "domain.example.test" },
  { name: "mailboxes", Page: EmailsPage, load: api.emails, row: { local_part: "box", domain_name: "mail.example.test", quota_mb: 100, used_mb: 0, status: "active" }, label: "box@mail.example.test" },
  { name: "plans", Page: PlansPage, load: api.plans, row: { name: "Starter", disk_space_mb: 1024, max_domains: 1, max_email_accounts: 5 }, label: "Starter" },
])("reseller $name", ({ Page, load, row, label }) => {
  it("shows rows from every page", async () => {
    twoPages(load, row);
    render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);

    await waitFor(() => expect(screen.getAllByText(label)).toHaveLength(2));
    expect(load.mock.calls.map(([page]) => page)).toEqual([1, 2]);
  });

  it("retries all pages after a later page fails without showing partial rows", async () => {
    const user = userEvent.setup();
    twoPages(load, row);
    load.mockResolvedValueOnce({ data: [{ ...row, id: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("List unavailable"));
    render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);

    expect(await screen.findByRole("alert")).toHaveTextContent("List unavailable");
    expect(screen.queryByText(label)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(screen.getAllByText(label)).toHaveLength(2));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(load.mock.calls.map(([page]) => page)).toEqual([1, 2, 1, 2]);
  });

  it("stops fetching pages after leaving the list", async () => {
    let complete!: () => void;
    load.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ ...row, id: "first" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(load.mock.calls).toEqual([[1]]);
  });
});

describe.each([
  { name: "accounts", Page: AccountsPage, title: "No accounts yet", create: { name: "New account", href: "/accounts/new" } },
  { name: "plans", Page: PlansPage, title: "No plans defined", create: { name: "New plan", href: "/plans/new" } },
  { name: "domains", Page: DomainsPage, title: "No domains yet", create: null },
  { name: "mailboxes", Page: EmailsPage, title: "No mailboxes yet", create: null },
])("empty reseller $name list", ({ Page, title, create }) => {
  it("explains the empty list instead of an empty table", async () => {
    render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);

    expect(await screen.findByRole("heading", { name: title })).toBeInTheDocument();
    expect(screen.queryByText("No results")).not.toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    if (create) {
      for (const link of screen.getAllByRole("link", { name: create.name })) expect(link).toHaveAttribute("href", create.href);
      expect(screen.getAllByRole("link", { name: create.name })).toHaveLength(2);
    }
  });

  it("does not show the empty state for a failed load", async () => {
    for (const mock of [api.accounts, api.domains, api.emails, api.plans]) mock.mockRejectedValue(new Error("List unavailable"));
    render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);

    expect(await screen.findByRole("alert")).toHaveTextContent("List unavailable");
    expect(screen.queryByRole("heading", { name: title })).not.toBeInTheDocument();
  });
});

describe("reseller plan list", () => {
  it("shows a limit of 0 as unlimited", async () => {
    api.plans.mockResolvedValue({ data: [
      { id: "p1", name: "Open", disk_space_mb: 0, max_domains: 0, max_email_accounts: 0 },
      { id: "p2", name: "Capped", disk_space_mb: 2048, max_domains: 3, max_email_accounts: 9 },
    ] });
    render(<MemoryRouter><TooltipProvider><PlansPage /></TooltipProvider></MemoryRouter>);

    const open = (await screen.findByText("Open")).closest("tr")!;
    expect(within(open).getAllByRole("cell", { name: "Unlimited" })).toHaveLength(3);
    expect(open).not.toHaveTextContent("0 MB");
    const capped = screen.getByText("Capped").closest("tr")!;
    expect(within(capped).getByRole("cell", { name: "2 GB" })).toBeInTheDocument();
    expect(within(capped).getByRole("cell", { name: "3" })).toBeInTheDocument();
  });
});

describe("reseller plan delete", () => {
  const plan = { id: "p1", name: "Starter", disk_space_mb: 1024, max_domains: 1, max_email_accounts: 5 };

  async function openDelete() {
    const user = userEvent.setup();
    api.plans.mockResolvedValue({ data: [plan] });
    render(<MemoryRouter><TooltipProvider><PlansPage /></TooltipProvider></MemoryRouter>);
    await user.click(await screen.findByRole("button", { name: "Delete" }));
    return { user, dialog: await screen.findByRole("alertdialog") };
  }

  it("keeps the dialog open and the button disabled until the server answers", async () => {
    let finish!: () => void;
    api.deletePlan.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve; }));
    const { user, dialog } = await openDelete();

    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(screen.getByRole("alertdialog")).toHaveTextContent('Delete "Starter"?');
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.queryByText("Starter")).not.toBeInTheDocument();
    expect(api.deletePlan).toHaveBeenCalledExactlyOnceWith("p1");
  });

  it("stays open when the delete is refused", async () => {
    api.deletePlan.mockRejectedValue(new Error("Plan is in use"));
    const { user, dialog } = await openDelete();

    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled());
    expect(screen.getByRole("alertdialog")).toHaveTextContent('Delete "Starter"?');
    // The open dialog hides the page behind it from the accessibility tree.
    expect(screen.getByRole("cell", { name: "Starter", hidden: true })).toBeInTheDocument();
  });
});

function renderAccounts() {
  return render(<MemoryRouter><TooltipProvider><AccountsPage /></TooltipProvider></MemoryRouter>);
}

describe("reseller account list", () => {
  const account = { id: "a1", main_domain: "site.example.test", home_dir: "/home/site", status: "active", disk_used_mb: 5 };

  it("shows each account's plan", async () => {
    api.accounts.mockResolvedValue({ data: [{ ...account, plan_id: "p1" }, { ...account, id: "a2", main_domain: "bare.example.test", username: "bare" }] });
    api.plans.mockResolvedValue({ data: [{ id: "p1", name: "Starter" }] });
    renderAccounts();

    expect(await screen.findByRole("cell", { name: "Starter" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Plan" })).toBeInTheDocument();
    const bare = screen.getByText("bare.example.test").closest("tr")!;
    expect(within(bare).getByRole("cell", { name: "-" })).toBeInTheDocument();
  });

  it("shows a billing hold even when the panel status is active", async () => {
    api.accounts.mockResolvedValue({ data: [{ ...account, status: "active", billing_hold: true }] });
    renderAccounts();
    expect(await screen.findByText("Suspended by billing")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
  });

  it("shows each account's username and finds accounts by username, domain or email", async () => {
    const user = userEvent.setup();
    api.accounts.mockResolvedValue({ data: [
      { ...account, username: "pat", email: "pat@mail.example.test" },
      { ...account, id: "a2", main_domain: "other.example.test", username: "sam", email: "sam@post.example.test" },
      { ...account, id: "a3", main_domain: "bare.example.test" },
    ] });
    renderAccounts();

    const search = await screen.findByPlaceholderText("Search by customer, email, username or domain");
    expect(screen.getByRole("columnheader", { name: "Username" })).toBeInTheDocument();
    expect(within(screen.getByText("site.example.test").closest("tr")!).getByRole("cell", { name: /^pat\s*pat@mail\.example\.test$/ })).toBeInTheDocument();
    expect(within(screen.getByText("bare.example.test").closest("tr")!).getAllByRole("cell", { name: "-" })).toHaveLength(2);

    await user.type(search, "SAM");
    await waitFor(() => expect(screen.queryByText("site.example.test")).not.toBeInTheDocument());
    expect(screen.getByText("other.example.test")).toBeInTheDocument();

    await user.clear(search);
    await user.type(search, "pat@mail");
    await waitFor(() => expect(screen.queryByText("other.example.test")).not.toBeInTheDocument());
    expect(screen.getByText("site.example.test")).toBeInTheDocument();

    await user.clear(search);
    await user.type(search, "bare.example");
    await waitFor(() => expect(screen.queryByText("site.example.test")).not.toBeInTheDocument());
    expect(screen.getByText("bare.example.test")).toBeInTheDocument();
  });

  it("names the account when suspending and keeps the search afterwards", async () => {
    const user = userEvent.setup();
    api.accounts.mockResolvedValue({ data: [account, { ...account, id: "a2", main_domain: "other.example.test" }] });
    renderAccounts();

    const search = await screen.findByPlaceholderText("Search by customer, email, username or domain");
    await user.type(search, "site");
    await waitFor(() => expect(screen.queryByText("other.example.test")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Suspend" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading")).toHaveTextContent("Suspend site.example.test?");
    expect(dialog).toHaveTextContent("Its websites go offline and the customer cannot sign in.");
    await user.click(within(dialog).getByRole("button", { name: "Suspend" }));

    expect(await screen.findByRole("button", { name: "Activate" })).toBeInTheDocument();
    expect(api.suspend).toHaveBeenCalledExactlyOnceWith("a1");
    expect(screen.getByRole("cell", { name: "Suspended" })).toBeInTheDocument();
    expect(search).toHaveValue("site");
    expect(screen.queryByText("other.example.test")).not.toBeInTheDocument();
    expect(api.accounts).toHaveBeenCalledTimes(1);
  });

  it("keeps the suspend dialog open with a disabled button until the server answers", async () => {
    const user = userEvent.setup();
    let finish!: () => void;
    api.suspend.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve; }));
    api.accounts.mockResolvedValue({ data: [account] });
    renderAccounts();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Suspend" }));

    expect(screen.getByRole("alertdialog")).toHaveTextContent("Suspend site.example.test?");
    expect(within(dialog).getByRole("button", { name: "Suspend" })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("keeps the suspend dialog open when the request fails", async () => {
    const user = userEvent.setup();
    api.suspend.mockRejectedValue(new Error("Server unavailable"));
    api.accounts.mockResolvedValue({ data: [account] });
    renderAccounts();

    await user.click(await screen.findByRole("button", { name: "Suspend" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Suspend" }));

    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Suspend" })).toBeEnabled());
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Suspend site.example.test?");
    expect(screen.getByRole("cell", { name: "Active", hidden: true })).toBeInTheDocument();
  });

  it("shows disk use in the largest fitting unit and a status this page does not know in words", async () => {
    api.accounts.mockResolvedValue({ data: [{ ...account, disk_used_mb: 2048, status: "pending" }] });
    renderAccounts();

    expect(await screen.findByRole("cell", { name: "2 GB" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "Pending" })).toBeInTheDocument();
  });

  it("offers Activate only for a suspension the reseller set", async () => {
    api.accounts.mockResolvedValue({ data: [
      { ...account, id: "mine", main_domain: "mine.example.test", status: "suspended", suspension_reason: "reseller" },
      { ...account, id: "provider", main_domain: "provider.example.test", status: "suspended", suspension_reason: "" },
      { ...account, id: "traffic", main_domain: "traffic.example.test", status: "suspended", suspension_reason: "bandwidth" },
    ] });
    renderAccounts();

    const mine = (await screen.findByText("mine.example.test")).closest("tr")!;
    const provider = screen.getByText("provider.example.test").closest("tr")!;
    const traffic = screen.getByText("traffic.example.test").closest("tr")!;
    expect(within(mine).getByRole("button", { name: "Activate" })).toBeInTheDocument();
    expect(within(provider).queryByRole("button", { name: "Activate" })).not.toBeInTheDocument();
    expect(within(provider).queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
    expect(provider).toHaveTextContent("By your provider");
    expect(within(traffic).queryByRole("button", { name: "Activate" })).not.toBeInTheDocument();
    expect(traffic).toHaveTextContent("Bandwidth limit reached");
  });
});

describe("reseller domain list", () => {
  const rows = [
    { id: "d1", name: "one.example.test", type: "main", status: "active", username: "pat" },
    { id: "d2", name: "two.example.test", type: "parked", status: "pending_dns", username: "sam" },
  ];

  it("shows type and status in words, in the table and in the filters", async () => {
    const user = userEvent.setup();
    api.domains.mockResolvedValue({ data: rows });
    render(<MemoryRouter><TooltipProvider><DomainsPage /></TooltipProvider></MemoryRouter>);

    const two = (await screen.findByText("two.example.test")).closest("tr")!;
    expect(within(two).getByRole("cell", { name: "Alias" })).toBeInTheDocument();
    expect(within(two).getByRole("cell", { name: "Waiting for DNS" })).toBeInTheDocument();
    expect(two).not.toHaveTextContent("pending_dns");
    expect(screen.getByRole("columnheader", { name: "Account" })).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    await user.click(await screen.findByRole("option", { name: "Waiting for DNS" }));
    await waitFor(() => expect(screen.queryByText("one.example.test")).not.toBeInTheDocument());
    await user.click(screen.getByRole("combobox", { name: "Type" }));
    expect(await screen.findByRole("option", { name: "Alias" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "parked" })).not.toBeInTheDocument();
  });

  it("marks a missing certificate and account with the shared placeholder", async () => {
    api.domains.mockResolvedValue({ data: [{ id: "d3", name: "bare.example.test", type: "main", status: "active" }] });
    render(<MemoryRouter><TooltipProvider><DomainsPage /></TooltipProvider></MemoryRouter>);

    const bare = (await screen.findByText("bare.example.test")).closest("tr")!;
    expect(within(bare).getAllByRole("cell", { name: "-" })).toHaveLength(2);
  });

  it("has a Romanian name for the account column", async () => {
    api.domains.mockResolvedValue({ data: rows });
    await i18n.changeLanguage("ro");
    try {
      render(<MemoryRouter><TooltipProvider><DomainsPage /></TooltipProvider></MemoryRouter>);
      expect(await screen.findByRole("columnheader", { name: "Cont" })).toBeInTheDocument();
      const two = screen.getByText("two.example.test").closest("tr")!;
      expect(within(two).getByRole("cell", { name: "Alias" })).toBeInTheDocument();
      expect(within(two).getByRole("cell", { name: "În așteptarea DNS" })).toBeInTheDocument();
      expect(rawKeys(["one.example.test", "two.example.test"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("reseller mailbox list", () => {
  it("shows sizes in the largest fitting unit and the status in words", async () => {
    const user = userEvent.setup();
    api.emails.mockResolvedValue({ data: [
      { id: "m1", local_part: "info", domain_name: "example.com", quota_mb: 2048, used_mb: 1536, status: "active" },
      { id: "m2", local_part: "old", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "suspended" },
    ] });
    render(<MemoryRouter><TooltipProvider><EmailsPage /></TooltipProvider></MemoryRouter>);

    const info = (await screen.findByText("info@example.com")).closest("tr")!;
    expect(within(info).getByRole("cell", { name: "2 GB" })).toBeInTheDocument();
    expect(within(info).getByRole("cell", { name: "1.5 GB" })).toBeInTheDocument();
    expect(within(info).getByRole("cell", { name: "Active" })).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: "Status" }));
    expect(await screen.findByRole("option", { name: "Suspended" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "suspended" })).not.toBeInTheDocument();
  });

  it("searches the whole address, not only the part before the @", async () => {
    const user = userEvent.setup();
    api.emails.mockResolvedValue({ data: [
      { id: "m1", local_part: "info", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "active" },
      { id: "m2", local_part: "info", domain_name: "other.test", quota_mb: 100, used_mb: 0, status: "active" },
    ] });
    render(<MemoryRouter><TooltipProvider><EmailsPage /></TooltipProvider></MemoryRouter>);

    await user.type(await screen.findByPlaceholderText("Address"), "example.com");

    await waitFor(() => expect(screen.queryByText("info@other.test")).not.toBeInTheDocument());
    expect(screen.getByText("info@example.com")).toBeInTheDocument();
  });
});

function renderAccountForm(path = "/accounts/new") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Link to="/accounts/new">jump to new</Link>
      <TooltipProvider>
        <Routes>
          <Route path="/accounts/new" element={<AccountFormPage />} />
          <Route path="/accounts/:id" element={<AccountFormPage />} />
          <Route path="/accounts" element={<div>Account list</div>} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>,
  );
}

describe("reseller account form", () => {
  it("offers plans from every page", async () => {
    const user = userEvent.setup();
    api.plans.mockImplementation(async (page: number) => ({
      data: [{ id: `plan-${page}`, name: `Plan ${page}` }],
      meta: { page, per_page: 1, total: 2 },
    }));
    renderAccountForm();

    await user.click(await screen.findByRole("combobox"));
    expect(await screen.findByRole("option", { name: "Plan 2" })).toBeInTheDocument();
  });

  it("sends a reseller with no plans to create one instead of a form that cannot be submitted", async () => {
    renderAccountForm();

    expect(await screen.findByText("Create a plan first")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New plan" })).toHaveAttribute("href", "/plans/new");
    expect(screen.queryByRole("button", { name: "Create account" })).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
  });

  it("names the back button", async () => {
    const user = userEvent.setup();
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    renderAccountForm();

    await user.click(await screen.findByRole("button", { name: "Back to accounts" }));

    expect(await screen.findByText("Account list")).toBeInTheDocument();
  });

  it("asks for the password twice and refuses a mismatch", async () => {
    const user = userEvent.setup();
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    renderAccountForm();

    await user.type(await screen.findByLabelText("Username"), "pat");
    await user.type(screen.getByLabelText("Email"), "pat@example.test");
    await user.type(screen.getByLabelText("Password"), "first-password");
    await user.type(screen.getByLabelText("Confirm password"), "other-password");
    await user.click(screen.getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: "Plan 1" }));
    await user.click(screen.getByRole("button", { name: "Create account" }));

    expect(await screen.findByText("Passwords do not match")).toBeInTheDocument();
  });

  it("has a Romanian name for every field of a new account", async () => {
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    await i18n.changeLanguage("ro");
    try {
      renderAccountForm();

      expect(await screen.findByLabelText("Primul domeniu")).toBeInTheDocument();
      expect(screen.getByLabelText("Confirmați parola")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Creați contul" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Înapoi la conturi" })).toBeInTheDocument();
      expect(screen.getByText("Detaliile contului")).toBeInTheDocument();
      for (const name of ["Nume de utilizator", "Email", "Parolă", "Nume afișat"]) {
        expect(screen.getByLabelText(name)).toBeInTheDocument();
      }
      expect(screen.getByRole("combobox", { name: /^Plan/ })).toHaveTextContent("Alegeți un plan...");
      expect(screen.getByRole("button", { name: "Creați contul" })).toBeInTheDocument();
      // The domain placeholder is an example value, not a key.
      expect(rawKeys(["example.com"])).toEqual([]);
      expect(screen.queryByLabelText("First domain")).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Confirm password")).not.toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("names the account being edited and ties each label to its field", async () => {
    api.get.mockResolvedValue({ data: { main_domain: "site.example.test", plan_id: "plan-1", override_max_domains: 4 } });
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    renderAccountForm("/accounts/a1");

    expect(await screen.findByRole("heading", { name: "Edit account site.example.test" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^Plan/ })).toHaveTextContent("Plan 1");
    expect(screen.getByLabelText("Max domains")).toHaveValue(4);
    expect(screen.getAllByRole("spinbutton")).toHaveLength(6);
    for (const field of screen.getAllByRole("spinbutton")) expect(field).toHaveAccessibleName();
  });

  it("opens an empty form when the address changes from an account to a new account", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { main_domain: "site.example.test", plan_id: "plan-1" } });
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    renderAccountForm("/accounts/a1");
    await screen.findByRole("heading", { name: "Edit account site.example.test" });

    await user.click(screen.getByRole("link", { name: "jump to new" }));

    expect(await screen.findByLabelText("Username")).toHaveValue("");
    expect(screen.getByRole("combobox", { name: /^Plan/ })).toHaveTextContent("Select a plan...");
  });

  it.each(["plans", "get"] as const)("recovers from a failed %s load before allowing edits", async (load) => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { plan_id: "plan-2", override_disk_space_mb: 512 } });
    api.plans.mockImplementation(async (page: number) => ({
      data: [{ id: `plan-${page}`, name: `Plan ${page}` }],
      meta: { page, per_page: 1, total: 2 },
    }));
    if (load === "plans") {
      api.plans.mockResolvedValueOnce({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }
    api[load].mockRejectedValueOnce(new Error("Account choices unavailable"));
    renderAccountForm("/accounts/a1");

    expect(await screen.findByRole("alert")).toHaveTextContent("Account choices unavailable");
    expect(screen.queryByRole("button", { name: "Update account" })).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    expect(api.update).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(screen.getByRole("combobox")).toHaveTextContent("Plan 2"));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update account" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledExactlyOnceWith("a1", expect.objectContaining({
      plan_id: "plan-2", override_disk_space_mb: 512,
    })));
    expect(await screen.findByText("Account list")).toBeInTheDocument();
    if (load === "plans") expect(api.plans.mock.calls).toEqual([[1], [2], [1], [2]]);
    expect(api.get.mock.calls).toEqual([["a1"], ["a1"]]);
  });

  it("waits for the last plan page before showing the form", async () => {
    let complete!: () => void;
    api.plans.mockResolvedValueOnce({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockImplementationOnce(() => new Promise((resolve) => {
        complete = () => resolve({ data: [{ id: "plan-2", name: "Plan 2" }], meta: { page: 2, per_page: 1, total: 2 } });
      }));
    renderAccountForm();

    await waitFor(() => expect(complete).toBeDefined());
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toBeInTheDocument();
    await act(async () => { complete(); });
    expect(await screen.findByRole("combobox")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("ignores a failed attempt's late account response after retry", async () => {
    const user = userEvent.setup();
    let complete!: () => void;
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }, { id: "plan-2", name: "Plan 2" }] })
      .mockRejectedValueOnce(new Error("Plans unavailable"));
    api.get.mockResolvedValue({ data: { plan_id: "plan-2", override_disk_space_mb: 512 } })
      .mockImplementationOnce(() => new Promise((resolve) => {
        complete = () => resolve({ data: { plan_id: "plan-1", override_disk_space_mb: 128 } });
      }));
    renderAccountForm("/accounts/a1");

    expect(await screen.findByRole("alert")).toHaveTextContent("Plans unavailable");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("combobox")).toHaveTextContent("Plan 2"));
    await act(async () => { complete(); });

    expect(screen.getByRole("combobox")).toHaveTextContent("Plan 2");
    await user.click(screen.getByRole("button", { name: "Update account" }));
    await waitFor(() => expect(api.update).toHaveBeenCalledExactlyOnceWith("a1", expect.objectContaining({
      plan_id: "plan-2", override_disk_space_mb: 512,
    })));
  });

  it("stops fetching plans after leaving the form", async () => {
    let complete!: () => void;
    api.plans.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = renderAccountForm();
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(api.plans.mock.calls).toEqual([[1]]);
  });

  it("stops fetching plans when the account load fails", async () => {
    let complete!: () => void;
    api.plans.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    api.get.mockRejectedValueOnce(new Error("Account unavailable"));
    renderAccountForm("/accounts/a1");

    expect(await screen.findByRole("alert")).toHaveTextContent("Account unavailable");
    await act(async () => { complete(); });

    expect(api.plans.mock.calls).toEqual([[1]]);
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Update account" })).not.toBeInTheDocument();
  });
});

describe("reseller pages in Romanian", () => {
  async function inRomanian(run: () => Promise<void>) {
    await i18n.changeLanguage("ro");
    try {
      await run();
    } finally {
      await i18n.changeLanguage("en");
    }
  }

  it("translates the account list and the suspend question", () => inRomanian(async () => {
    const user = userEvent.setup();
    api.accounts.mockResolvedValue({ data: [
      { id: "a1", main_domain: "site.example.test", home_dir: "/home/site", status: "active", disk_used_mb: 1536 },
      { id: "a2", main_domain: "full.example.test", home_dir: "/home/full", status: "suspended", suspension_reason: "bandwidth", disk_used_mb: 5 },
    ] });
    renderAccounts();

    const full = (await screen.findByText("full.example.test")).closest("tr")!;
    expect(screen.getByRole("heading", { name: "Conturi" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Cont nou" })).toBeInTheDocument();
    for (const name of ["Domeniu principal", "Folder home", "Plan", "Spațiu utilizat", "Stare", "Acțiuni"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
    expect(full).toHaveTextContent("Suspendat");
    expect(full).toHaveTextContent("Limita de trafic a fost atinsă");
    const site = screen.getByText("site.example.test").closest("tr")!;
    expect(site).toHaveTextContent("1,5 GB");
    expect(within(site).getByRole("button", { name: "Impersonați" })).toBeInTheDocument();
    await user.click(within(site).getByRole("button", { name: "Suspendați" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading")).toHaveTextContent("Suspendați site.example.test?");
    expect(dialog).toHaveTextContent("Site-urile contului devin indisponibile și clientul nu se mai poate autentifica.");
    expect(within(dialog).getByRole("button", { name: "Suspendați" })).toBeInTheDocument();
    expect(rawKeys(["site.example.test", "full.example.test"])).toEqual([]);
  }));

  it("translates the empty account list", () => inRomanian(async () => {
    renderAccounts();

    expect(await screen.findByRole("heading", { name: "Niciun cont încă" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  }));

  it("translates the plan list and the delete question", () => inRomanian(async () => {
    const user = userEvent.setup();
    api.plans.mockResolvedValue({ data: [{ id: "p1", name: "Starter", disk_space_mb: 0, max_domains: 1, max_email_accounts: 5, is_default: true }] });
    render(<MemoryRouter><TooltipProvider><PlansPage /></TooltipProvider></MemoryRouter>);

    const row = (await screen.findByText("Starter")).closest("tr")!;
    expect(screen.getByRole("heading", { name: "Planuri" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Plan nou" })).toBeInTheDocument();
    for (const name of ["Nume", "Disc", "Domenii", "Cutii poștale", "Implicit", "Acțiuni"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
    expect(within(row).getByRole("cell", { name: "Nelimitat" })).toBeInTheDocument();
    expect(within(row).getByRole("cell", { name: "Da" })).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: i18n.t("common.delete") }));

    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading")).toHaveTextContent('Ștergeți "Starter"?');
    expect(dialog).toHaveTextContent("Planul va fi șters definitiv.");
    expect(rawKeys()).toEqual([]);
  }));

  it("translates the mailbox list", () => inRomanian(async () => {
    api.emails.mockResolvedValue({ data: [
      { id: "m1", local_part: "info", domain_name: "example.test", quota_mb: 1536, used_mb: 512, status: "suspended" },
    ] });
    render(<MemoryRouter><TooltipProvider><EmailsPage /></TooltipProvider></MemoryRouter>);

    const row = (await screen.findByText("info@example.test")).closest("tr")!;
    expect(within(row).getByRole("cell", { name: "1,5 GB" })).toBeInTheDocument();
    expect(within(row).getByRole("cell", { name: "Suspendat" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Stare" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  }));

  it("translates the form of an account being edited", () => inRomanian(async () => {
    api.get.mockResolvedValue({ data: { main_domain: "site.example.test", plan_id: "plan-1", override_max_domains: 4 } });
    api.plans.mockResolvedValue({ data: [{ id: "plan-1", name: "Plan 1" }] });
    renderAccountForm("/accounts/a1");

    expect(await screen.findByRole("heading", { name: "Editați contul site.example.test" })).toBeInTheDocument();
    expect(screen.getByText("Suprascrieri de cote")).toBeInTheDocument();
    expect(screen.getByText("Lăsați un câmp gol pentru a folosi limita din plan. 0 înseamnă nelimitat și este refuzat acolo unde planul dumneavoastră are o limită.")).toBeInTheDocument();
    for (const name of [
      "Spațiu pe disc (MB)", "Trafic (MB)", "Număr maxim de domenii", "Număr maxim de subdomenii",
      "Număr maxim de cutii poștale", "Număr maxim de baze de date",
    ]) expect(screen.getByLabelText(name)).toHaveAttribute("placeholder", "Valoarea din plan");
    expect(screen.getByRole("button", { name: "Actualizați contul" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  }));

  it("translates the form shown to a reseller with no plans", () => inRomanian(async () => {
    renderAccountForm();

    expect(await screen.findByText("Creați mai întâi un plan")).toBeInTheDocument();
    expect(screen.getByText(/^Fiecare cont are nevoie de un plan și nu aveți încă niciunul\./)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Plan nou" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  }));
});
