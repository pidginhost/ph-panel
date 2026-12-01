/**
 * BackupsPage restore flow. A full restore runs in the background on the
 * server, so the page must report that it started rather than that the
 * tenant was restored.
 */
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const { mockList, mockEvents, mockRestore, mockForget, mockAccounts, mockNodes } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockEvents: vi.fn(),
  mockRestore: vi.fn(),
  mockForget: vi.fn(),
  mockAccounts: vi.fn(),
  mockNodes: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  backups: {
    list: mockList,
    events: mockEvents,
    restore: mockRestore,
    runNow: vi.fn(),
    forget: mockForget,
  },
  accounts: { listAll: mockAccounts },
  nodes: { list: mockNodes },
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
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { BackupsPage } from "./BackupsPage";

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockResolvedValue({
    data: [
      {
        id: "b-1",
        tenant_id: "t-1111111",
        node_id: "n-1111111",
        restic_snapshot_id: "snap-b-1",
        bytes: 2048,
        sha256: "",
        retention_class: "daily",
        status: "success",
        taken_at: "2026-07-01T10:00:00Z",
      },
    ],
  });
  mockEvents.mockResolvedValue({ data: { events: [], total: 0, limit: 500 } });
  mockAccounts.mockResolvedValue({ data: [{ id: "t-1111111", main_domain: "shop.example" }] });
  mockNodes.mockResolvedValue({ data: [{ id: "n-1111111", name: "node-a" }] });
});

const backupRow = {
  id: "b-1",
  tenant_id: "t-1111111",
  node_id: "n-1111111",
  restic_snapshot_id: "snap-b-1",
  bytes: 2048,
  sha256: "",
  retention_class: "daily",
  status: "success",
  taken_at: "2026-07-01T10:00:00Z",
};

function renderPage() {
  return render(
    <MemoryRouter>
      <TooltipProvider>
        <BackupsPage />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

describe("BackupsPage restore", () => {
  it("reports that the restore started in the background", async () => {
    mockRestore.mockResolvedValue({
      data: {
        restore: {
          id: "r-1",
          tenant_id: "t-1111111",
          backup_id: "b-1",
          snapshot_id: "snap-b-1",
          status: "running",
          phase: "queued",
          left_suspended: false,
          started_at: "2026-07-02T10:00:00Z",
          updated_at: "2026-07-02T10:00:00Z",
        },
      },
    });

    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /^restore$/i }));
    const dialog = await screen.findByRole("alertdialog");
    await userEvent.click(within(dialog).getByRole("button", { name: /^restore account$/i }));

    await waitFor(() =>
      expect(mockRestore).toHaveBeenCalledWith("b-1", { auto_suspend: true, auto_resume: false }),
    );
    expect(toast.success).toHaveBeenCalledWith(expect.stringMatching(/restore started/i));
    expect(toast.success).not.toHaveBeenCalledWith(expect.stringMatching(/restored/i));
  });
});


it.each(["suspending", "resuming"])("shows a persisted restore failure during %s without agent events", async (phase) => {
  mockList.mockResolvedValue({ data: [{
    id: "b-1", tenant_id: "t-1111111", node_id: "n-1111111",
    restic_snapshot_id: "snap-b-1", bytes: 2048, status: "success", retention_class: "daily",
    taken_at: "2026-07-01T10:00:00Z",
    last_restore: {
      id: "r-1", status: "failed", phase, error: "agent status push failed",
      left_suspended: true, started_at: "2026-07-02T10:00:00Z",
      updated_at: "2026-07-02T10:05:00Z",
    },
  }] });
  renderPage();
  expect(await screen.findByText("agent status push failed")).toBeInTheDocument();
  expect(screen.getByText(phase === "suspending" ? "Suspending account" : "Resuming account")).toBeInTheDocument();
  expect(screen.getByText("Failed")).toBeInTheDocument();
});

