import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const { api, toast } = vi.hoisted(() => ({
  api: { get: vi.fn(), create: vi.fn(), update: vi.fn() },
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("../../lib/api/admin", () => ({ plans: api }));
vi.mock("sonner", () => ({ toast }));

import { PlanFormPage } from "./PlanFormPage";

const plan = {
  name: "Gold", description: "", disk_space_mb: 2048, bandwidth_mb: 10240, max_domains: 3, max_subdomains: 5,
  max_email_accounts: 5, max_email_forwarders: 10, max_databases: 1, max_database_users: 1, is_default: false,
  dedicated_ip: false, cpu_limit: 800, pmem_mb: 6144, vmem_mb: 0, max_entry_procs: 40, nproc: 200, io_limit: 0,
  iops_limit: 1024, inodes_soft: 0, inodes_hard: 0, mysql_cpu_limit: 0, mysql_io_limit: 0,
};

beforeEach(() => {
  for (const fn of [...Object.values(api), ...Object.values(toast)]) fn.mockReset();
  api.get.mockResolvedValue({ data: plan });
});

function renderEdit() {
  return render(
    <MemoryRouter initialEntries={["/plans/p1"]}>
      <Routes>
        <Route path="/plans/:id" element={<PlanFormPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("PlanFormPage limits", () => {
  it("says what 0 means for the plan limits and for Redis", () => {
    render(<MemoryRouter><PlanFormPage /></MemoryRouter>);

    expect(screen.getByText("0 means unlimited, except Redis max memory, where 0 turns Redis off.")).toBeInTheDocument();
    expect(screen.getByText("0 turns Redis off for accounts on this plan.")).toBeInTheDocument();
  });

  it("names every limit field and the back button", () => {
    render(<MemoryRouter><PlanFormPage /></MemoryRouter>);

    expect(screen.getByLabelText("Max parked domains")).toHaveAttribute("type", "number");
    const fields = screen.getAllByRole("spinbutton");
    expect(fields).toHaveLength(26);
    for (const field of fields) expect(field).toHaveAccessibleName();
    expect(screen.getByRole("button", { name: "Back to plans" })).toBeInTheDocument();
  });

  it("sends the edited limit with the plan", async () => {
    api.update.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderEdit();

    const domains = await screen.findByLabelText("Max domains");
    expect(domains).toHaveValue(3);
    await user.clear(domains);
    await user.type(domains, "7");
    await user.click(screen.getByRole("button", { name: "Update plan" }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith("p1", expect.objectContaining({ max_domains: 7, disk_space_mb: 2048 })));
  });
});

describe("PlanFormPage loading and saving", () => {
  it("shows an error with a retry when the plan cannot be loaded", async () => {
    api.get.mockRejectedValueOnce(new Error("Plan not found"));
    const user = userEvent.setup();
    renderEdit();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Plan not found");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Update plan" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back to plans" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("Name")).toHaveValue("Gold");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("reports a failed save in a toast and in the form", async () => {
    api.create.mockRejectedValue(new Error("Plan name is required"));
    const user = userEvent.setup();
    render(<MemoryRouter><PlanFormPage /></MemoryRouter>);

    await user.type(screen.getByLabelText("Name"), "Gold");
    await user.click(screen.getByRole("button", { name: "Create plan" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Plan name is required"));
    expect(screen.getByRole("alert")).toHaveTextContent("Plan name is required");
  });
});

describe("PlanFormPage wording", () => {
  it("calls a mailbox a mailbox and says what failed", () => {
    render(<MemoryRouter><PlanFormPage /></MemoryRouter>);

    expect(screen.getByLabelText("Max mailboxes")).toBeInTheDocument();
    expect(screen.queryByLabelText("Max Email Accounts")).not.toBeInTheDocument();
    expect(i18n.t("planForm.saveFailed")).toBe("Could not save the plan");
  });
});

describe("PlanFormPage loading and language", () => {
  it("shows the page loader while the plan loads", () => {
    api.get.mockReturnValue(new Promise(() => {}));
    renderEdit();

    expect(within(screen.getByRole("status")).getByText("Loading...")).toHaveClass("sr-only");
  });

  it("is fully translated into Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderEdit();

      expect(await screen.findByLabelText("Memorie maximă Redis (MB)")).toBeInTheDocument();
      expect(screen.getByLabelText("Limită CPU (%)")).toHaveValue(800);
      expect(screen.getByRole("switch", { name: "Restaurare de către client" })).toBeInTheDocument();
      expect(screen.getByRole("switch", { name: "Adresă IP dedicată" })).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Setări LVE" })).toBeInTheDocument();
      expect(screen.getByLabelText("Spațiu pe disc (MB)")).toBeInTheDocument();
      expect(screen.getByLabelText("Număr maxim de cutii poștale")).toBeInTheDocument();
      expect(screen.getByText("0 dezactivează Redis pentru conturile de pe acest plan.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Actualizați planul" })).toBeInTheDocument();
      expect(screen.getByText("Permite clienților de pe acest plan să își restaureze singuri backup-urile.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Înapoi la planuri" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("PlanFormPage history jump", () => {
  it("opens an empty form when the address changes from a plan to a new plan", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={["/plans/p1"]}>
        <Link to="/plans/new">jump to new</Link>
        <Routes>
          <Route path="/plans/new" element={<PlanFormPage />} />
          <Route path="/plans/:id" element={<PlanFormPage />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue("Gold"));

    await user.click(screen.getByRole("link", { name: "jump to new" }));

    expect(await screen.findByRole("heading", { name: "Create plan" })).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveValue("");
  });
});

it("creates a static plan with only disk, bandwidth and site limits", async () => {
  const user = userEvent.setup();
  api.create.mockResolvedValue({ data: {} });
  render(<MemoryRouter><PlanFormPage /></MemoryRouter>);
  await user.click(screen.getByRole("radio", { name: "Static" }));
  expect(screen.getAllByRole("spinbutton")).toHaveLength(3);
  expect(screen.queryByText(/Redis/)).not.toBeInTheDocument();
  await user.type(screen.getByLabelText(i18n.t("planForm.name")), "Sites");
  await user.click(screen.getByRole("button", { name: "Create plan" }));
  expect(api.create).toHaveBeenCalledWith(expect.objectContaining({ kind: "static", max_domains: 1 }));
  expect(api.create.mock.calls[0][0]).not.toHaveProperty("max_databases");
});
