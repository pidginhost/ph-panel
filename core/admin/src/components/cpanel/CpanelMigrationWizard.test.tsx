import { beforeAll, expect, it, vi } from "vitest";
import type { ReactElement } from "react";
import { act, render as renderBare, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { CpanelMigrationWizard } from "@phpanel/core-shared/components/cpanel/CpanelMigrationWizard";
import type { CpanelMigration, CpanelMigrationsApi } from "@phpanel/core-shared/lib/api/cpanel-migrations";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

// The result step navigates to the imported account, so it needs a router.
function render(ui: ReactElement) {
  return renderBare(<MemoryRouter>{ui}</MemoryRouter>);
}

// Radix Select needs these in jsdom.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

it("creates a reseller upload without an owner or source credentials and reaches the uploader", async () => {
  const user = userEvent.setup();
  const created: CpanelMigration = {
    id: "job", created_by: "reseller", reseller_id: "reseller", source_kind: "upload",
    insecure_skip_tls: false, auto_apply: false, status: "pending", phase: "validating",
    created_at: "2026-09-08T10:00:00Z", updated_at: "2026-09-08T10:00:00Z",
  };
  const api: CpanelMigrationsApi = {
    create: vi.fn().mockResolvedValue(created),
    get: vi.fn().mockResolvedValue({ ...created, status: "running", phase: "staging", node_id: "node" }),
    probe: vi.fn(), list: vi.fn(), plan: vi.fn(), apply: vi.fn(), cancel: vi.fn(),
    credentials: vi.fn(), remove: vi.fn(), archiveOffset: vi.fn(), uploadArchiveRange: vi.fn(),
  };
  // The panel refuses a reseller job that names no plan.
  const targets = { nodes: [], plans: [{ id: "plan-1", name: "Starter" }], planRequired: true };
  render(<CpanelMigrationWizard api={api} targets={targets} />);
  await user.click(screen.getByRole("button", { name: /upload an archive/i }));
  expect(screen.queryByRole("combobox", { name: /owner/i })).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
  await user.click(screen.getByRole("combobox", { name: "Plan" }));
  await user.click(await screen.findByRole("option", { name: "Starter" }));
  await user.click(screen.getByRole("button", { name: /continue/i }));
  expect(api.create).toHaveBeenCalledExactlyOnceWith({ source_kind: "upload", plan_id: "plan-1", auto_apply: false });
  expect(await screen.findByLabelText(/archive/i)).toBeInTheDocument();
  expect(api.probe).not.toHaveBeenCalled();
  expect(screen.queryByLabelText(/api token/i)).not.toBeInTheDocument();
});

// The plan stays visible after a failed apply, so the error must appear with it.
it("shows why an apply failed", async () => {
  const user = userEvent.setup();
  const job: CpanelMigration = {
    id: "job", created_by: "owner", reseller_id: "owner", source_kind: "upload",
    insecure_skip_tls: false, auto_apply: false, status: "running", phase: "awaiting_review",
    created_at: "2026-09-08T10:00:00Z", updated_at: "2026-09-08T10:00:00Z",
  };
  const api: CpanelMigrationsApi = {
    create: vi.fn(), get: vi.fn().mockResolvedValue(job), probe: vi.fn(), list: vi.fn(),
    plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    apply: vi.fn().mockRejectedValue(new Error("Choose a plan for this account")),
    cancel: vi.fn(), credentials: vi.fn(), remove: vi.fn(), archiveOffset: vi.fn(), uploadArchiveRange: vi.fn(),
  };
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={job} />);

  await user.click(await screen.findByRole("button", { name: "Create the account" }));

  expect(await screen.findByRole("alert")).toHaveTextContent("Choose a plan for this account");
  expect(screen.getByText(/review olduser at old\.test/i)).toBeInTheDocument();
});

