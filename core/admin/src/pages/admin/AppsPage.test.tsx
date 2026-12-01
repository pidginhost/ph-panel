/**
 * AppsPage component tests.
 *
 * Mocks `apps` from the admin API client so these tests focus on the
 * component's render/interaction behaviour, not on the HTTP layer.
 * The vi.hoisted pattern is required because vi.mock is hoisted to
 * the top of the file at transform time — plain const declarations
 * would not be initialised yet.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const { mockList, mockDelete, mockPush } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockDelete: vi.fn(),
  mockPush: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  apps: {
    list: mockList,
    delete: mockDelete,
    push: mockPush,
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
import { AppsPage } from "./AppsPage";

function renderPage() {
  return render(
    <MemoryRouter>
      <TooltipProvider>
        <AppsPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  mockList.mockReset();
  mockDelete.mockReset();
  mockPush.mockReset();
});

const sampleApp = {
  id: "app-1",
  slug: "my-app",
  name: "My App",
  version: "1.0.0",
  enabled: true,
  manifest: { slug: "my-app", name: "My App", version: "1.0.0" },
};

describe("AppsPage", () => {
  it("is titled like its menu entry", async () => {
    mockList.mockResolvedValueOnce({ data: [] });

    renderPage();

    expect(await screen.findByRole("heading", { name: "Apps" })).toBeInTheDocument();
    expect(screen.queryByText("Applications")).not.toBeInTheDocument();
  });

  it("renders the empty state when no apps exist", async () => {
    mockList.mockResolvedValueOnce({ data: [] });

    renderPage();

    expect(await screen.findByText(/No apps in catalog/i)).toBeInTheDocument();
    expect(mockList).toHaveBeenCalledTimes(1);
  });

  it("lists apps in the data table", async () => {
    mockList.mockResolvedValueOnce({
      data: [
        sampleApp,
        {
          id: "app-2",
          slug: "other-app",
          name: "Other App",
          version: "2.0.0",
          enabled: false,
          manifest: { slug: "other-app", name: "Other App", version: "2.0.0" },
        },
      ],
    });

    renderPage();

    expect(await screen.findByText("My App")).toBeInTheDocument();
    expect(screen.getByText("Other App")).toBeInTheDocument();
    expect(screen.getByText("my-app")).toBeInTheDocument();
    expect(screen.getByText("1.0.0")).toBeInTheDocument();
  });

  it("opens confirm dialog and calls apps.delete(id) on confirm", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockDelete.mockResolvedValueOnce({});

    const user = userEvent.setup();
    renderPage();

    const nameCell = await screen.findByText("My App");
    const row = nameCell.closest("tr");
    expect(row).not.toBeNull();

    const deleteBtn = within(row!).getByRole("button", { name: /delete/i });
    await user.click(deleteBtn);

    // AlertDialog should appear
    const confirmBtn = await screen.findByRole("button", { name: /^delete$/i });
    await user.click(confirmBtn);

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("app-1"));
  });

  it("shows push result after clicking Push catalog", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockPush.mockResolvedValueOnce({
      data: { success: true, pushed: 3, errors: [] },
    });

    const user = userEvent.setup();
    renderPage();

    await screen.findByText("My App");

    const pushBtn = screen.getByRole("button", { name: /push catalog/i });
    await user.click(pushBtn);

    await waitFor(() => expect(mockPush).toHaveBeenCalledTimes(1));
    // The result banner should appear showing how many nodes were reached
    expect(await screen.findByText(/3/)).toBeInTheDocument();
  });

  it("shows a failed load with a retry instead of spinning", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    mockList.mockResolvedValueOnce({ data: [sampleApp] });

    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load the app catalog/i);
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/No apps in catalog/i)).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: /retry/i }));
    expect(await screen.findByText("My App")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the delete dialog open and locked until the delete ends", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Delete My App?");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("app-1"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();

    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("App deleted");
    expect(screen.queryByText("My App")).not.toBeInTheDocument();
  });

  it("keeps the delete dialog open when the delete fails", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockDelete.mockRejectedValue(new Error("app_in_use"));
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("app_in_use"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByText("My App")).toBeInTheDocument();
  });

  it("counts the nodes of the last push in one sentence", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockPush.mockResolvedValueOnce({ data: { success: true, pushed: 1, errors: [] } });
    const user = userEvent.setup();
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Push catalog" }));

    expect(await screen.findByText("Last push: 1 node reached")).toBeInTheDocument();
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp, { ...sampleApp, id: "app-2", name: "Other", enabled: false }] });
    mockPush.mockResolvedValueOnce({ data: { success: true, pushed: 3, errors: [] } });
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      await user.click(await screen.findByRole("button", { name: "Trimiteți catalogul" }));
      expect(await screen.findByText("Ultima trimitere a ajuns la 3 noduri")).toBeInTheDocument();
      expect(screen.getByText("Da")).toBeInTheDocument();
      expect(screen.getByText("Nu")).toBeInTheDocument();
      for (const english of ["Name", "Version", "Enabled", "New app", "Yes", "No"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["1.0.0"])).toEqual([]);

      await user.click(screen.getAllByRole("button", { name: i18n.t("common.delete") })[0]);
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).toHaveTextContent("Ștergeți My App?");
      expect(dialog).toHaveTextContent("Aplicația este ștearsă din catalog.");
      expect(rawKeys(["1.0.0"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows an empty catalog in Romanian", async () => {
    mockList.mockResolvedValueOnce({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Nicio aplicație în catalog")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Aplicații" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("AppsPage closing delete dialog", () => {
  it("keeps the name in the title while the dialog closes", async () => {
    const restore = fakeExitAnimation();
    try {
      mockList.mockResolvedValueOnce({ data: [sampleApp] });
      renderPage();

      await userEvent.click(await screen.findByRole("button", { name: "Delete" }));
      const dialog = await screen.findByRole("alertdialog");
      await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

      await waitFor(() => expect(dialog).toHaveAttribute("data-state", "closed"));
      expect(dialog).toHaveTextContent("Delete My App?");
    } finally {
      restore();
    }
  });
});
