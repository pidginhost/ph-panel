import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  getAccount: vi.fn(),
  updateAccount: vi.fn(),
  listPlans: vi.fn(),
  listResellers: vi.fn(),
  listNodes: vi.fn(),
  listRuntimes: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  accounts: { get: api.getAccount, update: api.updateAccount },
  plans: { list: api.listPlans },
  resellers: { list: api.listResellers },
  nodes: { list: api.listNodes },
  runtimes: { list: api.listRuntimes },
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn() } }));

import { AccountFormPage } from "./AccountFormPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderForm() {
  return render(
    <MemoryRouter initialEntries={["/accounts/a1"]}>
      <Routes>
        <Route path="/accounts/:id" element={<AccountFormPage />} />
        <Route path="/accounts" element={<div>Accounts</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  for (const fn of Object.values(api)) fn.mockReset();
  api.getAccount.mockResolvedValue({ data: { node_id: "n1", plan_id: "p1", runtime_name: "php", runtime_version: "8.4" } });
  api.updateAccount.mockResolvedValue({ data: {} });
  api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Plan" }] });
  api.listResellers.mockResolvedValue({ data: [] });
  api.listNodes.mockResolvedValue({ data: [] });
  api.listRuntimes.mockResolvedValue({ data: [{ name: "php", version: "8.5" }] });
});

describe("AccountFormPage node runtimes", () => {
  it("offers the account's plan from a later page", async () => {
    api.listPlans.mockResolvedValueOnce({ data: [{ id: "p0", name: "First plan", disk_space_mb: 10 }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: "p1", name: "Later plan", disk_space_mb: 20 }], meta: { page: 2, per_page: 1, total: 2 } });
    const user = userEvent.setup();
    renderForm();

    await screen.findByRole("button", { name: "Update account" });
    const plan = await waitFor(() => {
      const choice = screen.getAllByRole("combobox").find((item) => item.textContent?.includes("Later plan"));
      expect(choice).toBeDefined();
      return choice!;
    });
    await user.click(plan);
    expect(await screen.findByRole("option", { name: "Later plan (20 MB)" })).toBeInTheDocument();
    expect(api.listPlans.mock.calls).toEqual([[1], [2]]);
  });

  it.each(["listPlans", "listResellers", "listNodes"] as const)("keeps the form unavailable when a later %s page fails", async (list) => {
    api[list].mockResolvedValueOnce({ data: [{ id: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("Choices unavailable"));
    renderForm();

    expect(await screen.findByRole("alert")).toHaveTextContent("Choices unavailable");
    expect(screen.queryByRole("button", { name: "Update account" })).not.toBeInTheDocument();
    expect(api.updateAccount).not.toHaveBeenCalled();
    expect(api[list].mock.calls).toEqual([[1], [2]]);
  });

  it("stops loading choices and runtimes after leaving the form", async () => {
    let complete!: () => void;
    api.listPlans.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ id: "p1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = renderForm();
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(api.listPlans.mock.calls).toEqual([[1]]);
    expect(api.listRuntimes).not.toHaveBeenCalled();
  });

  it("loads choices for the account node and preserves its unavailable current version", async () => {
    const user = userEvent.setup();
    renderForm();

    await screen.findByRole("button", { name: "Update account" });
    expect(api.listRuntimes).toHaveBeenCalledExactlyOnceWith("n1");
    const version = screen.getByRole("combobox", { name: "Version" });
    expect(version).toHaveTextContent("8.4 (unavailable)");
    await user.click(version);
    expect(screen.getByRole("option", { name: "8.4 (unavailable)" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("option", { name: "8.5" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "8.3" })).not.toBeInTheDocument();
    await user.keyboard("{Escape}");
    await user.click(screen.getByRole("button", { name: "Update account" }));
    await waitFor(() => expect(api.updateAccount).toHaveBeenCalledWith("a1", expect.objectContaining({ runtime_name: "php", runtime_version: "8.4" })));
  });

  it("shows a runtime lookup failure instead of leaving the form loading", async () => {
    api.listRuntimes.mockRejectedValue(new Error("runtime lookup failed"));
    renderForm();
    expect(await screen.findByText("runtime lookup failed")).toBeInTheDocument();
    expect(api.updateAccount).not.toHaveBeenCalled();
  });
});