it.each(["awaiting_review", "transferring"] as const)("shows a failed cancellation during %s and clears it on retry", async (phase) => {
  const user = userEvent.setup();
  const job: CpanelMigration = {
    id: "job", created_by: "owner", reseller_id: "owner", source_kind: "upload",
    insecure_skip_tls: false, auto_apply: false, status: "running", phase,
    created_at: "2026-09-08T10:00:00Z", updated_at: "2026-09-08T10:00:00Z",
  };
  const api: CpanelMigrationsApi = {
    create: vi.fn(), get: vi.fn().mockResolvedValue(job), probe: vi.fn(), list: vi.fn(),
    plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    apply: vi.fn(), cancel: vi.fn().mockRejectedValueOnce(new Error("Cancellation unavailable")),
    credentials: vi.fn(), remove: vi.fn(), archiveOffset: vi.fn(), uploadArchiveRange: vi.fn(),
  };
  const onJobChanged = vi.fn();
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={job} onJobChanged={onJobChanged} />);

  await user.click(await screen.findByRole("button", { name: "Cancel migration" }));
  await user.click(await screen.findByRole("button", { name: "Yes, cancel migration" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("Cancellation unavailable");
  expect(api.cancel).toHaveBeenCalledExactlyOnceWith("job");
  expect(screen.getByText(phase === "awaiting_review" ? /review olduser at old\.test/i : "Migration progress")).toBeInTheDocument();
  expect(screen.queryByText("Migration result")).not.toBeInTheDocument();

  const canceled: CpanelMigration = { ...job, status: "canceled" };
  let finishCancel!: () => void;
  vi.mocked(api.cancel).mockImplementationOnce(() => new Promise<void>((resolve) => { finishCancel = resolve; }));
  await user.click(screen.getByRole("button", { name: "Cancel migration" }));
  await user.click(await screen.findByRole("button", { name: "Yes, cancel migration" }));
  await waitFor(() => expect(api.cancel).toHaveBeenCalledTimes(2));
  expect(screen.getByRole("button", { name: "Canceling" })).toBeDisabled();
  await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
  expect(screen.queryByText("Migration result")).not.toBeInTheDocument();

  await act(async () => {
    vi.mocked(api.get).mockResolvedValue(canceled);
    finishCancel();
  });

  expect(await screen.findByText("Migration result")).toBeInTheDocument();
  await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
  expect(api.cancel).toHaveBeenNthCalledWith(2, "job");
  expect(onJobChanged).toHaveBeenCalledWith(canceled);
  expect(api.apply).not.toHaveBeenCalled();
});

function mockApi(over: Partial<CpanelMigrationsApi> = {}): CpanelMigrationsApi {
  return {
    create: vi.fn(), get: vi.fn(), probe: vi.fn(), list: vi.fn(), plan: vi.fn(), apply: vi.fn(), cancel: vi.fn(),
    credentials: vi.fn(), remove: vi.fn(), archiveOffset: vi.fn(), uploadArchiveRange: vi.fn(),
    ...over,
  };
}

const reviewJob: CpanelMigration = {
  id: "job", created_by: "owner", reseller_id: "owner", source_kind: "upload",
  insecure_skip_tls: false, auto_apply: false, status: "running", phase: "awaiting_review",
  created_at: "2026-09-08T10:00:00Z", updated_at: "2026-09-08T10:00:00Z",
};

// cPanel shows an API token once, so a form that empties on Back may be one
// the operator cannot fill in again.
it("keeps the tested source when going back from the destination", async () => {
  const user = userEvent.setup();
  const api = mockApi({
    probe: vi.fn().mockResolvedValue({
      main_domain: "old.test", backup_feature: "on", quota_mb_used: 10, quota_mb_limit: 0,
      quota_unlimited: true, ready: true,
    }),
    create: vi.fn().mockRejectedValue(new Error("No server has room for this account")),
  });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} />);
  await user.click(screen.getByRole("button", { name: /connect to a cpanel host/i }));
  await user.type(screen.getByLabelText("Hostname"), "cpanel.old.test");
  await user.type(screen.getByLabelText("Username"), "olduser");
  await user.type(screen.getByLabelText("API token"), "s3cret-token");
  await user.click(screen.getByRole("button", { name: "Test connection" }));
  await user.click(await screen.findByRole("button", { name: "Continue" }));
  expect(screen.getByText("Destination")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("No server has room for this account");

  await user.click(screen.getByRole("button", { name: "Back" }));

  expect(screen.queryByText("Destination")).not.toBeInTheDocument();
  // The create failure belongs to the destination that was just left.
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(screen.getByText("Main domain")).toBeVisible();
  expect(screen.getByText("cpanel.old.test")).toBeVisible();
  expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled();
  expect(api.probe).toHaveBeenCalledTimes(1);

  vi.mocked(api.create).mockResolvedValue({ ...reviewJob, source_kind: "remote", phase: "validating" });
  vi.mocked(api.get).mockResolvedValue({ ...reviewJob, source_kind: "remote", phase: "validating" });
  await user.click(screen.getByRole("button", { name: "Continue" }));
  await user.click(screen.getByRole("button", { name: "Continue" }));
  expect(api.create).toHaveBeenLastCalledWith(expect.objectContaining({
    source_kind: "remote", source_host: "cpanel.old.test", source_username: "olduser", source_token: "s3cret-token",
  }));
  expect(await screen.findByText("Migration progress")).toBeInTheDocument();
});

it("goes back from the source form to the choice of source", async () => {
  const user = userEvent.setup();
  render(<CpanelMigrationWizard api={mockApi()} targets={{ nodes: [], plans: [] }} />);
  await user.click(screen.getByRole("button", { name: /connect to a cpanel host/i }));
  await user.click(screen.getByRole("button", { name: "Back" }));
  expect(screen.getByRole("button", { name: /upload an archive/i })).toBeInTheDocument();
  expect(screen.queryByLabelText("API token")).not.toBeInTheDocument();
});

it("offers a retry when the plan cannot be loaded", async () => {
  const user = userEvent.setup();
  const api = mockApi({
    plan: vi.fn()
      .mockRejectedValueOnce(new Error("The migration could not be loaded."))
      .mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
  });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={reviewJob} />);

  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("The migration could not be loaded.");
  await user.click(within(alert).getByRole("button", { name: "Retry" }));

  expect(await screen.findByText(/review olduser at old\.test/i)).toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(api.plan).toHaveBeenCalledTimes(2);
});

