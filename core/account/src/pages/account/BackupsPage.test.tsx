/**
 * BackupsPage component tests.
 *
 * Mocks `backups` from the API client so these tests focus on the
 * component's render → interaction behaviour. The request pipeline and
 * the streaming download endpoint are covered by the Go HTTP
 * integration tests on the other side.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const { mockList, mockRestore, mockDownload } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockRestore: vi.fn(),
  mockDownload: vi.fn(),
}));
vi.mock("../../lib/api/account", () => ({
  backups: {
    list: mockList,
    restore: mockRestore,
    download: mockDownload,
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
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { BackupsPage } from "./BackupsPage";

function successBackup(id = "b-1") {
  return {
    id,
    taken_at: "2026-07-01T10:00:00Z",
    retention_class: "daily",
    status: "success",
    bytes: 2048,
    restic_snapshot_id: `snap-${id}`,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  // jsdom implements neither; the download flow calls both.
  URL.createObjectURL = vi.fn(() => "blob:mock-url");
  URL.revokeObjectURL = vi.fn();
});

describe("BackupsPage loading", () => {
  it("shows a failed load as an error with a retry, not as a plan without backups", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    mockList.mockResolvedValueOnce({ data: { enabled: true, backups: [successBackup()] } });

    render(<BackupsPage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/plan/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/no restorable backups/i)).not.toBeInTheDocument();

    await userEvent.click(within(alert).getByRole("button", { name: /retry/i }));

    expect(await screen.findByRole("row", { name: /daily/i })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows plain labels instead of internal status and type values", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()] } });

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    expect(within(row).getByText("Completed")).toBeInTheDocument();
    expect(within(row).getByText("Daily")).toBeInTheDocument();
    expect(within(row).getByText("2 KB")).toBeInTheDocument();
    expect(screen.queryByText("success")).not.toBeInTheDocument();
    expect(screen.queryByText("daily")).not.toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Type" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Reference" })).toBeInTheDocument();
    expect(screen.getByText("Available backups")).toBeInTheDocument();
  });

  it("tells a customer without self-service backups whom to ask", async () => {
    mockList.mockResolvedValue({ data: { enabled: false, backups: [] } });

    render(<BackupsPage />);

    expect(await screen.findByText(/contact your hosting provider/i)).toBeInTheDocument();
  });

  it("formats dates in the panel language, not the browser locale", async () => {
    const takenAt = "2026-07-01T10:00:00Z";
    const startedAt = "2026-07-02T10:00:00Z";
    const english = formatDateTime(takenAt);
    mockList.mockResolvedValue({
      data: { enabled: true, backups: [successBackup()], last_restore: restoreRow({ status: "success" }) },
    });
    await i18n.changeLanguage("ro");
    try {
      render(<BackupsPage />);
      expect(formatDateTime(takenAt)).not.toBe(english);
      expect(await screen.findByText(formatDateTime(takenAt))).toBeInTheDocument();
      expect(screen.getByText(formatDateTime(startedAt))).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("has a translated message for every refusal the backups API can answer", () => {
    const codes = [
      "backup_policy_lookup_failed", "backups_not_configured", "backups_list_failed",
      "backup_restores_lookup_failed", "backup_self_restore_disabled", "panel_shutting_down",
      "backup_not_found", "backup_not_restorable", "backup_snapshot_unreachable",
      "restore_in_progress", "account_migration_in_progress", "db_cluster_migration_in_progress",
      "restore_requires_suspended_account", "dns_zone_deletion_pending", "restore_start_failed",
      "agent_dialer_not_configured", "agent_dial_failed", "agent_call_failed",
      "invalid_catalog_id", "backup_lookup_failed",
    ];
    for (const lng of ["en", "ro"]) {
      const bundle = i18n.getResourceBundle(lng, "translation") as Record<string, string>;
      for (const code of codes) {
        expect(bundle[`errors.${code}`], `${lng} errors.${code}`).toBeTruthy();
      }
    }
  });
});

describe("BackupsPage download", () => {
  it("downloads a successful backup as a blob when Download is clicked", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()] } });
    mockDownload.mockResolvedValue({
      blob: new Blob(["tar-bytes"], { type: "application/x-tar" }),
      filename: "backup-snapabcdef0123.tar",
      contentType: "application/x-tar",
    });

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    const downloadBtn = within(row).getByRole("button", { name: /download/i });
    await userEvent.click(downloadBtn);

    await waitFor(() => expect(mockDownload).toHaveBeenCalledWith("b-1"));
    expect(URL.createObjectURL).toHaveBeenCalledTimes(1);
  });

  it("disables Download for a non-success backup", async () => {
    mockList.mockResolvedValue({
      data: {
        enabled: true,
        backups: [{ ...successBackup("b-2"), status: "running", restic_snapshot_id: "" }],
      },
    });

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    const downloadBtn = within(row).getByRole("button", { name: /download/i });
    expect(downloadBtn).toBeDisabled();
    expect(mockDownload).not.toHaveBeenCalled();
  });

  it("prevents concurrent archive downloads", async () => {
    let resolveDownload!: (value: {
      blob: Blob;
      filename: string;
      contentType: string;
    }) => void;
    mockList.mockResolvedValue({
      data: { enabled: true, backups: [successBackup("b-1"), successBackup("b-2")] },
    });
    mockDownload.mockImplementation(() => new Promise((resolve) => {
      resolveDownload = resolve;
    }));

    render(<BackupsPage />);

    const firstRow = await screen.findByRole("row", { name: /b-1/i });
    const secondRow = screen.getByRole("row", { name: /b-2/i });
    await userEvent.click(within(firstRow).getByRole("button", { name: /download/i }));

    expect(within(secondRow).getByRole("button", { name: /download/i })).toBeDisabled();
    expect(mockDownload).toHaveBeenCalledTimes(1);

    resolveDownload({
      blob: new Blob(["tar-bytes"], { type: "application/x-tar" }),
      filename: "backup-b-1.tar",
      contentType: "application/x-tar",
    });
    await waitFor(() => expect(URL.createObjectURL).toHaveBeenCalledTimes(1));
  });

  it("says to keep the tab open while the archive is fetched and reports it done afterwards", async () => {
    let resolveDownload!: (value: { blob: Blob; filename: string; contentType: string }) => void;
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()] } });
    mockDownload.mockImplementation(() => new Promise((resolve) => {
      resolveDownload = resolve;
    }));

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    await userEvent.click(within(row).getByRole("button", { name: /download/i }));

    expect(within(row).getByRole("button", { name: /preparing download/i })).toBeDisabled();
    expect(screen.getByText(/keep this tab open/i)).toBeInTheDocument();
    expect(toast.success).not.toHaveBeenCalled();

    resolveDownload({ blob: new Blob(["tar-bytes"]), filename: "backup.tar", contentType: "application/x-tar" });

    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(expect.stringMatching(/downloaded/i)));
    expect(toast.success).not.toHaveBeenCalledWith(expect.stringMatching(/started/i));
    expect(screen.queryByText(/keep this tab open/i)).not.toBeInTheDocument();
  });
});

function restoreRow(overrides: Record<string, unknown> = {}) {
  return {
    id: "r-1",
    tenant_id: "t-1",
    backup_id: "b-1",
    snapshot_id: "snap-b-1",
    status: "running",
    phase: "queued",
    left_suspended: false,
    started_at: "2026-07-02T10:00:00Z",
    updated_at: "2026-07-02T10:00:00Z",
    ...overrides,
  };
}

describe("BackupsPage restore", () => {
  it("starts a restore in the background and warns that the tenant will be signed out", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()], last_restore: null } });
    mockRestore.mockResolvedValue({ data: { restore: restoreRow() } });

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    await userEvent.click(within(row).getByRole("button", { name: /restore/i }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText(/signed out/i)).toBeInTheDocument();
    // The dialog names the backup by its date and states what is lost.
    const takenAt = formatDateTime("2026-07-01T10:00:00Z");
    expect(within(dialog).getByRole("heading")).toHaveTextContent(takenAt);
    expect(within(dialog).getByText(/replaced with the contents of this backup/i)).toBeInTheDocument();
    expect(within(dialog).getByText(/anything changed after that date is lost/i)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: /^restore$/i })).toHaveAttribute("data-variant", "destructive");
    await userEvent.click(within(dialog).getByRole("button", { name: /^restore$/i }));

    await waitFor(() => expect(mockRestore).toHaveBeenCalledWith("b-1"));
    expect(toast.success).toHaveBeenCalledWith(expect.stringMatching(/signed out/i));
    expect(await screen.findByText(/restore in progress/i)).toBeInTheDocument();
  });

  it("blocks Restore and Download while a restore is running", async () => {
    mockList.mockResolvedValue({
      data: { enabled: true, backups: [successBackup()], last_restore: restoreRow() },
    });

    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    expect(within(row).getByRole("button", { name: /restore/i })).toBeDisabled();
    expect(within(row).getByRole("button", { name: /download/i })).toBeDisabled();
  });

  it("does not infer unchanged data from an active account", async () => {
    mockList.mockResolvedValue({
      data: {
        enabled: true,
        backups: [successBackup()],
        last_restore: restoreRow({
          status: "failed",
          phase: "restoring",
          error: "backup: restore failed at restic_restore: repository locked",
          finished_at: "2026-07-02T10:05:00Z",
        }),
      },
    });

    render(<BackupsPage />);

    expect(await screen.findByText(/last restore failed/i)).toBeInTheDocument();
    expect(screen.getByText(/repository locked/)).toBeInTheDocument();
    expect(screen.queryByText(/nothing was changed/i)).not.toBeInTheDocument();
    expect(screen.getByText(/contact support before retrying/i)).toBeInTheDocument();
  });

  it("tells the tenant when a failed restore left the account suspended", async () => {
    mockList.mockResolvedValue({
      data: {
        enabled: true,
        backups: [successBackup()],
        last_restore: restoreRow({
          status: "failed",
          phase: "restoring",
          error: "backup: restore failed at home_apply: disk full",
          left_suspended: true,
          finished_at: "2026-07-02T10:05:00Z",
        }),
      },
    });

    render(<BackupsPage />);

    expect(await screen.findByText(/last restore failed/i)).toBeInTheDocument();
    expect(screen.getByText(/left suspended/i)).toBeInTheDocument();
  });
});


it("distinguishes a resume failure from a partial data restore", async () => {
  mockList.mockResolvedValue({ data: {
    enabled: true, backups: [successBackup()],
    last_restore: restoreRow({ status: "failed", phase: "resuming", left_suspended: true }),
  } });
  render(<BackupsPage />);
  expect(await screen.findByText(/files and databases were restored, but bringing the site back online failed/i)).toBeInTheDocument();
  expect(screen.queryByText(/partly replaced/i)).not.toBeInTheDocument();
});

describe("BackupsPage states", () => {
  it("shows a spinner while loading and the empty state once an empty list has loaded", async () => {
    let finish: (value: { data: { enabled: boolean; backups: never[] } }) => void = () => {};
    mockList.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    render(<BackupsPage />);

    expect(screen.getByText("Loading...")).toHaveClass("sr-only");
    expect(screen.queryByText(/no restorable backups/i)).not.toBeInTheDocument();
    finish({ data: { enabled: true, backups: [] } });
    expect(await screen.findByRole("heading", { name: /no restorable backups/i })).toBeInTheDocument();
  });

  it("keeps the restore dialog open and busy until the restore has started", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()], last_restore: null } });
    let finish: (value: { data: { restore: ReturnType<typeof restoreRow> } }) => void = () => {};
    mockRestore.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    await userEvent.click(within(row).getByRole("button", { name: /restore/i }));
    const dialog = await screen.findByRole("alertdialog");
    await userEvent.click(within(dialog).getByRole("button", { name: /^restore$/i }));

    expect(await within(dialog).findByRole("button", { name: "Starting restore..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({ data: { restore: restoreRow() } });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("keeps the restore dialog open for another try when the restore cannot start", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()], last_restore: null } });
    mockRestore.mockRejectedValueOnce(new Error("restore down"));
    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    await userEvent.click(within(row).getByRole("button", { name: /restore/i }));
    const dialog = await screen.findByRole("alertdialog");
    await userEvent.click(within(dialog).getByRole("button", { name: /^restore$/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("restore down"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: /^restore$/i })).toBeEnabled();
  });
});

describe("BackupsPage shared wording", () => {
  it("shows an empty size as 0 B, a missing reference as a dash and an unknown state in words", async () => {
    mockList.mockResolvedValue({
      data: {
        enabled: true,
        backups: [
          { ...successBackup("b-2"), bytes: 0, restic_snapshot_id: "", status: "needs_review", retention_class: "yearly" },
          { ...successBackup("b-3"), bytes: 1536, status: "running", retention_class: "weekly" },
        ],
      },
    });

    render(<BackupsPage />);

    const odd = await screen.findByRole("row", { name: /Yearly/ });
    expect(within(odd).getByText("0 B")).toBeInTheDocument();
    expect(within(odd).getByText("-")).toBeInTheDocument();
    expect(within(odd).getByText("Needs review")).toBeInTheDocument();
    const running = screen.getByRole("row", { name: /Weekly/ });
    expect(within(running).getByText("1.5 KB")).toBeInTheDocument();
    expect(within(running).getByText("In progress")).toHaveAttribute("data-variant", "secondary");
  });

  it("explains a failed download in words when the error carries no message", async () => {
    mockList.mockResolvedValue({ data: { enabled: true, backups: [successBackup()] } });
    mockDownload.mockRejectedValueOnce({});
    render(<BackupsPage />);

    const row = await screen.findByRole("row", { name: /daily/i });
    await userEvent.click(within(row).getByRole("button", { name: "Download" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not download the backup. Try again."));
  });

  it("reads in Romanian", async () => {
    mockList.mockResolvedValue({
      data: { enabled: true, backups: [successBackup()], last_restore: restoreRow({ status: "running" }) },
    });
    await i18n.changeLanguage("ro");
    try {
      render(<BackupsPage />);

      const row = await screen.findByRole("row", { name: /Zilnic/ });
      expect(within(row).getByRole("button", { name: "Descărcați" })).toBeInTheDocument();
      expect(within(row).getByRole("button", { name: "Restaurați" })).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Backup-uri" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Creat la" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Dimensiune" })).toBeInTheDocument();
      expect(screen.getByText("Restaurare în curs")).toBeInTheDocument();
      expect(screen.getByText("Contul este suspendat până la finalizarea restaurării.")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
