/**
 * RuntimesPage: a failed first load, and the migrate dialog while its
 * request is in flight.
 */
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const { mockList, mockMigrate, mockDelete, mockPush } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockMigrate: vi.fn(),
  mockDelete: vi.fn(),
  mockPush: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  runtimes: {
    list: mockList,
    migrate: mockMigrate,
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

import { toast } from "sonner";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { fakeExitAnimation } from "@phpanel/core-shared/test/exit-animation";
import { apiPost } from "@phpanel/core-shared/lib/api/client";
import { RuntimesPage } from "./RuntimesPage";

const runtimeRows = [
  { id: "rt-83", name: "php", version: "8.3", binary: "/usr/sbin/php-fpm8.3", scope: [] },
  { id: "rt-84", name: "php", version: "8.4", binary: "/usr/sbin/php-fpm8.4", scope: [] },
];

function renderPage() {
  return render(
    <MemoryRouter>
      <TooltipProvider>
        <RuntimesPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

async function openMigrateDialog() {
  const row = (await screen.findByText("8.3")).closest("tr")!;
  await userEvent.click(within(row).getByRole("button", { name: /migrate accounts/i }));
  return screen.findByRole("alertdialog");
}

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockReset();
  mockMigrate.mockReset();
  mockDelete.mockReset();
  mockPush.mockReset();
  mockList.mockResolvedValue({ data: runtimeRows });
});

describe("RuntimesPage loading", () => {
  it("shows a failed load with a retry instead of spinning", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load runtimes/i);
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/no runtimes yet/i)).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));
    expect(await screen.findByText("8.3")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("RuntimesPage migrate dialog", () => {
  it("stays open and locked while the migration runs, then closes", async () => {
    let finish: (v: unknown) => void = () => undefined;
    // The dry run answers first; the migration itself stays in flight.
    mockMigrate
      .mockResolvedValueOnce({ data: { matched: 2, blocked: [] } })
      .mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    const dialog = await openMigrateDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /^migrate$/i }));

    await waitFor(() =>
      expect(mockMigrate).toHaveBeenCalledWith("rt-83", { target_name: "php", target_version: "8.4", mode: "all" }),
    );
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /loading/i })).toBeDisabled();

    finish({ data: { migrated: 2 } });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Moved 2 accounts");
  });

  it("keeps the dialog and the chosen target when the migration fails", async () => {
    mockMigrate.mockRejectedValue(new Error("migration failed"));
    renderPage();

    const dialog = await openMigrateDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /^migrate$/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("migration failed"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /^migrate$/i })).toBeEnabled();
  });

  it("lists the accounts that cannot move and changes nothing", async () => {
    mockMigrate.mockResolvedValue({
      data: {
        matched: 2,
        blocked: [
          { id: "a-1", username: "bob", main_domain: "bob.example", status: "active", node_name: "n1", block_reason: "target_runtime_not_installed_on_node" },
        ],
      },
    });
    renderPage();

    const dialog = await openMigrateDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /^migrate$/i }));

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("1 account cannot move to php 8.4");
    expect(alert).toHaveTextContent("bob");
    expect(alert).toHaveTextContent("n1");
    expect(alert).toHaveTextContent(/not installed on this node/i);
    expect(mockMigrate).toHaveBeenCalledTimes(1);
    expect(mockMigrate).toHaveBeenCalledWith("rt-83", {
      target_name: "php",
      target_version: "8.4",
      mode: "all",
      dry_run: true,
    });
    expect(toast.success).not.toHaveBeenCalled();
    expect(within(dialog).getByRole("button", { name: /^migrate$/i })).toBeEnabled();
  });

  it("shows accounts that became blocked after the preview", async () => {
    mockMigrate.mockResolvedValueOnce({ data: { blocked: [] } })
      .mockImplementationOnce(() => apiPost("/api/admin/runtimes/rt-83/migrate", {}));
    const blocked = [{ id: "a-1", username: "bob", block_reason: "target_runtime_not_installed_on_node" }];
    const fetch = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response(
      JSON.stringify({ error: "runtime_migration_blocked", data: { blocked } }), { status: 409 },
    ));
    try {
      renderPage();
      const dialog = await openMigrateDialog();
      await userEvent.click(within(dialog).getByRole("button", { name: /^migrate$/i }));
      const alert = await within(dialog).findByRole("alert");
      expect(alert).toHaveTextContent("bob");
      expect(alert).toHaveTextContent(/not installed on this node/i);
      expect(toast.success).not.toHaveBeenCalled();
    } finally {
      fetch.mockRestore();
    }
  });

  it("offers the newest version of the same runtime as the target", async () => {
    mockList.mockResolvedValue({
      data: [
        { id: "rt-node", name: "node", version: "20", binary: "", scope: [] },
        { id: "rt-82", name: "php", version: "8.2", binary: "", scope: [] },
        ...runtimeRows,
      ],
    });
    renderPage();

    const row = (await screen.findByText("8.2")).closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: /migrate accounts/i }));
    const dialog = await screen.findByRole("alertdialog");

    expect(within(dialog).getByLabelText("Target runtime")).toHaveTextContent("php");
    expect(within(dialog).getByLabelText("Target version")).toHaveTextContent("8.4");
  });

  it("leaves the version empty when only another runtime is left", async () => {
    mockList.mockResolvedValue({
      data: [
        { id: "rt-node", name: "node", version: "20", binary: "", scope: [] },
        { id: "rt-84", name: "php", version: "8.4", binary: "", scope: [] },
      ],
    });
    renderPage();

    const row = (await screen.findByText("8.4")).closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: /migrate accounts/i }));
    const dialog = await screen.findByRole("alertdialog");

    expect(within(dialog).getByLabelText("Target runtime")).toHaveTextContent("node");
    expect(within(dialog).getByLabelText("Target version")).toHaveTextContent("Choose a version");
    expect(within(dialog).getByRole("button", { name: /^migrate$/i })).toBeDisabled();
  });
});

