import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { api, auth, toast } = vi.hoisted(() => ({
  api: { list: vi.fn(), remove: vi.fn() },
  auth: { user: { role: "owner" } },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({
  resellers: { list: api.list, delete: api.remove },
  users: {},
}));
vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (state: typeof auth) => unknown) => selector(auth),
}));
vi.mock("sonner", () => ({ toast }));

import { ResellersPage } from "./ResellersPage";

beforeEach(() => {
  api.list.mockReset().mockResolvedValue({
    data: [
      { id: "r1", username: "ana", email: "ana@example.test", status: "active" },
      { id: "r2", username: "dan", email: "dan@example.test", status: "suspended" },
    ],
  });
  api.remove.mockReset().mockResolvedValue({ data: null });
  toast.success.mockReset();
  toast.error.mockReset();
});

function renderPage() {
  return render(<MemoryRouter><TooltipProvider><ResellersPage /></TooltipProvider></MemoryRouter>);
}

describe("ResellersPage", () => {
  it("shows the status in words with the shared colours", async () => {
    renderPage();

    expect(await screen.findByText("Active")).toHaveAttribute("data-variant", "default");
    expect(screen.getByText("Suspended")).toHaveAttribute("data-variant", "destructive");
  });

  it("keeps the delete dialog open with a pending button until the reseller is deleted", async () => {
    let finish!: () => void;
    api.remove.mockImplementation(() => new Promise((resolve) => { finish = () => resolve({ data: null }); }));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Delete" }))[0]);
    const dialog = screen.getByRole("alertdialog");
    expect(within(dialog).getByRole("heading", { name: 'Delete "ana"?' })).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    expect(api.remove).toHaveBeenCalledExactlyOnceWith("r1");

    await act(async () => { finish(); });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Reseller deleted");
    expect(screen.queryByText("ana")).not.toBeInTheDocument();
  });

  it("keeps the dialog open after a failed delete so it can be retried", async () => {
    api.remove.mockRejectedValueOnce(new Error("Reseller has accounts"));
    const user = userEvent.setup();
    renderPage();

    await user.click((await screen.findAllByRole("button", { name: "Delete" }))[0]);
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Reseller has accounts"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByText("ana")).toBeInTheDocument();
  });
});

describe("ResellersPage in Romanian", () => {
  it("translates the list and the delete question", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Suspendat")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Reselleri" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Reseller nou" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: /Nume afișat/ })).toBeInTheDocument();

      // The delete button uses a label shared by every page, so it is looked up, not spelled out.
      await user.click(screen.getAllByRole("button", { name: i18n.t("common.delete") })[0]);
      const dialog = screen.getByRole("alertdialog");
      expect(within(dialog).getByRole("heading", { name: 'Ștergeți "ana"?' })).toBeInTheDocument();
      expect(dialog).toHaveTextContent("Resellerul nu se va mai putea autentifica.");
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the empty list", async () => {
    api.list.mockResolvedValue({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByRole("heading", { name: "Niciun reseller încă" })).toBeInTheDocument();
      expect(screen.getByText("Creați un reseller pentru ca altcineva să își administreze propriile conturi de clienți.")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("ResellersPage wording", () => {
  it("writes its labels in sentence case and says what failed", async () => {
    renderPage();

    expect(await screen.findByRole("link", { name: "New reseller" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Display name/ })).toBeInTheDocument();
    expect(i18n.t("resellers.deleteFailed")).toBe("Could not delete the reseller");
  });
});

describe("ResellersPage paging", () => {
  it("stays on the page of the reseller that was just deleted", async () => {
    api.list.mockResolvedValue({
      data: Array.from({ length: 13 }, (_, i) => ({ id: `r${i}`, username: `res-${String(i).padStart(2, "0")}`, status: "active" })),
    });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("res-00");

    await user.click(screen.getByRole("button", { name: "Next page" }));
    await user.click(within(screen.getByText("res-12").closest("tr")!).getByRole("button", { name: "Delete" }));
    await user.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.queryByText("res-12")).not.toBeInTheDocument());
    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    expect(screen.getByText("res-11")).toBeInTheDocument();
  });
});
