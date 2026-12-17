import { act, render as renderBare, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactElement } from "react";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ list: vi.fn(), plans: vi.fn() }));

vi.mock("../../lib/api/reseller", () => ({
  cpanelMigrations: { list: api.list },
  plans: { list: api.plans },
}));

import { CpanelMigrationsPage } from "./CpanelMigrationsPage";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

// The screen keeps the open job in the address, so it needs a router around it.
function render(ui: ReactElement) {
  return renderBare(<MemoryRouter>{ui}</MemoryRouter>);
}

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  api.list.mockReset().mockResolvedValue([]);
  api.plans.mockReset().mockImplementation(async (page: number) => ({
    data: [{ id: `plan-${page}`, name: `Plan ${page}` }],
    meta: { page, per_page: 1, total: 2 },
  }));
});

describe("reseller migration plans", () => {
  it("waits for every plan page and offers the later plans", async () => {
    const user = userEvent.setup();
    let complete!: () => void;
    api.plans.mockResolvedValueOnce({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockImplementationOnce(() => new Promise((resolve) => {
        complete = () => resolve({ data: [{ id: "plan-2", name: "Plan 2" }], meta: { page: 2, per_page: 1, total: 2 } });
      }));
    render(<CpanelMigrationsPage />);

    await waitFor(() => expect(complete).toBeDefined());
    expect(await screen.findByRole("button", { name: "New migration" })).toBeDisabled();
    await act(async () => { complete(); });
    await waitFor(() => expect(screen.getByRole("button", { name: "New migration" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "New migration" }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));
    expect(screen.queryByRole("combobox", { name: "Owner" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Plan" }));

    expect(await screen.findByRole("option", { name: "Plan 2" })).toBeInTheDocument();
    expect(api.plans.mock.calls).toEqual([[1], [2]]);
  });

  // The panel refuses a reseller migration that names no plan.
  it("makes the reseller choose a plan and offers no 'No plan' option", async () => {
    const user = userEvent.setup();
    api.plans.mockResolvedValueOnce({ data: [
      { id: "plan-1", name: "Plan 1", kind: "hosting" },
      { id: "plan-2", name: "Static", kind: "static" },
    ] });
    render(<CpanelMigrationsPage />);

    await waitFor(() => expect(screen.getByRole("button", { name: "New migration" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "New migration" }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));
    const plan = screen.getByRole("combobox", { name: "Plan" });
    expect(plan).toHaveTextContent("Choose a plan");
    await user.click(plan);

    expect(await screen.findByRole("option", { name: "Plan 1" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Static" })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "No plan" })).not.toBeInTheDocument();
  });

  it("retries every plan page after a later page fails", async () => {
    const user = userEvent.setup();
    api.plans.mockResolvedValueOnce({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("Plans unavailable"));
    render(<CpanelMigrationsPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Plans unavailable");
    expect(screen.getByRole("button", { name: "New migration" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "New migration" })).toBeEnabled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New migration" }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));
    await user.click(screen.getByRole("combobox", { name: "Plan" }));

    expect(await screen.findByRole("option", { name: "Plan 2" })).toBeInTheDocument();
    expect(api.plans.mock.calls).toEqual([[1], [2], [1], [2]]);
  });

  it("stops fetching plans after leaving the screen", async () => {
    let complete!: () => void;
    api.plans.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ id: "plan-1", name: "Plan 1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = render(<CpanelMigrationsPage />);
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(api.plans.mock.calls).toEqual([[1]]);
  });
});

describe("reseller migrations in Romanian", () => {
  it("translates the empty screen", async () => {
    await i18n.changeLanguage("ro");
    try {
      render(<CpanelMigrationsPage />);

      expect(await screen.findByRole("heading", { name: "Migrări cPanel" })).toBeInTheDocument();
      expect(await screen.findByText("Nicio migrare cPanel deocamdată")).toBeInTheDocument();
      await waitFor(() => expect(screen.getAllByRole("button", { name: "Migrare nouă" })[0]).toBeEnabled());
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
