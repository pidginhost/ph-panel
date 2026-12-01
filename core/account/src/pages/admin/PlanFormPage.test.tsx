/**
 * Reseller plan form.
 */

import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";

vi.mock("../../lib/api/reseller", () => ({ plans: { get: vi.fn(), create: vi.fn(), update: vi.fn() } }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { PlanFormPage } from "./PlanFormPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { plans } from "../../lib/api/reseller";

const api = vi.mocked(plans);

function renderForm(path = "/plans/new") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Link to="/plans/new">jump to new</Link>
      <TooltipProvider>
        <Routes>
          <Route path="/plans/new" element={<PlanFormPage />} />
          <Route path="/plans/:id" element={<PlanFormPage />} />
          <Route path="/plans" element={<div>Plan list</div>} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset();
});

describe("reseller plan form", () => {
  it("names the back button", async () => {
    const user = userEvent.setup();
    renderForm();

    await user.click(screen.getByRole("button", { name: "Back to plans" }));

    expect(await screen.findByText("Plan list")).toBeInTheDocument();
  });

  // The reseller API has no apps_enabled field, so the switch saved nothing.
  it("offers no self-service restore switch and sends no apps_enabled", async () => {
    const user = userEvent.setup();
    api.create.mockResolvedValue({ data: undefined });
    renderForm();

    expect(screen.queryByRole("switch", { name: /restore/i })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Name"), "Starter");
    await user.click(screen.getByRole("button", { name: "Create plan" }));

    await waitFor(() => expect(api.create).toHaveBeenCalledTimes(1));
    expect(api.create.mock.calls[0][0]).toMatchObject({ name: "Starter", max_databases: 1 });
    expect(api.create.mock.calls[0][0]).not.toHaveProperty("apps_enabled");
  });

  it("shows a failed plan load with a retry and a way back", async () => {
    const user = userEvent.setup();
    api.get.mockRejectedValueOnce(new Error("Plan not found"))
      .mockResolvedValueOnce({ data: { name: "Starter", max_databases: 7 } as never });
    renderForm("/plans/p1");

    expect(await screen.findByRole("alert")).toHaveTextContent("Plan not found");
    expect(screen.getByRole("button", { name: "Back to plans" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Update plan" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByLabelText("Max databases")).toHaveValue(7);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(api.get.mock.calls).toEqual([["p1"], ["p1"]]);
  });

  it("ties every limit label to its field", () => {
    renderForm();

    expect(screen.getByLabelText("Max databases")).toHaveValue(1);
    expect(screen.getByLabelText("Disk space (MB)")).toHaveValue(1024);
    expect(screen.getByLabelText("IOPS limit")).toHaveValue(1024);
    expect(screen.getAllByRole("spinbutton")).toHaveLength(25);
    for (const field of screen.getAllByRole("spinbutton")) expect(field).toHaveAccessibleName();
  });

  it("says before the first limit what 0 means and that a capped field needs 1 or more", () => {
    renderForm();

    const hint = screen.getByText("0 means unlimited. Where your own plan has a limit, enter a value from 1 up to that limit.");
    const disk = screen.getByLabelText("Disk space (MB)");
    expect(hint.compareDocumentPosition(disk) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("shows a loader while the plan loads", async () => {
    let finish!: () => void;
    api.get.mockImplementationOnce(() => new Promise((resolve) => {
      finish = () => resolve({ data: { name: "Starter", max_databases: 7 } as never });
    }));
    renderForm("/plans/p1");

    expect(screen.getByRole("status")).toBeInTheDocument();
    await act(async () => { finish(); });
    expect(await screen.findByLabelText("Max databases")).toHaveValue(7);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("has Romanian names for the process limits", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderForm();

      expect(screen.getByRole("heading", { name: "Setări LVE" })).toBeInTheDocument();
      for (const name of [
        "Limită CPU (%)", "Memorie fizică (MB)", "Memorie virtuală (MB)", "Număr maxim de procese de intrare", "Număr maxim de procese (nproc)",
        "Limită I/O (KB/s)", "Limită IOPS", "Limită soft de inoduri", "Limită hard de inoduri", "Limită CPU MySQL", "Limită I/O MySQL",
      ]) expect(screen.getByLabelText(name)).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("is translated to Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderForm();

      expect(screen.getByRole("heading", { name: "Creați planul" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Înapoi la planuri" })).toBeInTheDocument();
      expect(screen.getByText("Detaliile planului")).toBeInTheDocument();
      expect(screen.getByText("0 înseamnă nelimitat. Acolo unde planul dumneavoastră are o limită, introduceți o valoare între 1 și acea limită.")).toBeInTheDocument();
      for (const name of [
        "Nume", "Descriere", "Spațiu pe disc (MB)", "Trafic (MB)", "Memorie (MB)", "Nuclee CPU", "Număr maxim de domenii",
        "Număr maxim de subdomenii", "Număr maxim de domenii parcate", "Număr maxim de cutii poștale",
        "Număr maxim de redirecționări de email", "Număr maxim de liste de email", "Cotă implicită pe cutie poștală (MB)",
        "Emailuri trimise pe oră", "Număr maxim de baze de date", "Număr maxim de utilizatori de baze de date", "Plan implicit",
      ]) expect(screen.getByLabelText(name)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Anulați" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Creați planul" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("reseller plan form history jump", () => {
  it("opens an empty form when the address changes from a plan to a new plan", async () => {
    const user = userEvent.setup();
    api.get.mockResolvedValue({ data: { id: "p1", name: "Gold", max_databases: 7 } } as never);
    renderForm("/plans/p1");
    await waitFor(() => expect(screen.getByLabelText("Name")).toHaveValue("Gold"));

    await user.click(screen.getByRole("link", { name: "jump to new" }));

    expect(await screen.findByRole("heading", { name: "Create plan" })).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveValue("");
  });
});
