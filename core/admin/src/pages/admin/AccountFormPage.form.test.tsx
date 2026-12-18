import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  getAccount: vi.fn(),
  createAccount: vi.fn(),
  updateAccount: vi.fn(),
  listPlans: vi.fn(),
  listResellers: vi.fn(),
  listNodes: vi.fn(),
  listRuntimes: vi.fn(),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  accounts: { get: api.getAccount, create: api.createAccount, update: api.updateAccount },
  plans: { list: api.listPlans },
  resellers: { list: api.listResellers },
  nodes: { list: api.listNodes },
  runtimes: { list: api.listRuntimes },
}));

vi.mock("sonner", () => ({ toast: { success: api.toastSuccess, error: api.toastError } }));

import { AccountFormPage } from "./AccountFormPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderForm(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Link to="/accounts/new">jump to new</Link>
      <Routes>
        <Route path="/accounts/new" element={<AccountFormPage />} />
        <Route path="/accounts/:id" element={<AccountFormPage />} />
        <Route path="/accounts" element={<div>Accounts</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

function combobox(text: string) {
  const found = screen.getAllByRole("combobox").find((item) => item.textContent?.includes(text));
  expect(found).toBeDefined();
  return found!;
}

beforeEach(() => {
  for (const fn of Object.values(api)) fn.mockReset();
  api.getAccount.mockResolvedValue({
    data: { node_id: "n1", plan_id: "p1", main_domain: "acct.example.test", home_dir: "/home/acct", runtime_name: "php", runtime_version: "8.5" },
  });
  api.createAccount.mockResolvedValue({ data: {} });
  api.updateAccount.mockResolvedValue({ data: {} });
  api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10 }] });
  api.listResellers.mockResolvedValue({ data: [] });
  api.listNodes.mockResolvedValue({ data: [{ id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting" }] });
  api.listRuntimes.mockResolvedValue({ data: [{ name: "php", version: "8.5" }] });
});

describe("AccountFormPage create", () => {
  it("sends no reseller and no node after choosing the direct and automatic options", async () => {
    const user = userEvent.setup();
    renderForm("/accounts/new");

    await user.type(await screen.findByLabelText("Username"), "acct");
    await user.type(screen.getByLabelText("Email"), "ana@example.test");
    await user.type(screen.getByLabelText("First name (optional)"), " Ana ");
    await user.type(screen.getByLabelText("Last name (optional)"), "Șerban");
    await user.type(screen.getByLabelText("Password"), "s3cret-pass");
    await user.type(screen.getByLabelText("Confirm password"), "s3cret-pass");
    await user.type(screen.getByLabelText("First domain"), "acct.example.test");

    await user.click(combobox("Direct account (no reseller)"));
    await user.click(await screen.findByRole("option", { name: "Direct account (no reseller)" }));
    await user.click(combobox("Select a plan..."));
    await user.click(await screen.findByRole("option", { name: "Seeded (10 MB)" }));
    // A single node is preselected; the operator switches back to automatic.
    await user.click(combobox("web1"));
    await user.click(await screen.findByRole("option", { name: "Auto-select" }));

    await user.click(screen.getByRole("button", { name: "Create account" }));

    await waitFor(() => expect(api.createAccount).toHaveBeenCalledTimes(1));
    const payload = api.createAccount.mock.calls[0][0];
    expect(payload).toMatchObject({ username: "acct", email: "ana@example.test", first_name: "Ana", last_name: "Șerban", main_domain: "acct.example.test", plan_id: "p1" });
    expect(payload.reseller_id).toBeUndefined();
    expect(payload.node_id).toBeUndefined();
  });

  it("offers plans the operator created and hides plans that belong to a reseller", async () => {
    api.listResellers.mockResolvedValue({ data: [{ id: "reseller-id", username: "res" }] });
    api.listPlans.mockResolvedValue({
      data: [
        { id: "p1", name: "Seeded", disk_space_mb: 10 },
        { id: "p2", name: "Gold", disk_space_mb: 20, created_by: "owner-id" },
        { id: "p3", name: "Reseller plan", disk_space_mb: 30, created_by: "reseller-id" },
      ],
    });
    const user = userEvent.setup();
    renderForm("/accounts/new");

    await screen.findByLabelText("Username");
    await user.click(combobox("Select a plan..."));
    expect(await screen.findByRole("option", { name: "Gold (20 MB)" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Seeded (10 MB)" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Reseller plan (30 MB)" })).not.toBeInTheDocument();
  });

  it("does not offer or preselect a DNS-only node", async () => {
    api.listNodes.mockResolvedValue({
      data: [
        { id: "n2", name: "ns2", hostname: "ns2.example.test", node_type: "dns_only" },
        { id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting" },
      ],
    });
    const user = userEvent.setup();
    renderForm("/accounts/new");

    await screen.findByLabelText("Username");
    // web1 is the only node that can host accounts, so it is preselected.
    await user.click(combobox("web1"));
    expect(await screen.findByRole("option", { name: "web1 (web1.example.test)" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "ns2 (ns2.example.test)" })).not.toBeInTheDocument();
  });
});

describe("AccountFormPage edit", () => {
  it("names the account being edited", async () => {
    renderForm("/accounts/a1");

    expect(await screen.findByRole("heading", { name: "Edit account acct.example.test" })).toBeInTheDocument();
    expect(screen.getByText("/home/acct")).toBeInTheDocument();
  });

  it("keeps the account's current plan selectable when a reseller owns it", async () => {
    api.listResellers.mockResolvedValue({ data: [{ id: "reseller-id", username: "res" }] });
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Reseller plan", disk_space_mb: 30, created_by: "reseller-id" }] });
    renderForm("/accounts/a1");

    await screen.findByRole("button", { name: "Update account" });
    expect(combobox("Reseller plan (30 MB)")).toBeInTheDocument();
  });
});

describe("AccountFormPage loading and saving", () => {
  it("shows an error with a retry when the account cannot be loaded", async () => {
    api.getAccount.mockRejectedValueOnce(new Error("Account not found"));
    const user = userEvent.setup();
    renderForm("/accounts/a1");

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Account not found");
    expect(screen.queryByRole("button", { name: "Update account" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back to accounts" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("heading", { name: "Edit account acct.example.test" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("reports a failed save in a toast and in the form", async () => {
    api.updateAccount.mockRejectedValue(new Error("Plan not found"));
    const user = userEvent.setup();
    renderForm("/accounts/a1");

    await user.click(await screen.findByRole("button", { name: "Update account" }));

    await waitFor(() => expect(api.toastError).toHaveBeenCalledWith("Plan not found"));
    expect(screen.getByRole("alert")).toHaveTextContent("Plan not found");
  });
});

describe("AccountFormPage overrides", () => {
  it("says that 0 turns Redis off instead of making it unlimited", async () => {
    renderForm("/accounts/a1");

    await screen.findByRole("button", { name: "Update account" });
    expect(screen.getByText("Leave blank to inherit the plan. 0 means unlimited, except Redis memory, where 0 turns Redis off.")).toBeInTheDocument();
  });
});

describe("AccountFormPage labels", () => {
  it("ties the edit form labels to their fields", async () => {
    renderForm("/accounts/a1");

    await screen.findByRole("button", { name: "Update account" });
    expect(screen.getByLabelText("Disk space (MB)")).toHaveAttribute("type", "number");
    const overrides = screen.getAllByRole("spinbutton");
    expect(overrides).toHaveLength(7);
    for (const field of overrides) expect(field).toHaveAccessibleName();
    expect(screen.getByLabelText("Plan *")).toHaveAttribute("role", "combobox");
  });

  it("ties the create form pickers to their labels", async () => {
    renderForm("/accounts/new");

    await screen.findByLabelText("Username");
    expect(screen.getByLabelText("Parent reseller")).toHaveAttribute("role", "combobox");
    expect(screen.getByLabelText("Node")).toHaveAttribute("role", "combobox");
  });
});

describe("AccountFormPage loading and language", () => {
  it("shows the page loader while the form loads", () => {
    api.listPlans.mockReturnValue(new Promise(() => {}));
    renderForm("/accounts/a1");

    expect(within(screen.getByRole("status")).getByText("Loading...")).toHaveClass("sr-only");
  });

  it("shows the plan size in the largest fitting unit", async () => {
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Big", disk_space_mb: 2048 }] });
    renderForm("/accounts/a1");

    await screen.findByRole("button", { name: "Update account" });
    expect(combobox("Big (2 GB)")).toBeInTheDocument();
  });

  it.each(["/accounts/new", "/accounts/a1"])("is fully translated into Romanian at %s", async (path) => {
    api.getAccount.mockResolvedValue({
      data: { node_id: "n1", plan_id: "p1", main_domain: "acct.example.test", home_dir: "/home/acct", runtime_name: "php", runtime_version: "8.4" },
    });
    await i18n.changeLanguage("ro");
    try {
      renderForm(path);

      await screen.findByLabelText("Plan *");
      if (path.endsWith("new")) {
        expect(screen.getByLabelText("Primul domeniu")).toBeInTheDocument();
        expect(screen.getByLabelText("Reseller părinte")).toHaveTextContent("Cont direct (fără reseller)");
        expect(screen.getByLabelText("Nod")).toBeInTheDocument();
        expect(screen.getByLabelText("Confirmați parola")).toBeInTheDocument();
        expect(screen.getByLabelText("Nume afișat")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Înapoi la conturi" })).toBeInTheDocument();
      } else {
        expect(screen.getByLabelText("Suprascriere memorie Redis (MB)")).toBeInTheDocument();
        expect(screen.getByRole("combobox", { name: "Runtime" })).toBeInTheDocument();
        expect(screen.getByRole("combobox", { name: "Versiune" })).toHaveTextContent("8.4 (indisponibil)");
        expect(screen.getByLabelText("Număr maxim de cutii poștale")).toBeInTheDocument();
        expect(screen.getByText(/Lăsați gol pentru a moșteni valoarea din plan\./)).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Actualizați contul" })).toBeInTheDocument();
      }
      expect(rawKeys(["acct.example.test", "example.com"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("AccountFormPage route change", () => {
  it("starts an empty form when the address goes from an account to a new one", async () => {
    const user = userEvent.setup();
    renderForm("/accounts/a1");
    await screen.findByRole("heading", { name: "Edit account acct.example.test" });
    expect(screen.getByText("/home/acct")).toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "jump to new" }));

    expect(await screen.findByLabelText("Username")).toHaveValue("");
    expect(screen.getByRole("heading", { name: "Create account" })).toBeInTheDocument();
    expect(screen.queryByText("/home/acct")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Plan *")).toHaveTextContent("Select a plan...");
  });
});

it("changes eligible nodes when the selected plan kind changes", async () => {
  api.listPlans.mockResolvedValue({ data: [{ id: "p2", name: "Sites", kind: "static", disk_space_mb: 10 }] });
  api.listNodes.mockResolvedValue({ data: [
    { id: "n1", name: "web1", hostname: "web1.test", node_type: "hosting" },
    { id: "n2", name: "sites", hostname: "sites.test", node_type: "static" },
  ] });
  const user = userEvent.setup();
  renderForm("/accounts/new");
  await screen.findByLabelText("Username");
  await user.click(combobox("Select a plan..."));
  await user.click(await screen.findByRole("option", { name: /Sites/ }));
  await user.click(combobox("sites.test"));
  expect(screen.queryByRole("option", { name: /web1/ })).not.toBeInTheDocument();
  expect(screen.getByRole("option", { name: /sites.test/ })).toBeInTheDocument();
});

it("keeps a static account on static plans and never sends PHP or database limits", async () => {
  api.getAccount.mockResolvedValue({ data: { kind: "static", plan_id: "p1", node_id: "n1" } });
  api.listPlans.mockResolvedValue({ data: [
    { id: "p1", name: "Sites", kind: "static", disk_space_mb: 100 },
    { id: "p2", name: "Web", kind: "hosting", disk_space_mb: 100 },
  ] });
  const user = userEvent.setup();
  renderForm("/accounts/a1");
  await screen.findByRole("button", { name: "Update account" });
  expect(api.listRuntimes).not.toHaveBeenCalled();
  expect(screen.queryByText(/Redis/)).not.toBeInTheDocument();
  expect(screen.getAllByRole("spinbutton")).toHaveLength(3);
  await user.click(combobox("Sites"));
  expect(screen.queryByRole("option", { name: /Web/ })).not.toBeInTheDocument();
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: "Update account" }));
  expect(api.updateAccount).toHaveBeenCalledTimes(1);
  const payload = api.updateAccount.mock.calls[0][1];
  expect(payload).not.toHaveProperty("runtime_name");
  expect(payload).not.toHaveProperty("override_max_databases");
});