// Applied or canceled from another tab: the refusal is the first sign, and
// the screen must stop offering the step the job has already left.
it("shows where the job is after the panel refuses an apply", async () => {
  const user = userEvent.setup();
  const api = mockApi({
    plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    apply: vi.fn().mockRejectedValue(new Error("This migration is not waiting for a review.")),
    get: vi.fn().mockResolvedValue({ ...reviewJob, status: "canceled" }),
  });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={reviewJob} />);

  await user.click(await screen.findByRole("button", { name: "Create the account" }));

  expect(await screen.findByText("Migration result")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Create the account" })).not.toBeInTheDocument();
});

it("keeps the reason an action failed when the job cannot be reloaded either", async () => {
  const user = userEvent.setup();
  const api = mockApi({
    plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    cancel: vi.fn().mockRejectedValue(new Error("Cancellation unavailable")),
    get: vi.fn().mockRejectedValue(new Error("The migration could not be loaded.")),
  });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={reviewJob} />);

  await user.click(await screen.findByRole("button", { name: "Cancel migration" }));
  await user.click(await screen.findByRole("button", { name: "Yes, cancel migration" }));

  expect(await screen.findByRole("alert")).toHaveTextContent("Cancellation unavailable");
  await waitFor(() => expect(api.get).toHaveBeenCalledWith("job"));
  expect(screen.getByRole("alert")).toHaveTextContent("Cancellation unavailable");
});

