import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { api, toast } = vi.hoisted(() => ({
  api: { listPlans: vi.fn(), listResellers: vi.fn(), deletePlan: vi.fn() },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({
  plans: { list: api.listPlans, delete: api.deletePlan },
  resellers: { list: api.listResellers },
}));
vi.mock("sonner", () => ({ toast }));

import { PlansPage } from "./PlansPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  api.deletePlan.mockReset().mockResolvedValue({ data: null });
  toast.success.mockReset();
  toast.error.mockReset();
  api.listResellers.mockReset().mockResolvedValue({ data: [{ id: "reseller-id", username: "res", display_name: "Res Ltd" }] });
  api.listPlans.mockReset().mockResolvedValue({
    data: [
      { id: "p1", name: "Seeded", disk_space_mb: 10 },
      { id: "p2", name: "Gold", disk_space_mb: 20, created_by: "0b5e7a11-owner-id" },
      { id: "p3", name: "Reseller plan", disk_space_mb: 30, created_by: "reseller-id" },
    ],
  });
});

function renderPage() {
  return render(<MemoryRouter><TooltipProvider><PlansPage /></TooltipProvider></MemoryRouter>);
}

describe("PlansPage plan owner", () => {
  it("shows a plan the operator created as a system plan, not as part of an id", async () => {
    renderPage();

    const gold = (await screen.findByText("Gold")).closest("tr")!;
    expect(within(gold).getByText("System")).toBeInTheDocument();
    expect(screen.queryByText("0b5e7a11")).not.toBeInTheDocument();
    expect(within(screen.getByText("Reseller plan").closest("tr")!).getByText("Res Ltd")).toBeInTheDocument();
  });

  it("keeps operator plans under the system plans filter", async () => {
    const user = userEvent.setup();
    renderPage();

    await screen.findByText("Gold");
    await user.click(screen.getAllByRole("combobox")[0]);
    await user.click(await screen.findByRole("option", { name: "System plans" }));

    expect(await screen.findByText("Gold")).toBeInTheDocument();
    expect(screen.getByText("Seeded")).toBeInTheDocument();
    expect(screen.queryByText("Reseller plan")).not.toBeInTheDocument();
  });

  it("ties the creator filter to its label", async () => {
    renderPage();

    await screen.findByText("Gold");
    expect(screen.getByLabelText("Created by")).toHaveAttribute("role", "combobox");
  });

  it("does not call the list empty when the filter hides every plan", async () => {
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10 }] });
    const user = userEvent.setup();
    renderPage();

    await screen.findByText("Seeded");
    await user.click(screen.getByLabelText("Created by"));
    await user.click(await screen.findByRole("option", { name: "Res Ltd" }));

    await waitFor(() => expect(screen.queryByText("Seeded")).not.toBeInTheDocument());
    expect(screen.queryByText("No plans defined")).not.toBeInTheDocument();
  });

  it("reports a failed reseller lookup instead of labelling every plan as a system plan", async () => {
    api.listResellers.mockRejectedValue(new Error("Resellers unavailable"));
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Resellers unavailable");
    expect(screen.queryByText("System")).not.toBeInTheDocument();
  });
});

describe("PlansPage wording", () => {
  it("shows the disk limit in the largest fitting unit", async () => {
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Big", disk_space_mb: 2048 }] });
    renderPage();

    expect(within((await screen.findByText("Big")).closest("tr")!).getByText("2 GB")).toBeInTheDocument();
  });

  it("heads the mailbox limit column Mailboxes and says what failed", async () => {
    renderPage();

    expect(await screen.findByRole("button", { name: /Mailboxes/ })).toBeInTheDocument();
    expect(i18n.t("plans.deleteFailed")).toBe("Could not delete the plan");
  });

  it("is fully translated into Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      const gold = (await screen.findByText("Gold")).closest("tr")!;
      expect(within(gold).getByText("Sistem")).toBeInTheDocument();
      expect(screen.getByLabelText("Creat de")).toHaveTextContent("Toate planurile");
      expect(screen.getByRole("button", { name: /Cutii poștale/ })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Acțiuni" })).toBeInTheDocument();
      // The delete button uses a label shared by every page, so it is looked up, not spelled out.
      await userEvent.setup().click(within(gold).getByRole("button", { name: i18n.t("common.delete") }));
      const dialog = screen.getByRole("alertdialog");
      expect(within(dialog).getByRole("heading", { name: 'Ștergeți "Gold"?' })).toBeInTheDocument();
      expect(dialog).toHaveTextContent("Planul va fi șters definitiv.");
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("PlansPage delete", () => {
  it("keeps the dialog open with a pending button until the plan is deleted", async () => {
    let finish!: () => void;
    api.deletePlan.mockImplementation(() => new Promise((resolve) => { finish = () => resolve({ data: null }); }));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Delete" }))[0]);
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: 'Delete "Seeded"?' })).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(api.deletePlan).toHaveBeenCalledExactlyOnceWith("p1");

    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Plan deleted");
    expect(screen.queryByText("Seeded")).not.toBeInTheDocument();
  });

  it("keeps the dialog open after a refused delete so the reason can be read", async () => {
    api.deletePlan.mockRejectedValueOnce(new Error("Plan is in use"));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Delete" }))[0]);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Plan is in use"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByText("Seeded")).toBeInTheDocument();
  });
});

describe("PlansPage paging", () => {
  it("stays on the page of the plan that was just deleted", async () => {
    api.listPlans.mockResolvedValue({
      data: Array.from({ length: 13 }, (_, i) => ({ id: `p${i}`, name: `plan-${String(i).padStart(2, "0")}`, disk_space_mb: 10 })),
    });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("plan-00");

    await user.click(screen.getByRole("button", { name: "Next page" }));
    await user.click(within(screen.getByText("plan-12").closest("tr")!).getByRole("button", { name: "Delete" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.queryByText("plan-12")).not.toBeInTheDocument());
    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    expect(screen.getByText("plan-11")).toBeInTheDocument();
  });
});
