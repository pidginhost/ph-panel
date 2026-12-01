import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";

const { api, auth } = vi.hoisted(() => ({
  api: {
    accounts: vi.fn(), resellerAccounts: vi.fn(), plans: vi.fn(), resellerPlans: vi.fn(),
    domains: vi.fn(), emails: vi.fn(), nodes: vi.fn(), resellers: vi.fn(), changePlan: vi.fn(),
  },
  auth: { user: { role: "owner" } },
}));

vi.mock("../../lib/api/admin", () => ({
  accounts: { listAll: api.accounts, changePlan: api.changePlan },
  plans: { list: api.plans },
  domains: { list: api.domains },
  emails: { list: api.emails },
  nodes: { list: api.nodes },
  resellers: { list: api.resellers },
  users: {},
}));
vi.mock("../../lib/api/reseller", () => ({
  accounts: { list: api.resellerAccounts, changePlan: api.changePlan },
  plans: { list: api.resellerPlans },
}));
vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (state: typeof auth) => unknown) => selector(auth),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { AccountsPage } from "./AccountsPage";
import { DomainsPage } from "./DomainsPage";
import { EmailsPage } from "./EmailsPage";
import { NodesPage } from "./NodesPage";
import { PlansPage } from "./PlansPage";
import { ResellersPage } from "./ResellersPage";

const cases = [
  { name: "accounts", Page: AccountsPage, load: api.accounts, role: "owner", row: { id: "a", username: "account-row", main_domain: "account.example.test", status: "active", plan_id: "p" }, label: "account-row" },
  { name: "reseller accounts", Page: AccountsPage, load: api.resellerAccounts, role: "reseller", row: { id: "a", main_domain: "reseller.example.test", status: "active", plan_id: "p" }, label: "reseller.example.test" },
  { name: "domains", Page: DomainsPage, load: api.domains, role: "owner", row: { id: "d", name: "domain.example.test", type: "primary", status: "active" }, label: "domain.example.test" },
  { name: "mailboxes", Page: EmailsPage, load: api.emails, role: "owner", row: { id: "e", local_part: "mailbox-row", quota_mb: 100, used_mb: 0, status: "active" }, label: "mailbox-row" },
  { name: "nodes", Page: NodesPage, load: api.nodes, role: "owner", row: { id: "n", name: "node-row", hostname: "node.example.test", status: "active", account_count: 0 }, label: "node-row" },
  { name: "resellers", Page: ResellersPage, load: api.resellers, role: "owner", row: { id: "r", username: "reseller-row", status: "active" }, label: "reseller-row" },
  { name: "plans", Page: PlansPage, load: api.plans, role: "owner", row: { id: "pl", name: "plan-row", disk_space_mb: 10 }, label: "plan-row" },
];

function renderPage(Page: typeof AccountsPage) {
  return render(<MemoryRouter><TooltipProvider><Page /></TooltipProvider></MemoryRouter>);
}

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset().mockResolvedValue({ data: [] });
  auth.user.role = "owner";
});

describe.each(cases)("$name pagination", ({ Page, load, role, row, label }) => {
  it("displays rows from a later page", async () => {
    auth.user.role = role;
    load.mockResolvedValueOnce({ data: [{ ...row, id: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ ...row, id: "second" }], meta: { page: 2, per_page: 1, total: 2 } });
    renderPage(Page);

    await waitFor(() => expect(screen.getAllByText(label)).toHaveLength(2));
    expect(load.mock.calls).toEqual([[1], [2]]);
  });

  it.each([1, 2])("reports a failure on page %i and retries the whole list", async (failedPage) => {
    auth.user.role = role;
    if (failedPage === 2) {
      load.mockResolvedValueOnce({ data: [row], meta: { page: 1, per_page: 1, total: 2 } });
    }
    load.mockRejectedValueOnce(new Error("List unavailable"));
    const user = userEvent.setup();
    renderPage(Page);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("List unavailable");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.queryByText(label)).not.toBeInTheDocument();

    load.mockResolvedValueOnce({ data: [row], meta: { page: 1, per_page: 1, total: 1 } });
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(label)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(load.mock.calls).toEqual(failedPage === 1 ? [[1], [1]] : [[1], [2], [1]]);
  });

  it("does not fetch more pages after unmount", async () => {
    auth.user.role = role;
    let complete!: () => void;
    load.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [row], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = renderPage(Page);
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });
    expect(load.mock.calls).toEqual([[1]]);
  });
});

// Empty-state headings of the lists this group owns.
const emptyTitles: Record<string, string> = {
  accounts: "No accounts yet",
  "reseller accounts": "No accounts yet",
  domains: "No domains yet",
  mailboxes: "No mailboxes yet",
  resellers: "No resellers yet",
  plans: "No plans defined",
};
const ownLists = cases.filter((c) => c.name in emptyTitles);

describe.each(ownLists)("$name load states", ({ name, Page, load, role }) => {
  it("shows a spinner while loading and the empty state after an empty load", async () => {
    auth.user.role = role;
    let complete!: () => void;
    load.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [] });
    }));
    const view = renderPage(Page);
    await waitFor(() => expect(complete).toBeDefined());
    expect(view.container.querySelector(".animate-spin")).toBeInTheDocument();
    // The loader names itself for screen readers only, never as visible text.
    expect(screen.getByText("Loading...")).toHaveClass("sr-only");

    await act(async () => { complete(); });
    expect(await screen.findByRole("heading", { name: emptyTitles[name] })).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });
});