// A canceled job is never picked up again, so one stray click must not end it.
it.each(["awaiting_review", "transferring"] as const)("asks before canceling a migration during %s", async (phase) => {
  const user = userEvent.setup();
  const job: CpanelMigration = {
    ...reviewJob, phase, source_kind: "remote", source_username: "olduser", source_host: "cpanel.old.test",
  };
  const api = mockApi({
    plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    get: vi.fn().mockResolvedValue(job),
    cancel: vi.fn().mockResolvedValue(undefined),
  });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={job} />);

  await user.click(await screen.findByRole("button", { name: "Cancel migration" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("olduser@cpanel.old.test");
  expect(dialog).toHaveTextContent(/cannot be resumed/i);
  expect(api.cancel).not.toHaveBeenCalled();

  await user.click(within(dialog).getByRole("button", { name: "Keep the migration" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  expect(api.cancel).not.toHaveBeenCalled();

  vi.mocked(api.get).mockResolvedValue({ ...job, status: "canceled" });
  await user.click(screen.getByRole("button", { name: "Cancel migration" }));
  await user.click(await screen.findByRole("button", { name: "Yes, cancel migration" }));

  expect(await screen.findByText("Migration result")).toBeInTheDocument();
  expect(api.cancel).toHaveBeenCalledExactlyOnceWith("job");
});

// Each job on a remote source asks the live cPanel account for a full backup.
it("creates one job when Continue is clicked twice", async () => {
  const user = userEvent.setup();
  const api = mockApi({ create: vi.fn().mockReturnValue(new Promise(() => {})) });
  render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} onClose={() => {}} />);
  await user.click(screen.getByRole("button", { name: /upload an archive/i }));

  await user.click(screen.getByRole("button", { name: "Continue" }));
  await user.click(screen.getByRole("button", { name: "Continue" }));

  expect(api.create).toHaveBeenCalledTimes(1);
  expect(screen.getByRole("status")).toHaveTextContent("Creating the job");
  expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Back" })).toBeDisabled();
});

it("walks an upload from the destination to the uploader in Romanian", async () => {
  await i18n.changeLanguage("ro");
  try {
    const user = userEvent.setup();
    const created: CpanelMigration = { ...reviewJob, status: "pending", phase: "validating" };
    const api = mockApi({
      create: vi.fn().mockResolvedValue(created),
      get: vi.fn().mockResolvedValue({ ...created, status: "running", phase: "staging", node_id: "node" }),
    });
    render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [{ id: "plan-1", name: "Starter" }], planRequired: true }} />);

    await user.click(screen.getByRole("button", { name: "Încărcați o arhivă pe care o aveți deja" }));
    expect(screen.getByText("Destinație")).toBeInTheDocument();
    expect(screen.getByText("Aplicați fără a verifica planul")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Înapoi" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
    await user.click(screen.getByRole("combobox", { name: "Plan" }));
    await user.click(await screen.findByRole("option", { name: "Starter" }));
    await user.click(screen.getByRole("button", { name: "Continuați" }));

    expect(await screen.findByLabelText("Arhivă")).toBeInTheDocument();
    expect(screen.getByText("Încărcați arhiva")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Încărcați" })).toBeDisabled();
    expect(rawKeys()).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
  }
});

it("shows the review and the cancel question in Romanian", async () => {
  await i18n.changeLanguage("ro");
  try {
    const user = userEvent.setup();
    const api = mockApi({
      get: vi.fn().mockResolvedValue(reviewJob),
      plan: vi.fn().mockResolvedValue({ username: "olduser", main_domain: "old.test" }),
    });
    render(<CpanelMigrationWizard api={api} targets={{ nodes: [], plans: [] }} job={reviewJob} />);

    expect(await screen.findByRole("button", { name: "Creați contul" })).toBeInTheDocument();
    expect(screen.getByText("Verificați olduser de pe old.test")).toBeInTheDocument();
    expect(screen.getByText("Cutii poștale")).toBeInTheDocument();
    expect(screen.getAllByText("Niciun element găsit").length).toBeGreaterThan(0);

    await user.click(screen.getByRole("button", { name: "Anulați migrarea" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Anulați această migrare?" });
    expect(within(dialog).getByText(/^Migrarea pentru arhiva încărcată se oprește definitiv și nu poate fi reluată\./)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Păstrați migrarea" })).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Da, anulați migrarea" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
  }
});
