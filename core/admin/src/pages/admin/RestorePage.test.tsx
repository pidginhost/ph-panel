/**
 * RestorePage: failed loads, the choices the operator has to make, the
 * overwrite confirmation and what the page says after a restore starts.
 */
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";

const { mockSnapshots, mockBrowse, mockSubmit, mockAccountGet } = vi.hoisted(() => ({
  mockSnapshots: vi.fn(),
  mockBrowse: vi.fn(),
  mockSubmit: vi.fn(),
  mockAccountGet: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  restore: {
    listSnapshots: mockSnapshots,
    browse: mockBrowse,
    submit: mockSubmit,
  },
  accounts: {
    get: mockAccountGet,
  },
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { RestorePage } from "./RestorePage";

const snapshotTime = "2026-07-01T10:00:00Z";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  vi.clearAllMocks();
  mockSubmit.mockReset();
  mockSnapshots.mockReset();
  mockBrowse.mockReset();
  mockAccountGet.mockReset();
  mockSnapshots.mockResolvedValue({ data: { snapshots: [{ id: "snap-1", time: snapshotTime }] } });
  mockBrowse.mockResolvedValue({ data: { entries: [{ path: "/home/u/site", is_dir: false, size: 10 }] } });
  mockAccountGet.mockResolvedValue({ data: { id: "t-1", main_domain: "shop.example" } });
});

function renderPage() {
  return render(
    <MemoryRouter initialEntries={["/accounts/t-1/restore"]}>
      <Routes>
        <Route path="/accounts/:id/restore" element={<RestorePage />} />
      </Routes>
    </MemoryRouter>,
  );
}

async function pick(label: string, option: RegExp) {
  await userEvent.click(screen.getByLabelText(label));
  await userEvent.click(await screen.findByRole("option", { name: option }));
}

async function tickSite() {
  await userEvent.click(await screen.findByRole("checkbox", { name: "Select /home/u/site" }));
}

async function openOverwriteDialog() {
  renderPage();
  await tickSite();
  await pick("What are you restoring?", /site files/i);
  await pick("Mode", /overwrite/i);
  await userEvent.click(screen.getByRole("button", { name: /restore \(overwrite\)/i }));
  return screen.findByRole("alertdialog");
}

describe("RestorePage navigation", () => {
  it("links back to the backups list, which also works when the page was opened directly", async () => {
    renderPage();
    expect(await screen.findByRole("link", { name: "Back" })).toHaveAttribute("href", "/backups");
  });
});

describe("RestorePage loading", () => {
  it("shows a failed snapshot load with a retry, not the empty state", async () => {
    mockSnapshots.mockRejectedValueOnce(new Error("list_snapshots_failed: node offline"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load this account's backups: list_snapshots_failed: node offline");
    expect(screen.queryByText("No snapshots available")).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("site")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the empty state after a successful load with no snapshots", async () => {
    mockSnapshots.mockResolvedValue({ data: { snapshots: [] } });
    renderPage();

    expect(await screen.findByText("No snapshots available")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("offers a retry when the snapshot contents cannot be read", async () => {
    mockBrowse.mockRejectedValueOnce(new Error("browse_failed"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the contents of this backup: browse_failed");

    await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("site")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("RestorePage picker", () => {
  it("names the account by its main domain", async () => {
    renderPage();

    expect(await screen.findByText("shop.example")).toBeInTheDocument();
    expect(mockAccountGet).toHaveBeenCalledWith("t-1");
  });

  it("falls back to the short id when the account cannot be read", async () => {
    mockAccountGet.mockRejectedValue(new Error("boom"));
    renderPage();

    await screen.findByText("site");
    expect(screen.getByText("t-1")).toBeInTheDocument();
  });

  it("ties each choice to its label and waits for a restore kind", async () => {
    renderPage();
    await tickSite();

    expect(screen.getByLabelText("Snapshot")).toHaveRole("combobox");
    expect(screen.getByLabelText("Mode")).toHaveRole("combobox");
    expect(screen.getByLabelText("What are you restoring?")).toHaveTextContent("Choose one");
    expect(screen.getByRole("button", { name: /restore to staging/i })).toBeDisabled();

    await pick("What are you restoring?", /site files/i);
    await userEvent.click(screen.getByRole("button", { name: /restore to staging/i }));

    await waitFor(() =>
      expect(mockSubmit).toHaveBeenCalledWith("t-1", {
        snapshot_id: "snap-1",
        paths: ["/home/u/site"],
        restore_kind: "RESTORE_KIND_SITE_FILES",
        mode: "RESTORE_MODE_STAGING",
      }),
    );
  });

  it("shows file names in the tree and names its controls", async () => {
    mockBrowse.mockImplementation((_tenant: string, _snapshot: string, path: string) =>
      Promise.resolve({
        data: {
          entries: path
            ? [{ path: "/home/u/public_html/index.php", is_dir: false, size: 10 }]
            : [{ path: "/home/u/public_html", is_dir: true, size: 0 }],
        },
      }),
    );
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: "Expand public_html" }));

    expect(await screen.findByRole("checkbox", { name: "Select /home/u/public_html/index.php" })).toBeInTheDocument();
    expect(screen.getByText("index.php")).toHaveAttribute("title", "/home/u/public_html/index.php");
    expect(screen.queryByText("/home/u/public_html/index.php")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Collapse public_html" })).toBeInTheDocument();
  });
});

describe("RestorePage after submit", () => {
  it("says where a staging restore is written", async () => {
    mockSubmit.mockResolvedValue({ data: { job_id: "job-1", tenant_suspended: false } });
    renderPage();
    await tickSite();
    await pick("What are you restoring?", /site files/i);
    await userEvent.click(screen.getByRole("button", { name: /restore to staging/i }));

    const result = await screen.findByRole("status");
    expect(result).toHaveTextContent(".restore-staging/snap-1");
    expect(result).toHaveTextContent("job-1");
    expect(within(result).queryByRole("link")).not.toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith("Restore started");
  });

  it("points to Accounts when the restore suspended the account", async () => {
    mockSubmit.mockResolvedValue({ data: { job_id: "job-2", tenant_suspended: true } });
    const dialog = await openOverwriteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /yes, overwrite/i }));

    const result = await screen.findByRole("status");
    expect(result).toHaveTextContent(/shop\.example/);
    expect(result).toHaveTextContent(/was suspended for this restore/i);
    expect(within(result).getByRole("link", { name: "Open Accounts" })).toHaveAttribute("href", "/accounts");
  });

  it("does not ask to reactivate an account that was already suspended", async () => {
    mockSubmit.mockResolvedValue({ data: { job_id: "job-3", tenant_suspended: false } });
    const dialog = await openOverwriteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /yes, overwrite/i }));

    const result = await screen.findByRole("status");
    expect(result).toHaveTextContent(/was already suspended/i);
    expect(within(result).queryByRole("link")).not.toBeInTheDocument();
  });
});

describe("RestorePage overwrite dialog", () => {
  it("names the account, the snapshot and how much is replaced", async () => {
    const dialog = await openOverwriteDialog();

    expect(dialog).toHaveTextContent("Overwrite files on shop.example?");
    expect(dialog).toHaveTextContent("1 ticked item");
    expect(dialog).toHaveTextContent(formatDateTime(snapshotTime));
    expect(dialog).toHaveTextContent(/stays suspended until you activate it again/i);
  });

  it("stays open and locked while the restore is submitted, then closes", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockSubmit.mockReturnValue(new Promise((resolve) => { finish = resolve; }));

    const dialog = await openOverwriteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /yes, overwrite/i }));

    await waitFor(() => expect(mockSubmit).toHaveBeenCalledTimes(1));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /working/i })).toBeDisabled();

    finish({ data: { job_id: "job-1" } });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(toast.success).toHaveBeenCalled();
  });

  it("keeps the dialog open when the restore cannot be submitted", async () => {
    mockSubmit.mockRejectedValue(new Error("tenant not suspended"));

    const dialog = await openOverwriteDialog();
    await userEvent.click(within(dialog).getByRole("button", { name: /yes, overwrite/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("tenant not suspended"));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /yes, overwrite/i })).toBeEnabled();
  });
});

