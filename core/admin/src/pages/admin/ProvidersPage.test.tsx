/**
 * ProvidersPage: a failed first load, and the add dialog's type field.
 */
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const { mockList, mockCreate, mockDelete } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockCreate: vi.fn(),
  mockDelete: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  providers: {
    list: mockList,
    create: mockCreate,
    delete: mockDelete,
  },
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { fakeExitAnimation } from "@phpanel/core-shared/test/exit-animation";
import { ProvidersPage } from "./ProvidersPage";

const provider = { id: "p-1", type: "pidginhost", name: "main", enabled: true, capabilities: {} };

function renderPage() {
  return render(
    <MemoryRouter>
      <TooltipProvider>
        <ProvidersPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockReset();
  mockCreate.mockReset();
  mockDelete.mockReset();
  mockList.mockResolvedValue({ data: [provider] });
});

describe("ProvidersPage loading", () => {
  it("shows a failed load with a retry instead of spinning", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load cloud providers/i);
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/no providers configured/i)).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));
    expect(await screen.findByText("main")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("ProvidersPage add dialog", () => {
  it("offers the provider type through the shared select", async () => {
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /add provider/i }));
    const type = await screen.findByRole("combobox", { name: /type/i });
    expect(type.tagName).toBe("BUTTON");
    expect(type).toHaveTextContent("PidginHost");
  });
});

describe("ProvidersPage add dialog errors", () => {
  it("announces a refused provider and keeps the form open", async () => {
    mockCreate.mockRejectedValue(new Error("401 token rejected"));
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /add provider/i }));
    const dialog = await screen.findByRole("dialog");

    await userEvent.type(within(dialog).getByLabelText("Display name"), "second");
    await userEvent.type(within(dialog).getByLabelText("API token"), "tok");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add provider" }));

    expect(await within(dialog).findByRole("alert")).toHaveTextContent("401 token rejected");
    expect(within(dialog).getByLabelText("Display name")).toHaveValue("second");
  });

  it("does not show the old refusal when the dialog is opened again", async () => {
    mockCreate.mockRejectedValue(new Error("401 token rejected"));
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /add provider/i }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Display name"), "second");
    await userEvent.type(within(dialog).getByLabelText("API token"), "tok");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add provider" }));
    await within(dialog).findByRole("alert");

    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await userEvent.click(screen.getByRole("button", { name: /add provider/i }));

    expect(within(await screen.findByRole("dialog")).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("locks Cancel while the provider is being added", async () => {
    mockCreate.mockReturnValue(new Promise(() => {}));
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /add provider/i }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Display name"), "second");
    await userEvent.type(within(dialog).getByLabelText("API token"), "tok");
    await userEvent.click(within(dialog).getByRole("button", { name: "Add provider" }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalled());
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    // Escape must not close it either while the request runs.
    await userEvent.keyboard("{Escape}");
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });
});

describe("ProvidersPage table", () => {
  it("shows the status and capabilities in words", async () => {
    mockList.mockResolvedValue({
      data: [
        { ...provider, capabilities: { set_rdns: true, list_sizes: true } },
        { ...provider, id: "p-2", name: "spare", enabled: false },
      ],
    });
    renderPage();

    const row = (await screen.findByText("main")).closest("tr") as HTMLElement;
    expect(within(row).getByText("Enabled")).toBeInTheDocument();
    expect(within(row).getByText("Reverse DNS")).toBeInTheDocument();
    expect(within(row).getByText("Plans")).toBeInTheDocument();
    expect(within(row).queryByText("sizes")).not.toBeInTheDocument();
    expect(within(screen.getByText("spare").closest("tr") as HTMLElement).getByText("Disabled")).toBeInTheDocument();
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockList.mockResolvedValue({ data: [{ ...provider, capabilities: { list_images: true, list_regions: true } }] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByRole("heading", { name: "Furnizori cloud" })).toBeInTheDocument();
      expect(await screen.findByText("Imagini")).toBeInTheDocument();
      for (const english of ["Name", "Type", "Capabilities", "enabled", "Add provider"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys()).toEqual([]);

      await userEvent.click(screen.getByRole("button", { name: "Adăugați un furnizor" }));
      const dialog = await screen.findByRole("dialog");
      expect(dialog).toHaveTextContent("Furnizor de VPS din UE");
      expect(within(dialog).getByLabelText("Token API")).toBeInTheDocument();
      expect(dialog).not.toHaveTextContent(/Display name|Base URL|API docs|EU-based/);
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows the empty state in Romanian", async () => {
    mockList.mockResolvedValue({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Niciun furnizor configurat")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("ProvidersPage delete dialog", () => {
  async function openDeleteDialog() {
    await userEvent.click(await screen.findByRole("button", { name: "Delete" }));
    return screen.findByRole("alertdialog");
  }

  it("stays open and locked until the delete ends, then closes", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    const dialog = await openDeleteDialog();
    expect(dialog).toHaveTextContent("Remove provider main?");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("p-1"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();

    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Provider removed");
    // The row leaves the list without a second load.
    expect(screen.queryByText("main")).not.toBeInTheDocument();
    expect(mockList).toHaveBeenCalledTimes(1);
  });

  it("stays open when the delete fails", async () => {
    mockDelete.mockRejectedValue(new Error("provider_has_nodes"));
    renderPage();

    const dialog = await openDeleteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("provider_has_nodes"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByText("main")).toBeInTheDocument();
  });
});

describe("ProvidersPage closing delete dialog", () => {
  it("keeps the name in the title while the dialog closes", async () => {
    const restore = fakeExitAnimation();
    try {
      renderPage();

      await userEvent.click(await screen.findByRole("button", { name: "Delete" }));
      const dialog = await screen.findByRole("alertdialog");
      await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

      await waitFor(() => expect(dialog).toHaveAttribute("data-state", "closed"));
      expect(dialog).toHaveTextContent("Remove provider main?");
    } finally {
      restore();
    }
  });
});