describe("RuntimesPage delete dialog", () => {
  async function openDeleteDialog() {
    const row = (await screen.findByText("8.3")).closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: "Delete" }));
    return screen.findByRole("alertdialog");
  }

  it("stays open and locked until the delete ends, then closes", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    const dialog = await openDeleteDialog();
    expect(dialog).toHaveTextContent("Delete php 8.3?");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("rt-83"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();

    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith("Runtime deleted");
    expect(screen.queryByText("8.3")).not.toBeInTheDocument();
  });

  it("says what to do when the runtime is still in use, and stays open", async () => {
    mockDelete.mockRejectedValue(Object.assign(new Error("Runtime in use"), { code: "runtime_in_use", status: 409 }));
    renderPage();

    const dialog = await openDeleteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith(
        "This runtime is still used by accounts or domains. Move them to another runtime first.",
      ),
    );
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Delete" })).toBeEnabled();
  });

  it("shows any other delete error as sent", async () => {
    mockDelete.mockRejectedValue(Object.assign(new Error("Label in use"), { code: "node_label_runtime_in_use", status: 409 }));
    renderPage();

    const dialog = await openDeleteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Label in use"));
  });
});

describe("RuntimesPage wording", () => {
  it("counts the nodes of the last push in one sentence", async () => {
    mockPush.mockResolvedValue({ data: { success: true, succeeded: 1, errors: [] } });
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: "Push catalog" }));

    expect(await screen.findByText("Last push: 1 node succeeded")).toBeInTheDocument();
  });

  it("shows a block reason this build does not know as sent, not as a key", async () => {
    mockMigrate.mockResolvedValue({
      data: { matched: 1, blocked: [{ id: "a-1", username: "bob", node_name: "n1", block_reason: "quota exceeded" }] },
    });
    renderPage();

    const dialog = await openMigrateDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /^migrate$/i }));

    expect(await within(dialog).findByRole("alert")).toHaveTextContent("bob (n1): quota exceeded");
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockList.mockResolvedValue({
      data: [...runtimeRows, { id: "", name: "static", version: "1", built_in: true, scope: ["web"] }],
    });
    mockPush.mockResolvedValue({ data: { success: true, succeeded: 3, errors: [] } });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      await userEvent.click(await screen.findByRole("button", { name: "Trimiteți catalogul" }));
      expect(await screen.findByText("Ultima trimitere: 3 noduri reușite")).toBeInTheDocument();
      expect(screen.getAllByText("Toate nodurile").length).toBe(2);
      for (const english of ["Name", "Version", "Binary", "Scope", "Built-in", "fleet-wide", "New runtime"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["8.3", "8.4"])).toEqual([]);

      const row = screen.getByText("8.3").closest("tr")!;
      await userEvent.click(within(row).getByRole("button", { name: "Mutați conturile" }));
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).toHaveTextContent("Mutați conturile de pe php 8.3");
      expect(within(dialog).getByRole("button", { name: "Mutați" })).toBeInTheDocument();
      expect(rawKeys(["8.3", "8.4"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows an empty catalog in Romanian", async () => {
    mockList.mockResolvedValue({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Niciun runtime încă")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("RuntimesPage closing delete dialog", () => {
  it("keeps the name in the title while the dialog closes", async () => {
    const restore = fakeExitAnimation();
    try {
      renderPage();

      const row = (await screen.findByText("8.3")).closest("tr")!;
      await userEvent.click(within(row).getByRole("button", { name: "Delete" }));
      const dialog = await screen.findByRole("alertdialog");
      await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

      await waitFor(() => expect(dialog).toHaveAttribute("data-state", "closed"));
      expect(dialog).toHaveTextContent("Delete php 8.3?");
    } finally {
      restore();
    }
  });
});