describe("BackupsPage loading", () => {
  it("shows the error with a retry instead of the empty state when the list fails", async () => {
    mockList.mockRejectedValueOnce(new Error("backups_not_configured"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load backups/i);
    expect(alert).toHaveTextContent("backups_not_configured");
    expect(screen.queryByText(/no backups yet/i)).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));
    expect(await screen.findByText("Daily")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("still lists backups when the activity events cannot be loaded", async () => {
    mockEvents.mockRejectedValue(new Error("events_not_configured"));
    renderPage();
    expect(await screen.findByText("Daily")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("BackupsPage naming", () => {
  it("shows the account domain and node name and names them in the restore dialog", async () => {
    renderPage();
    expect(await screen.findByText("shop.example")).toBeInTheDocument();
    expect(screen.getByText("node-a")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: /^restore$/i }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("shop.example");
    expect(dialog).toHaveTextContent(formatDateTime(backupRow.taken_at));
  });

  it("names the account in the delete dialog", async () => {
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /^delete backup$/i }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("shop.example");
    expect(within(dialog).getByRole("button", { name: /^delete backup$/i })).toBeInTheDocument();
  });

  it("falls back to the short ids when the names cannot be loaded", async () => {
    mockAccounts.mockRejectedValue(new Error("boom"));
    mockNodes.mockRejectedValue(new Error("boom"));
    renderPage();
    expect(await screen.findByText("t-111111")).toBeInTheDocument();
    expect(screen.getByText("n-111111")).toBeInTheDocument();
  });

  it("loads the names again on retry after a failed first load", async () => {
    mockList.mockRejectedValueOnce(new Error("network down"));
    mockAccounts.mockRejectedValueOnce(new Error("network down"));
    mockNodes.mockRejectedValueOnce(new Error("network down"));
    renderPage();

    const alert = await screen.findByRole("alert");
    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));

    expect(await screen.findByText("shop.example")).toBeInTheDocument();
    expect(screen.getByText("node-a")).toBeInTheDocument();
  });

  it("filters the table by account", async () => {
    mockList.mockResolvedValue({
      data: [backupRow, { ...backupRow, id: "b-2", tenant_id: "t-2222222", retention_class: "weekly" }],
    });
    mockAccounts.mockResolvedValue({
      data: [
        { id: "t-1111111", main_domain: "shop.example" },
        { id: "t-2222222", main_domain: "blog.example" },
      ],
    });
    renderPage();
    await screen.findByText("blog.example");
    await userEvent.type(screen.getByPlaceholderText(/search by account/i), "blog");
    await waitFor(() => expect(screen.queryByText("shop.example")).not.toBeInTheDocument());
    expect(screen.getByText("blog.example")).toBeInTheDocument();
  });
});

describe("BackupsPage granular restore", () => {
  it("links each backup to the page that restores selected items of its account", async () => {
    renderPage();
    const link = await screen.findByRole("link", { name: "Restore selected files, databases or mail" });
    expect(link).toHaveAttribute("href", "/tenants/t-1111111/restore");
  });
});

describe("BackupsPage failed backups", () => {
  beforeEach(() => {
    mockList.mockResolvedValue({
      data: [{ ...backupRow, status: "failed", error: "bucket quota exceeded" }],
    });
  });

  it("shows the stored error of a failed backup", async () => {
    renderPage();
    expect(await screen.findByText("bucket quota exceeded")).toBeInTheDocument();
  });

  it("explains why a failed backup cannot be restored", async () => {
    renderPage();
    const restore = await screen.findByRole("button", { name: /^restore$/i });
    expect(restore).toHaveAttribute("aria-disabled", "true");

    await userEvent.hover(restore);
    expect((await screen.findAllByText(/only successful backups can be restored/i)).length).toBeGreaterThan(0);

    await userEvent.click(restore);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });
});

describe("BackupsPage wording", () => {
  it("describes the activity step once and dates it", async () => {
    const receivedAt = "2026-07-01T10:05:00Z";
    mockEvents.mockResolvedValue({
      data: {
        events: [
          {
            id: "e-1",
            event_type: "restore_progress",
            severity: "info",
            resource_id: "b-1",
            message: "",
            received_at: receivedAt,
            metadata: { operation: "restore", step: "restic_restore", status: "started" },
          },
        ],
      },
    });
    renderPage();

    expect(await screen.findByText("Downloading snapshot")).toBeInTheDocument();
    expect(screen.queryByText(/restore restore/i)).not.toBeInTheDocument();
    expect(screen.getByText(formatDateTime(receivedAt))).toBeInTheDocument();
    expect(screen.getByText("Started")).toBeInTheDocument();
  });

  it("keeps an error event red whatever step status it carries", async () => {
    mockEvents.mockResolvedValue({
      data: {
        events: [
          {
            id: "e-1",
            event_type: "restore_progress",
            severity: "error",
            resource_id: "b-1",
            message: "",
            received_at: "2026-07-01T10:05:00Z",
            metadata: { operation: "restore", step: "restic_restore", status: "started" },
          },
        ],
      },
    });
    renderPage();

    expect(await screen.findByText("Started")).toHaveAttribute("data-variant", "destructive");
  });

  it("offers a backup run in plain words", async () => {
    renderPage();
    await userEvent.click(await screen.findByRole("button", { name: /back up all accounts now/i }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).not.toHaveTextContent(/tick/i);
    expect(within(dialog).getByRole("button", { name: /^start backup$/i })).toBeInTheDocument();
  });
});

describe("BackupsPage confirm dialog", () => {
  it("stays open and locked while the delete is in flight, then closes", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockForget.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /^delete backup$/i }));
    const dialog = await screen.findByRole("alertdialog");
    await userEvent.click(within(dialog).getByRole("button", { name: /^delete backup$/i }));

    await waitFor(() => expect(mockForget).toHaveBeenCalledWith("b-1"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /working/i })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: /cancel/i })).toBeDisabled();

    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalledWith(expect.stringMatching(/backup deleted/i));
  });

  it("keeps the dialog open when the action fails", async () => {
    mockRestore.mockRejectedValue(new Error("account is not suspended"));
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /^restore$/i }));
    const dialog = await screen.findByRole("alertdialog");
    await userEvent.click(within(dialog).getByRole("button", { name: /^restore account$/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("account is not suspended"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /^restore account$/i })).toBeEnabled();
  });
});

