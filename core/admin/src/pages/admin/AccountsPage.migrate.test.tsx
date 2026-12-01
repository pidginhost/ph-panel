import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";

const { api, auth, toast } = vi.hoisted(() => ({
  api: { accounts: vi.fn(), plans: vi.fn(), nodes: vi.fn(), migrate: vi.fn(), resellerAccounts: vi.fn(), resellerPlans: vi.fn() },
  auth: { user: { role: "owner" } },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({
  accounts: { listAll: api.accounts, migrate: api.migrate },
  plans: { list: api.plans },
  nodes: { list: api.nodes },
  users: {},
}));
vi.mock("../../lib/api/reseller", () => ({
  accounts: { list: api.resellerAccounts },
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

const account = { id: "a1", username: "acct", main_domain: "acct.example.test", status: "active", plan_id: "p", node_id: "n1", node_name: "web1" };

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset().mockResolvedValue({ data: [] });
  toast.success.mockReset();
  toast.error.mockReset();
  auth.user.role = "owner";
  api.accounts.mockResolvedValue({ data: [account] });
  api.nodes.mockResolvedValue({
    data: [
      { id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting", status: "active" },
      { id: "n2", name: "web2", hostname: "web2.example.test", node_type: "hosting", status: "active" },
      { id: "n3", name: "ns2", hostname: "ns2.example.test", node_type: "dns_only", status: "active" },
      { id: "n4", name: "web4", hostname: "web4.example.test", node_type: "hosting", status: "disabled" },
    ],
  });
  api.migrate.mockResolvedValue({ data: { migration: { id: "m1" } } });
});

function renderPage() {
  return render(<MemoryRouter><TooltipProvider><AccountsPage /></TooltipProvider></MemoryRouter>);
}

async function openMoveDialog(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "Move to another node" }));
  return screen.getByRole("dialog");
}

describe("AccountsPage move to another node", () => {
  it("starts a move to the chosen node and says where to follow it", async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openMoveDialog(user);

    expect(within(dialog).getByRole("heading", { name: "Move acct to another node" })).toBeInTheDocument();
    expect(within(dialog).getByText(/suspended while it is backed up and restored/)).toBeInTheDocument();
    const confirm = within(dialog).getByRole("button", { name: "Move account" });
    expect(confirm).toBeDisabled();

    await user.click(await within(dialog).findByRole("combobox", { name: "Destination node" }));
    // Only another active hosting node is a valid destination.
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["web2 (web2.example.test)"]);
    await user.click(screen.getByRole("option", { name: "web2 (web2.example.test)" }));
    await user.click(confirm);

    await waitFor(() => expect(api.migrate).toHaveBeenCalledExactlyOnceWith("a1", "n2"));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Move started. Follow its progress under Migrations."));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(api.accounts).toHaveBeenCalledTimes(2);
  });

  it("reports a refused move and keeps the dialog open", async () => {
    api.migrate.mockRejectedValue(new Error("This account is already being moved."));
    const user = userEvent.setup();
    renderPage();
    const dialog = await openMoveDialog(user);

    await user.click(await within(dialog).findByRole("combobox", { name: "Destination node" }));
    await user.click(screen.getByRole("option", { name: "web2 (web2.example.test)" }));
    await user.click(within(dialog).getByRole("button", { name: "Move account" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("This account is already being moved."));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("shows a failed node list with a retry instead of an empty picker", async () => {
    api.nodes.mockRejectedValueOnce(new Error("Nodes unavailable"));
    const user = userEvent.setup();
    renderPage();
    const dialog = await openMoveDialog(user);

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("Nodes unavailable");
    expect(within(dialog).getByRole("button", { name: "Move account" })).toBeDisabled();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument());
    await waitFor(() => expect(within(dialog).getByRole("combobox", { name: "Destination node" })).toBeEnabled());
  });

  it("says so when no other node can take the account", async () => {
    api.nodes.mockResolvedValue({ data: [{ id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting", status: "active" }] });
    const user = userEvent.setup();
    renderPage();
    const dialog = await openMoveDialog(user);

    expect(await within(dialog).findByText("No other active node can host this account.")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Move account" })).toBeDisabled();
  });

  it("does not offer the move to resellers", async () => {
    auth.user.role = "reseller";
    api.resellerAccounts.mockResolvedValue({ data: [account] });
    renderPage();

    await screen.findByText("acct.example.test");
    expect(screen.queryByRole("button", { name: "Move to another node" })).not.toBeInTheDocument();
  });
});
