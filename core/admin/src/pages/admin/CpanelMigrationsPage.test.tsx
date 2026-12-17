/**
 * CpanelMigrationsPage tests.
 *
 * The page is a thin mount over the shared screen, so what is worth pinning
 * here is the wiring an operator actually depends on: that existing jobs are
 * listed, that a new migration starts at the source, and that reopening a job
 * that is already running lands on the step it has reached rather than sending
 * the operator back through a wizard for a job that exists.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation, useNavigate } from "react-router";

const { mockList, mockGet, mockPlan, mockNodes, mockPlans, mockResellers } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockGet: vi.fn(),
  mockPlan: vi.fn(),
  mockNodes: vi.fn(),
  mockPlans: vi.fn(),
  mockResellers: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  cpanelMigrations: {
    list: mockList,
    get: mockGet,
    plan: mockPlan,
    probe: vi.fn(),
    create: vi.fn(),
    apply: vi.fn(),
    cancel: vi.fn(),
    credentials: vi.fn(),
    remove: vi.fn(),
  },
  nodes: { list: mockNodes },
  plans: { list: mockPlans },
  resellers: { list: mockResellers },
}));

import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { CpanelMigrationsPage } from "./CpanelMigrationsPage";
import { cpanelMigrations } from "../../lib/api/admin";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

function job(over: Record<string, unknown> = {}) {
  return {
    id: "77777777-0000-4000-8000-000000000001",
    created_by: "c",
    reseller_id: "r",
    source_kind: "remote",
    node_id: "77777777-0000-4000-8000-000000000002",
    source_host: "cpanel.example.test",
    source_username: "bob",
    insecure_skip_tls: false,
    auto_apply: false,
    status: "running",
    phase: "transferring",
    created_at: "2026-09-08T10:00:00Z",
    updated_at: "2026-09-08T10:05:00Z",
    started_at: "2026-09-08T10:00:30Z",
    ...over,
  };
}

beforeEach(() => {
  mockList.mockReset().mockResolvedValue([]);
  mockGet.mockReset();
  mockPlan.mockReset();
  mockNodes.mockReset().mockResolvedValue({ data: [] });
  mockPlans.mockReset().mockResolvedValue({ data: [] });
  mockResellers.mockReset().mockResolvedValue({ data: [] });
});

// Shows the address and stands in for the browser's Back button.
function Address() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output data-testid="address">{location.pathname + location.search}</output>
      <button onClick={() => navigate(-1)}>browser back</button>
    </>
  );
}

function renderPage(path = "/cpanel-migrations") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <CpanelMigrationsPage />
      <Address />
    </MemoryRouter>,
  );
}

const JOB_ID = "77777777-0000-4000-8000-000000000001";

describe("CpanelMigrationsPage", () => {
  it("waits for all owner pages before allowing a new migration", async () => {
    let complete!: () => void;
    mockResellers.mockResolvedValueOnce({ data: [{ id: "r1", username: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockImplementationOnce(() => new Promise((resolve) => {
        complete = () => resolve({ data: [{ id: "r2", username: "second" }], meta: { page: 2, per_page: 1, total: 2 } });
      }));
    renderPage();

    await waitFor(() => expect(complete).toBeDefined());
    expect(screen.getByRole("button", { name: /new migration/i })).toBeDisabled();
    await act(async () => { complete(); });
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());
  });

  it.each([
    { name: "nodes", load: mockNodes },
    { name: "plans", load: mockPlans },
    { name: "owners", load: mockResellers },
  ])("retries a later $name page failure before allowing creation", async ({ load }) => {
    load.mockResolvedValueOnce({ data: [{ id: "first" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockRejectedValueOnce(new Error("Migration choices unavailable"));
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Migration choices unavailable");
    expect(screen.getByRole("button", { name: /new migration/i })).toBeDisabled();
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(load.mock.calls).toEqual([[1], [2], [1]]);
  });

  it("opens existing jobs when target choices are unavailable", async () => {
    mockResellers.mockRejectedValueOnce(new Error("Owners unavailable"));
    mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("Owners unavailable");
    await user.click(await screen.findByRole("button", { name: /view result/i }));
    expect(await screen.findByText(/migration result/i)).toBeInTheDocument();
  });

  it("stops loading target pages after leaving the screen", async () => {
    let complete!: () => void;
    mockResellers.mockImplementationOnce(() => new Promise((resolve) => {
      complete = () => resolve({ data: [{ id: "r1" }], meta: { page: 1, per_page: 1, total: 2 } });
    }));
    const view = renderPage();
    await waitFor(() => expect(complete).toBeDefined());
    view.unmount();
    await act(async () => { complete(); });

    expect(mockResellers.mock.calls).toEqual([[1]]);
  });

  it("shows an empty state when no migration has been run", async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/no cpanel migrations yet/i)).toBeInTheDocument();
    });
  });

  it("lists existing migrations", async () => {
    mockList.mockResolvedValue([job()]);
    renderPage();

    await waitFor(() => {
      expect(screen.getByText("bob@cpanel.example.test")).toBeInTheDocument();
    });
    expect(screen.getByText(/moving files, databases and mail/i)).toBeInTheDocument();
  });

  it("says an upload job is waiting for the operator's archive", async () => {
    mockList.mockResolvedValue([
      job({ source_kind: "upload", source_host: undefined, source_username: undefined, phase: "staging" }),
    ]);
    renderPage();

    expect(await screen.findByText("Waiting for you to upload the archive")).toBeInTheDocument();
    expect(screen.queryByText(/fetching the backup/i)).not.toBeInTheDocument();
  });

  it("names each row's progress bar after its source", async () => {
    mockList.mockResolvedValue([
      job(),
      job({ id: "77777777-0000-4000-8000-000000000009", source_kind: "upload", source_host: undefined, source_username: undefined }),
    ]);
    renderPage();

    expect(await screen.findByRole("progressbar", { name: "Progress of bob@cpanel.example.test" })).toBeInTheDocument();
    expect(screen.getByRole("progressbar", { name: "Progress of Uploaded archive" })).toBeInTheDocument();
  });

  it("starts a new migration by asking where the account is", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());

    await user.click(screen.getByRole("button", { name: /new migration/i }));
    expect(screen.getByRole("button", { name: /connect to a cpanel host/i })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /connect to a cpanel host/i }));
    expect(screen.getByLabelText(/hostname/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/api token/i)).toBeInTheDocument();
  });

  it("offers the archive upload for an operator with no access to the source", async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());

    await user.click(screen.getByRole("button", { name: /new migration/i }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));

    // Straight to the destination: an uploaded archive has no source to probe.
    expect(screen.queryByLabelText(/api token/i)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /continue/i })).toBeInTheDocument();
  });

  it("asks an upload job that is still staging for its archive", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue([
      job({ source_kind: "upload", source_host: undefined, source_username: undefined, phase: "staging" }),
    ]);
    mockGet.mockResolvedValue(job({ source_kind: "upload", phase: "staging" }));
    renderPage();

    await waitFor(() => expect(screen.getByRole("button", { name: /open/i })).toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: /open/i }));

    expect(screen.getByLabelText(/archive/i)).toBeInTheDocument();
  });

  it("shows the uploader when polling reaches staging", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue([job({ source_kind: "upload", phase: "validating" })]);
    mockGet.mockResolvedValue(job({ source_kind: "upload", phase: "staging" }));
    renderPage();
    await user.click(await screen.findByRole("button", { name: /open/i }));
    expect(await screen.findByLabelText(/archive/i)).toBeInTheDocument();
  });

  it("resumes a running job at the step its phase implies", async () => {
    // Reopening a job that is already transferring must not walk the operator
    // back through the source form for an import that is well past it.
    const user = userEvent.setup();
    mockList.mockResolvedValue([job()]);
    mockGet.mockResolvedValue(job());
    renderPage();

    await waitFor(() => expect(screen.getByRole("button", { name: /open/i })).toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: /open/i }));

    expect(screen.queryByLabelText(/api token/i)).not.toBeInTheDocument();
    expect(screen.getByText(/migration progress/i)).toBeInTheDocument();
  });

  it("opens a finished job on its result rather than its progress", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue([
      job({ status: "success", phase: "completed", result_json: { apply: true, summary: { create: 3 } } }),
    ]);
    renderPage();

    await waitFor(() =>
      expect(screen.getByRole("button", { name: /view result/i })).toBeInTheDocument(),
    );
    await user.click(screen.getByRole("button", { name: /view result/i }));

    expect(screen.getByText(/migration result/i)).toBeInTheDocument();
    expect(mockGet).not.toHaveBeenCalled();
  });

  // Lists come 25 rows a page; an owner picker built from page 1 hides every
  // operator after it.
  it("offers owners from every page of the reseller list", async () => {
    const user = userEvent.setup();
    Element.prototype.hasPointerCapture ??= () => false;
    Element.prototype.scrollIntoView ??= () => {};
    mockResellers.mockImplementation(async (page: number) => ({
      data: [{ id: `r${page}`, username: `reseller-${page}` }],
      meta: { page, per_page: 1, total: 2 },
    }));
    renderPage();
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: /new migration/i }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));

    await user.click(screen.getByRole("combobox", { name: "Owner" }));
    expect(await screen.findByRole("option", { name: "reseller-2" })).toBeInTheDocument();
    expect(mockResellers.mock.calls.map(([page]) => page)).toEqual([1, 2]);
  });

  it("offers only hosting servers and plans for imports", async () => {
    const user = userEvent.setup();
    Element.prototype.hasPointerCapture ??= () => false;
    Element.prototype.scrollIntoView ??= () => {};
    mockNodes.mockResolvedValue({ data: [
      { id: "n1", name: "Web", node_type: "hosting" },
      { id: "n2", name: "Static", node_type: "static" },
      { id: "n3", name: "DNS", node_type: "dns_only" },
    ] });
    mockPlans.mockResolvedValue({ data: [
      { id: "p1", name: "Web", kind: "hosting" },
      { id: "p2", name: "Static", kind: "static" },
    ] });
    renderPage();
    await waitFor(() => expect(screen.getByRole("button", { name: /new migration/i })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: /new migration/i }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));
    for (const name of ["Server", "Plan"]) {
      await user.click(screen.getByRole("combobox", { name }));
      expect(screen.queryByRole("option", { name: /Static|DNS/ })).not.toBeInTheDocument();
      await user.click(screen.getByRole("option", { name: "Web" }));
    }
  });

  it("reports a listing failure instead of pretending there is nothing", async () => {
    mockList.mockRejectedValue(new Error("cpanel_migrations_list_failed"));
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(/cpanel_migrations_list_failed/i);
    });
  });

  it("offers a retry and no empty state when the list cannot be loaded", async () => {
    mockList.mockRejectedValueOnce(new Error("The migrations could not be listed."));
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The migrations could not be listed.");
    expect(screen.queryByText(/no cpanel migrations yet/i)).not.toBeInTheDocument();
    // The empty state holds the button on an empty list; a failed load has none.
    expect(screen.getByRole("button", { name: "New migration" })).toBeInTheDocument();

    mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("bob@cpanel.example.test")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the listed migrations when a later refresh fails", async () => {
    mockList.mockResolvedValueOnce([job({ status: "success", phase: "completed" })]);
    const user = userEvent.setup();
    renderPage();
    expect(await screen.findByText("bob@cpanel.example.test")).toBeInTheDocument();

    mockList.mockRejectedValueOnce(new Error("The migrations could not be listed."));
    await user.click(screen.getByRole("button", { name: "Refresh" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("The migrations could not be listed.");
    expect(screen.getByText("bob@cpanel.example.test")).toBeInTheDocument();
  });

  it("shows the list and the first wizard steps in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      mockList.mockResolvedValue([
        job(),
        job({
          id: "77777777-0000-4000-8000-000000000009",
          source_kind: "upload",
          source_host: undefined,
          source_username: undefined,
          status: "success",
          phase: "completed",
        }),
      ]);
      const user = userEvent.setup();
      renderPage();

      expect(await screen.findByRole("heading", { name: "Migrări cPanel" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Sursă" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Fază" })).toBeInTheDocument();
      expect(screen.getByText("Se mută fișierele, bazele de date și emailul")).toBeInTheDocument();
      expect(screen.getByText("Arhivă încărcată")).toBeInTheDocument();
      // Both rows started at the same time, written in the panel language.
      expect(screen.getAllByText(formatDateTime("2026-09-08T10:00:30Z"))).toHaveLength(2);
      expect(screen.getByRole("button", { name: "Vedeți rezultatul" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Deschideți" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);

      const start = screen.getByRole("button", { name: "Migrare nouă" });
      await waitFor(() => expect(start).toBeEnabled());
      await user.click(start);
      expect(await screen.findByText("Unde se află contul acum?")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Conectați-vă la un server cPanel" }));
      expect(screen.getByLabelText("Hostname")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Testați conexiunea" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Continuați" })).toBeDisabled();
      // The host name placeholder is an example, not a key.
      expect(rawKeys(["cpanel.example.com"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("ignores a slow poll answer that lands after a newer one", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mockList.mockResolvedValue([job()]);
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      renderPage();
      expect(await screen.findByRole("button", { name: "Open" })).toBeInTheDocument();

      let answerPoll!: (rows: unknown[]) => void;
      mockList.mockReturnValueOnce(new Promise((resolve) => { answerPoll = resolve; }));
      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(mockList).toHaveBeenCalledTimes(2);

      mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
      await user.click(screen.getByRole("button", { name: "Refresh" }));
      expect(await screen.findByRole("button", { name: /view result/i })).toBeInTheDocument();

      await act(async () => { answerPoll([job()]); });
      expect(screen.getByRole("button", { name: /view result/i })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Open" })).not.toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("ignores a slow poll failure that lands after a newer answer", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mockList.mockResolvedValue([job()]);
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      renderPage();
      expect(await screen.findByRole("button", { name: "Open" })).toBeInTheDocument();

      let failPoll!: (reason: unknown) => void;
      mockList.mockReturnValueOnce(new Promise((_, reject) => { failPoll = reject; }));
      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(mockList).toHaveBeenCalledTimes(2);

      mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
      await user.click(screen.getByRole("button", { name: "Refresh" }));
      expect(await screen.findByRole("button", { name: /view result/i })).toBeInTheDocument();

      await act(async () => { failPoll(new Error("The migrations could not be listed.")); });
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("refreshes the list on its own while a migration is still running", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mockList.mockResolvedValue([job()]);
      renderPage();
      expect(await screen.findByText("bob@cpanel.example.test")).toBeInTheDocument();
      expect(mockList).toHaveBeenCalledTimes(1);

      mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(mockList).toHaveBeenCalledTimes(2);
      expect(await screen.findByRole("button", { name: /view result/i })).toBeInTheDocument();

      // Nothing is running any more, so nothing is left to watch.
      await act(async () => { await vi.advanceTimersByTimeAsync(15000); });
      expect(mockList).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not poll a list of finished migrations", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      mockList.mockResolvedValue([job({ status: "failed", phase: "staging" })]);
      renderPage();
      expect(await screen.findByText("bob@cpanel.example.test")).toBeInTheDocument();

      await act(async () => { await vi.advanceTimersByTimeAsync(15000); });
      expect(mockList).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("describes both ways to import and starts one from the empty list", async () => {
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByText(/upload a cpmove archive/i)).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "New migration" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "New migration" }));
    expect(screen.getByRole("button", { name: /connect to a cpanel host/i })).toBeInTheDocument();
  });

  it("shows no page spinner under the header while the choices load", async () => {
    mockResellers.mockImplementationOnce(() => new Promise(() => {}));
    const view = renderPage();

    expect(await screen.findByText(/no cpanel migrations yet/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "New migration" })).toBeDisabled();
    expect(view.container.querySelector(".animate-spin")).toBeNull();
  });

  it("shows the list for an empty job parameter", async () => {
    renderPage("/cpanel-migrations?job=");
    expect(await screen.findByText(/no cpanel migrations yet/i)).toBeInTheDocument();
    expect(mockGet).not.toHaveBeenCalled();
  });

  it("opens the job named in the address without a click", async () => {
    mockGet.mockResolvedValue(job());
    renderPage(`/cpanel-migrations?job=${JOB_ID}`);

    expect(await screen.findByText("Migration progress")).toBeInTheDocument();
    expect(mockGet).toHaveBeenCalledWith(JOB_ID);
  });

  it("keeps the open job in the address and closes it on the browser's Back", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue([job()]);
    mockGet.mockResolvedValue(job());
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Open" }));
    expect(await screen.findByText("Migration progress")).toBeInTheDocument();
    expect(screen.getByTestId("address")).toHaveTextContent(`/cpanel-migrations?job=${JOB_ID}`);

    await user.click(screen.getByRole("button", { name: "browser back" }));
    expect(await screen.findByRole("button", { name: "Open" })).toBeInTheDocument();
    expect(screen.queryByText("Migration progress")).not.toBeInTheDocument();
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/cpanel-migrations$/);
  });

  it("takes the job out of the address when going back to the list", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue([job({ status: "success", phase: "completed" })]);
    mockGet.mockResolvedValue(job({ status: "success", phase: "completed" }));
    renderPage(`/cpanel-migrations?job=${JOB_ID}`);

    expect(await screen.findByText("Migration result")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Back to migrations" }));

    expect(await screen.findByRole("button", { name: /view result/i })).toBeInTheDocument();
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/cpanel-migrations$/);
  });

  it("says so when the job in the address cannot be loaded", async () => {
    const user = userEvent.setup();
    mockGet.mockRejectedValueOnce(new Error("This migration no longer exists, or it belongs to another operator."));
    renderPage(`/cpanel-migrations?job=${JOB_ID}`);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("This migration no longer exists");
    expect(screen.queryByText("Migration progress")).not.toBeInTheDocument();

    mockGet.mockResolvedValue(job());
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("Migration progress")).toBeInTheDocument();
  });

  it("returns to the list from a job that cannot be loaded", async () => {
    const user = userEvent.setup();
    mockGet.mockRejectedValue(new Error("This migration no longer exists, or it belongs to another operator."));
    renderPage(`/cpanel-migrations?job=${JOB_ID}`);

    await screen.findByRole("alert");
    await user.click(screen.getByRole("button", { name: "Back to migrations" }));

    expect(await screen.findByText(/no cpanel migrations yet/i)).toBeInTheDocument();
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/cpanel-migrations$/);
  });

  it("puts a newly created job in the address", async () => {
    const user = userEvent.setup();
    const created = job({ source_kind: "upload", status: "pending", phase: "validating" });
    vi.mocked(cpanelMigrations.create).mockResolvedValue(created as never);
    mockGet.mockResolvedValue(created);
    renderPage();
    await waitFor(() => expect(screen.getByRole("button", { name: "New migration" })).toBeEnabled());

    await user.click(screen.getByRole("button", { name: "New migration" }));
    await user.click(screen.getByRole("button", { name: /upload an archive/i }));
    await user.click(screen.getByRole("button", { name: "Continue" }));

    expect(await screen.findByText("Migration progress")).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByTestId("address")).toHaveTextContent(`/cpanel-migrations?job=${JOB_ID}`),
    );
    // Back closes the job. It must not land in a blank wizard for a job that exists.
    mockList.mockResolvedValue([created]);
    await user.click(screen.getByRole("button", { name: "browser back" }));
    expect(await screen.findByRole("button", { name: "Open" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /connect to a cpanel host/i })).not.toBeInTheDocument();
  });

  // Leaving while an apply is still in flight: its answer arrives on the list.
  it("opens a job again after an answer arrives for the one just closed", async () => {
    const user = userEvent.setup();
    const waiting = job({ phase: "awaiting_review" });
    mockList.mockResolvedValue([waiting]);
    mockGet.mockResolvedValue(waiting);
    mockPlan.mockResolvedValue({ username: "bob", main_domain: "example.test" });
    let finishApply!: () => void;
    vi.mocked(cpanelMigrations.apply).mockImplementationOnce(
      () => new Promise<void>((resolve) => { finishApply = resolve; }) as never,
    );
    renderPage();

    await user.click(await screen.findByRole("button", { name: "Open" }));
    await user.click(await screen.findByRole("button", { name: "Create the account" }));
    await user.click(screen.getByRole("button", { name: "Back to migrations" }));
    expect(await screen.findByRole("button", { name: "Open" })).toBeInTheDocument();
    await act(async () => { finishApply(); });
    await waitFor(() => expect(mockGet).toHaveBeenCalledWith(JOB_ID));
    await act(async () => {});

    await user.click(screen.getByRole("button", { name: "Open" }));

    expect(await screen.findByText(/review bob at example\.test/i)).toBeInTheDocument();
    expect(screen.getByTestId("address")).toHaveTextContent(`/cpanel-migrations?job=${JOB_ID}`);
  });

  it("names a job's state in plain words", async () => {
    mockList.mockResolvedValue([
      job({ status: "pending", phase: "validating", started_at: undefined }),
    ]);
    renderPage();

    expect(await screen.findByText("Queued")).toBeInTheDocument();
    expect(screen.queryByText("pending")).not.toBeInTheDocument();
    expect(screen.getByText("Not started yet")).toBeInTheDocument();
  });
});