describe("RestorePage shared formats and wording", () => {
  const folderTree = (_tenant: string, _snapshot: string, path: string) =>
    Promise.resolve({
      data: {
        entries: path === "/home/u/empty"
          ? []
          : [
              { path: "/home/u/empty", is_dir: true, size: 0 },
              { path: "/home/u/dump.sql", is_dir: false, size: 1536 },
            ],
      },
    });

  it("shows file sizes in the panel format and none for a folder", async () => {
    mockBrowse.mockImplementation(folderTree);
    renderPage();

    expect(await screen.findByText("1.5 KB")).toBeInTheDocument();
    expect(screen.queryByText(/KiB/)).not.toBeInTheDocument();
    expect(screen.queryByText("\u2014")).not.toBeInTheDocument();
  });

  it("dates the snapshot in the panel format and counts ticked items", async () => {
    renderPage();

    expect(await screen.findByLabelText("Snapshot")).toHaveTextContent(`${formatDateTime(snapshotTime)} - snap-1`);
    expect(screen.getByText("0 selected")).toBeInTheDocument();
    await tickSite();
    expect(screen.getByText("1 selected")).toBeInTheDocument();
  });

  it("announces that the snapshot contents are loading", async () => {
    mockBrowse.mockReturnValue(new Promise(() => {}));
    renderPage();

    // The page loader for the snapshot list shows first.
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Loading snapshot contents..."));
  });

  it("says that a folder is loading and that it is empty", async () => {
    let finish: (v: unknown) => void = () => undefined;
    mockBrowse.mockImplementation((tenant: string, snapshot: string, path: string) =>
      path === "/home/u/empty" ? new Promise((resolve) => { finish = resolve; }) : folderTree(tenant, snapshot, path),
    );
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: "Expand empty" }));
    expect(await screen.findByRole("status")).toHaveTextContent("Loading...");

    finish({ data: { entries: [] } });
    expect(await screen.findByText("Empty folder")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockBrowse.mockImplementation(folderTree);
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      await userEvent.click(await screen.findByRole("button", { name: /empty/ }));
      expect(await screen.findByText("Folder gol")).toBeInTheDocument();
      expect(screen.getByText("0 selectate")).toBeInTheDocument();
      expect(screen.getByLabelText("Ce restaurați?")).toBeInTheDocument();
      expect(screen.getByRole("checkbox", { name: "Selectați /home/u/dump.sql" })).toBeInTheDocument();
      expect(screen.getByLabelText("Snapshot")).toHaveTextContent("1 iul. 2026");
      for (const english of ["Back", "Mode", "Snapshot contents", "Restore to staging", "(empty)"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["shop.example", "dump.sql"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("redates the snapshot when the panel language changes", async () => {
    renderPage();
    expect(await screen.findByLabelText("Snapshot")).toHaveTextContent("Jul 1, 2026");

    try {
      await act(() => i18n.changeLanguage("ro"));
      expect(screen.getByLabelText("Snapshot")).toHaveTextContent("1 iul. 2026");
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("explains an account without snapshots in Romanian", async () => {
    mockSnapshots.mockResolvedValue({ data: { snapshots: [] } });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText("Niciun snapshot disponibil")).toBeInTheDocument();
      expect(screen.queryByText(/restic|tenant/i)).not.toBeInTheDocument();
      expect(rawKeys(["shop.example"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