describe.each(ownLists.filter((c) => "status" in c.row))("$name status", ({ Page, load, role, row }) => {
  it("shows the status in words with the shared colour", async () => {
    auth.user.role = role;
    load.mockResolvedValueOnce({ data: [row] });
    renderPage(Page);

    expect(await screen.findByText("Active")).toHaveAttribute("data-variant", "default");
    expect(screen.queryByText("active")).not.toBeInTheDocument();
  });
});

describe.each(["owner", "reseller"])("%s account plans", (role) => {
  it("does not allow a plan change while later choices are loading", async () => {
    auth.user.role = role;
    const loadAccounts = role === "owner" ? api.accounts : api.resellerAccounts;
    const loadPlans = role === "owner" ? api.plans : api.resellerPlans;
    loadAccounts.mockResolvedValue({ data: [cases[0].row] });
    let complete!: () => void;
    loadPlans.mockResolvedValueOnce({ data: [{ id: "p", name: "First plan" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockImplementationOnce(() => new Promise((resolve) => {
        complete = () => resolve({ data: [{ id: "p2", name: "Later plan" }], meta: { page: 2, per_page: 1, total: 2 } });
      }));
    const user = userEvent.setup();
    renderPage(AccountsPage);

    await waitFor(() => expect(complete).toBeDefined());
    if (role === "reseller") {
      expect(await screen.findByText("0 MB / ?")).toBeInTheDocument();
    }
    await user.click(await screen.findByRole("button", { name: "Change plan" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByRole("button", { name: "Change plan" })).toBeDisabled();
    expect(within(dialog).getByRole("combobox")).toBeDisabled();
    expect(api.changePlan).not.toHaveBeenCalled();
    await act(async () => { complete(); });
    await waitFor(() => expect(within(dialog).getByRole("combobox")).toBeEnabled());
  });

  it("blocks plan changes on a later page failure and allows retry", async () => {
    auth.user.role = role;
    const loadAccounts = role === "owner" ? api.accounts : api.resellerAccounts;
    const loadPlans = role === "owner" ? api.plans : api.resellerPlans;
    loadAccounts.mockResolvedValue({ data: [cases[0].row] });
    loadPlans.mockResolvedValueOnce({ data: [{ id: "p", name: "First plan" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("Plans unavailable"));
    const user = userEvent.setup();
    renderPage(AccountsPage);

    await user.click(await screen.findByRole("button", { name: "Change plan" }));
    const dialog = screen.getByRole("dialog");
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Plans unavailable");
    expect(within(dialog).getByRole("button", { name: "Change plan" })).toBeDisabled();
    expect(api.changePlan).not.toHaveBeenCalled();

    loadPlans.mockResolvedValueOnce({ data: [{ id: "p", name: "First plan" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: "p2", name: "Later plan" }], meta: { page: 2, per_page: 1, total: 2 } });
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(within(dialog).getByRole("combobox")).toBeEnabled());
    await user.click(within(dialog).getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: "Later plan" }));
    await user.click(within(dialog).getByRole("button", { name: "Change plan" }));
    await waitFor(() => expect(api.changePlan).toHaveBeenCalledWith("a", "p2"));
    expect(loadPlans.mock.calls).toEqual([[1], [2], [1], [2]]);
  });
});

it("ignores an old account list after the role changes", async () => {
  let complete!: () => void;
  api.accounts.mockResolvedValueOnce({ data: [cases[0].row], meta: { page: 1, per_page: 1, total: 3 } })
    .mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ ...cases[0].row, id: "old" }], meta: { page: 2, per_page: 1, total: 3 } });
    }));
  api.resellerAccounts.mockResolvedValue({ data: [cases[1].row] });
  const view = renderPage(AccountsPage);
  await waitFor(() => expect(complete).toBeDefined());
  auth.user.role = "reseller";
  view.rerender(<MemoryRouter><TooltipProvider><AccountsPage /></TooltipProvider></MemoryRouter>);
  expect(await screen.findByText(cases[1].label)).toBeInTheDocument();
  await act(async () => { complete(); });

  expect(screen.getByText(cases[1].label)).toBeInTheDocument();
  expect(screen.queryByText("account.example.test")).not.toBeInTheDocument();
  expect(api.accounts.mock.calls).toEqual([[1], [2]]);
});

it("keeps the nodes on screen under the error when a later polling page fails", async () => {
  const row = { ...cases[4].row, provision_state: "creating" };
  api.nodes.mockResolvedValueOnce({ data: [row] })
    .mockResolvedValueOnce({ data: [row], meta: { page: 1, per_page: 1, total: 2 } })
    .mockRejectedValueOnce(new Error("Node refresh unavailable"));
  vi.useFakeTimers();
  try {
    renderPage(NodesPage);
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByText("node-row")).toBeInTheDocument();
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
  } finally {
    vi.useRealTimers();
  }

  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("Node refresh unavailable");
  expect(screen.getByText("node-row")).toBeInTheDocument();
  api.nodes.mockResolvedValueOnce({ data: [{ ...row, provision_state: "ready" }] });
  const user = userEvent.setup();
  await user.click(within(alert).getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("node-row")).toBeInTheDocument();
  expect(screen.queryByText("creating")).not.toBeInTheDocument();
  expect(api.nodes.mock.calls).toEqual([[1], [1], [2], [1]]);
});