describe("BackupsPage shared formats", () => {
  it("shows status, retention, size and date in words and panel formats", async () => {
    renderPage();

    const row = (await screen.findByText("shop.example")).closest("tr") as HTMLElement;
    expect(within(row).getByText("Completed")).toBeInTheDocument();
    expect(within(row).queryByText("success")).not.toBeInTheDocument();
    expect(within(row).getByText("Daily")).toBeInTheDocument();
    expect(within(row).getByText("2 KB")).toBeInTheDocument();
    expect(within(row).getByText(formatDateTime(backupRow.taken_at))).toBeInTheDocument();
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockEvents.mockResolvedValue({
      data: {
        events: [{
          id: "e-1", event_type: "backup_progress", severity: "info", resource_id: "b-1", message: "",
          received_at: "2026-07-01T10:05:00Z", metadata: {},
        }],
      },
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      const row = (await screen.findByText("shop.example")).closest("tr") as HTMLElement;
      expect(within(row).getByText("Finalizat")).toBeInTheDocument();
      expect(within(row).getByText("Zilnic")).toBeInTheDocument();
      expect(within(row).getByText(formatDateTime(backupRow.taken_at))).toHaveTextContent("1 iul. 2026");
      expect(within(row).getByText("Informare")).toBeInTheDocument();
      for (const english of ["Taken at", "Node", "Retention", "Activity", "Size", "Restore"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["shop.example"])).toEqual([]);

      await userEvent.click(screen.getByRole("button", { name: "Restaurați" }));
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).not.toHaveTextContent(/Suspend before restore|Resume after restore|Cancel/);
      expect(dialog).toHaveTextContent("Restaurați shop.example din backup-ul făcut la");
      expect(within(dialog).getByRole("button", { name: "Restaurați contul" })).toBeInTheDocument();
      expect(rawKeys(["shop.example"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("BackupsPage long lists", () => {
  const many = Array.from({ length: 25 }, (_, i) => ({ ...backupRow, id: `b-${i}` }));

  it("stays on the page being read when the poll brings new data", async () => {
    const timers = vi.spyOn(window, "setInterval");
    mockList.mockResolvedValue({ data: many });
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: "Next page" }));
    expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();

    const poll = timers.mock.calls.find((call) => call[1] === 15000)?.[0] as () => void;
    mockList.mockResolvedValue({ data: many.map((row) => ({ ...row })) });
    await act(async () => {
      poll();
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    expect(mockList).toHaveBeenCalledTimes(2);
    expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();
    timers.mockRestore();
  });

  it("says when older backups are left out", async () => {
    mockList.mockResolvedValue({ data: Array.from({ length: 200 }, (_, i) => ({ ...backupRow, id: `b-${i}` })) });
    renderPage();

    expect(await screen.findByText("Only the latest 200 backups are listed.")).toBeInTheDocument();
  });

  it("says nothing about older backups when the list is complete", async () => {
    mockList.mockResolvedValue({ data: many });
    renderPage();

    await screen.findAllByText("shop.example");
    expect(screen.queryByText(/Only the latest/)).not.toBeInTheDocument();
  });

  it("reports a failed load in Romanian", async () => {
    mockList.mockRejectedValue(new Error(""));
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByRole("alert")).toHaveTextContent("Backup-urile nu au putut fi încărcate");
      expect(screen.getByRole("button", { name: "Reîncercați" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
