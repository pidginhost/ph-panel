import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes } from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  getReseller: vi.fn(),
  listResellers: vi.fn(),
  updateReseller: vi.fn(),
  createReseller: vi.fn(),
  getWhitelabel: vi.fn(),
  updateWhitelabel: vi.fn(),
  listPlans: vi.fn(),
  listNodes: vi.fn(),
  toastError: vi.fn(),
  toastSuccess: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  resellers: {
    get: api.getReseller,
    list: api.listResellers,
    update: api.updateReseller,
    create: api.createReseller,
    getWhitelabel: api.getWhitelabel,
    updateWhitelabel: api.updateWhitelabel,
  },
  plans: { list: api.listPlans },
  nodes: { list: api.listNodes },
}));

vi.mock("sonner", () => ({
  toast: { error: api.toastError, success: api.toastSuccess },
}));

import { ResellerFormPage } from "./ResellerFormPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderEdit() {
  return render(
    <MemoryRouter initialEntries={["/resellers/r1"]}>
      <Routes>
        <Route path="/resellers/:id" element={<ResellerFormPage />} />
        <Route path="/resellers" element={<div>Resellers</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

function renderCreate() {
  return render(
    <MemoryRouter initialEntries={["/resellers/new"]}>
      <Routes>
        <Route path="/resellers/new" element={<ResellerFormPage />} />
        <Route path="/resellers" element={<div>Resellers list</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  for (const fn of Object.values(api)) fn.mockReset();
  api.listResellers.mockResolvedValue({ data: [] });
  api.updateReseller.mockResolvedValue({ data: {} });
  api.getReseller.mockResolvedValue({
    data: { username: "res", email: "res@example.test", display_name: "Res", plan_id: "", allowed_node_ids: [] },
  });
  api.getWhitelabel.mockResolvedValue({ data: { client_hostname: "" } });
  api.listPlans.mockResolvedValue({ data: [] });
  api.listNodes.mockResolvedValue({ data: [] });
});

describe("ResellerFormPage whitelabel", () => {
  it("shows why the panel refused a client hostname", async () => {
    api.updateWhitelabel.mockRejectedValue(new Error("Another owner already uses this client hostname"));
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={["/resellers/r1"]}>
        <Routes>
          <Route path="/resellers/:id" element={<ResellerFormPage />} />
        </Routes>
      </MemoryRouter>,
    );

    await user.type(await screen.findByLabelText("Client hostname"), "brand.example.test");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(api.toastError).toHaveBeenCalledWith("Another owner already uses this client hostname"),
    );
    expect(api.updateWhitelabel).toHaveBeenCalledWith("r1", expect.objectContaining({ client_hostname: "brand.example.test" }));
  });
});

describe("ResellerFormPage plan and nodes", () => {
  it("offers plans the operator created and hides plans that belong to a reseller", async () => {
    api.listResellers.mockResolvedValue({ data: [{ id: "r2", username: "other" }] });
    api.listPlans.mockResolvedValue({
      data: [
        { id: "p2", name: "Gold", disk_space_mb: 20, max_domains: 5, created_by: "owner-id" },
        { id: "p3", name: "Reseller plan", disk_space_mb: 30, max_domains: 1, created_by: "r2" },
      ],
    });
    const user = userEvent.setup();
    renderEdit();

    await screen.findByRole("button", { name: "Update reseller" });
    await user.click(screen.getByRole("combobox"));
    expect(await screen.findByRole("option", { name: "Gold (20 MB / 5 domains)" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /Reseller plan/ })).not.toBeInTheDocument();
  });

  it("does not offer DNS-only nodes and stops sending one the reseller already lists", async () => {
    api.getReseller.mockResolvedValue({
      data: { username: "res", email: "res@example.test", display_name: "Res", plan_id: "p1", allowed_node_ids: ["n1", "n2"] },
    });
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10, max_domains: 1 }] });
    api.listNodes.mockResolvedValue({
      data: [
        { id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting" },
        { id: "n2", name: "ns2", hostname: "ns2.example.test", node_type: "dns_only" },
      ],
    });
    const user = userEvent.setup();
    renderEdit();

    expect(await screen.findByText("web1")).toBeInTheDocument();
    expect(screen.queryByText("ns2")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Update reseller" }));
    await waitFor(() =>
      expect(api.updateReseller).toHaveBeenCalledWith("r1", expect.objectContaining({ allowed_node_ids: ["n1"] })),
    );
  });
});

describe("ResellerFormPage details", () => {
  describe("new password", () => {
    beforeEach(() => {
      api.getReseller.mockResolvedValue({
        data: { username: "res", email: "res@example.test", display_name: "Res", plan_id: "p1", allowed_node_ids: [] },
      });
      api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10, max_domains: 1 }] });
    });

    it("keeps the password when the field is left empty", async () => {
      const user = userEvent.setup();
      renderEdit();

      const field = await screen.findByLabelText("New password (leave blank to keep)");
      expect(field).not.toBeRequired();
      expect(field).toHaveAttribute("autocomplete", "new-password");
      await user.click(screen.getByRole("button", { name: "Update reseller" }));

      await waitFor(() => expect(api.updateReseller).toHaveBeenCalledTimes(1));
      expect(api.updateReseller.mock.calls[0][1]).not.toHaveProperty("password");
    });

    it("sends a new password, says it signs the reseller out and clears the field", async () => {
      const user = userEvent.setup();
      renderEdit();

      const field = await screen.findByLabelText("New password (leave blank to keep)");
      expect(screen.getByText("Saving a new password signs the reseller out everywhere.")).toBeInTheDocument();
      await user.type(field, "n3w-secret");
      await user.click(screen.getByRole("button", { name: "Update reseller" }));

      await waitFor(() => expect(api.updateReseller).toHaveBeenCalledWith("r1", expect.objectContaining({ password: "n3w-secret" })));
      await waitFor(() => expect(field).toHaveValue(""));
    });

    it("counts supplementary Unicode characters once in the password minimum", async () => {
      const user = userEvent.setup();
      renderEdit();
      const field = await screen.findByLabelText("New password (leave blank to keep)");
      await user.click(field);
      await user.paste("\u{1D400}".repeat(3));
      await user.click(screen.getByRole("button", { name: "Update reseller" }));
      expect(await screen.findByRole("alert")).toHaveTextContent("Use a password of at least 6 characters.");
      expect(api.updateReseller).not.toHaveBeenCalled();
    });

    it("refuses a password the server would reject, in plain words, before sending it", async () => {
      const user = userEvent.setup();
      renderEdit();

      const field = await screen.findByLabelText("New password (leave blank to keep)");
      await user.type(field, "short");
      await user.click(screen.getByRole("button", { name: "Update reseller" }));
      expect(await screen.findByRole("alert")).toHaveTextContent("Use a password of at least 6 characters.");

      await user.clear(field);
      // 37 two-byte letters are 74 bytes: over the 72 the server can store.
      await user.type(field, "ă".repeat(37));
      await user.click(screen.getByRole("button", { name: "Update reseller" }));
      await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(
        "This password is too long. Use at most 72 characters, fewer if it has accented letters or symbols.",
      ));
      expect(api.updateReseller).not.toHaveBeenCalled();
    });

    it("applies the same length rule when creating a reseller", async () => {
      const user = userEvent.setup();
      renderCreate();

      await user.type(await screen.findByLabelText("Username"), "newres");
      await user.type(screen.getByLabelText("Email"), "new@example.test");
      await user.type(screen.getByLabelText("Password"), "short");
      await user.click(screen.getByLabelText("Plan *"));
      await user.click(await screen.findByRole("option", { name: /Seeded/ }));
      await user.click(screen.getByRole("button", { name: "Create reseller" }));

      expect(await screen.findByRole("alert")).toHaveTextContent("Use a password of at least 6 characters.");
      expect(api.createReseller).not.toHaveBeenCalled();
    });

    it("has Romanian wording for the hint and both refusals", async () => {
      await i18n.changeLanguage("ro");
      try {
        const user = userEvent.setup();
        renderEdit();

        const field = await screen.findByLabelText("Parolă nouă (lăsați gol pentru a o păstra)");
        expect(screen.getByText("Salvarea unei parole noi deconectează resellerul de peste tot.")).toBeInTheDocument();
        await user.type(field, "scurt");
        await user.click(screen.getByRole("button", { name: "Actualizați resellerul" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("Folosiți o parolă de cel puțin 6 caractere.");
        expect(i18n.t("resellerForm.passwordTooLong")).toBe(
          "Parola este prea lungă. Folosiți cel mult 72 de caractere, mai puține dacă are diacritice sau simboluri.",
        );
      } finally {
        await i18n.changeLanguage("en");
      }
    });
  });

  it("still asks for a password when creating a reseller", async () => {
    renderCreate();

    expect(await screen.findByLabelText("Password")).toBeRequired();
  });

  it("stays on the page after an update so whitelabel edits are not lost", async () => {
    api.getReseller.mockResolvedValue({
      data: { username: "res", email: "res@example.test", display_name: "Res", plan_id: "p1", allowed_node_ids: [] },
    });
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10, max_domains: 1 }] });
    const user = userEvent.setup();
    renderEdit();

    await user.type(await screen.findByLabelText("Brand name"), "Acme Hosting");
    await user.click(screen.getByRole("button", { name: "Update reseller" }));

    await waitFor(() => expect(api.toastSuccess).toHaveBeenCalledWith("Reseller updated"));
    expect(screen.getByLabelText("Brand name")).toHaveValue("Acme Hosting");
    expect(screen.queryByText("Resellers")).not.toBeInTheDocument();
  });

  it("reports a failed save in a toast and in the form", async () => {
    api.getReseller.mockResolvedValue({
      data: { username: "res", email: "res@example.test", display_name: "Res", plan_id: "p1", allowed_node_ids: [] },
    });
    api.listPlans.mockResolvedValue({ data: [{ id: "p1", name: "Seeded", disk_space_mb: 10, max_domains: 1 }] });
    api.updateReseller.mockRejectedValue(new Error("Email already in use"));
    const user = userEvent.setup();
    renderEdit();

    await user.click(await screen.findByRole("button", { name: "Update reseller" }));

    await waitFor(() => expect(api.toastError).toHaveBeenCalledWith("Email already in use"));
    expect(screen.getByRole("alert")).toHaveTextContent("Email already in use");
  });

  it("names the back button and ties the plan label to its picker", async () => {
    renderEdit();

    expect(await screen.findByRole("button", { name: "Back to resellers" })).toBeInTheDocument();
    expect(screen.getByLabelText("Plan *")).toHaveAttribute("role", "combobox");
  });
});

describe("ResellerFormPage loading", () => {
  it.each([
    ["the reseller", () => api.getReseller.mockRejectedValueOnce(new Error("Reseller not found"))],
    ["the whitelabel settings", () => api.getWhitelabel.mockRejectedValueOnce(new Error("Reseller not found"))],
  ])("shows an error with a retry when %s cannot be loaded", async (_what, fail) => {
    fail();
    const user = userEvent.setup();
    renderEdit();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Reseller not found");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Update reseller" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back to resellers" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("button", { name: "Update reseller" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("offers plans and nodes from later pages", async () => {
    api.listPlans
      .mockResolvedValueOnce({ data: [{ id: "p1", name: "First", disk_space_mb: 10, max_domains: 1 }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: "p2", name: "Later", disk_space_mb: 20, max_domains: 2 }], meta: { page: 2, per_page: 1, total: 2 } });
    api.listNodes
      .mockResolvedValueOnce({ data: [{ id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting" }], meta: { page: 1, per_page: 1, total: 2 } })
      .mockResolvedValueOnce({ data: [{ id: "n2", name: "web2", hostname: "web2.example.test", node_type: "hosting" }], meta: { page: 2, per_page: 1, total: 2 } });
    const user = userEvent.setup();
    renderEdit();

    expect(await screen.findByText("web2")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox"));
    expect(await screen.findByRole("option", { name: "Later (20 MB / 2 domains)" })).toBeInTheDocument();
  });
});

describe("ResellerFormPage wording", () => {
  it("is fully translated into Romanian", async () => {
    api.getWhitelabel.mockResolvedValue({ data: { client_hostname: "", brand_name: "Brand" } });
    api.listNodes.mockResolvedValue({ data: [{ id: "n1", name: "web1", hostname: "web1.example.test", node_type: "hosting" }] });
    await i18n.changeLanguage("ro");
    try {
      renderEdit();

      expect(await screen.findByRole("heading", { name: "Editați resellerul" })).toBeInTheDocument();
      expect(screen.getByLabelText("Nume afișat")).toHaveValue("Res");
      expect(screen.getByText("Noduri permise")).toBeInTheDocument();
      expect(screen.getByText(/Dacă nu alegeți niciunul, resellerul poate crea conturi pe orice nod disponibil\./)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Actualizați resellerul" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Înapoi la reselleri" })).toBeInTheDocument();
      expect(screen.getByLabelText("Numele brandului")).toHaveValue("Brand");
      expect(screen.getByLabelText("Email de suport")).toBeInTheDocument();
      // The host names are sample values and real data, not keys.
      expect(rawKeys(["panel.reseller.com", "web1.example.test"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the create form into Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderCreate();

      expect(await screen.findByRole("heading", { name: "Creați resellerul" })).toBeInTheDocument();
      expect(screen.getByLabelText("Parolă")).toBeInTheDocument();
      expect(screen.getByLabelText("Plan *")).toHaveTextContent("Alegeți un plan...");
      expect(screen.getByText("Niciun nod configurat încă")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("writes its labels in sentence case and calls the readers customers", async () => {
    renderEdit();

    expect(await screen.findByRole("heading", { name: "Edit reseller" })).toBeInTheDocument();
    expect(screen.getByText("Reseller details")).toBeInTheDocument();
    expect(screen.getByLabelText("Display name")).toBeInTheDocument();
    expect(screen.getByText("Customers who open the panel at this hostname see this reseller's branding.")).toBeInTheDocument();
    expect(i18n.t("resellerForm.saveFailed")).toBe("Could not save the reseller");
    expect(i18n.t("resellerForm.whitelabelFailed")).toBe("Could not save the whitelabel settings");
  });
});

describe("ResellerFormPage loading and plan wording", () => {
  it("shows the page loader while the form loads", () => {
    api.listPlans.mockReturnValue(new Promise(() => {}));
    renderEdit();

    expect(within(screen.getByRole("status")).getByText("Loading...")).toHaveClass("sr-only");
  });

  it("describes each plan with its size and a domain count in words", async () => {
    api.listPlans.mockResolvedValue({
      data: [
        { id: "p1", name: "Solo", disk_space_mb: 2048, max_domains: 1 },
        { id: "p2", name: "Team", disk_space_mb: 512, max_domains: 25 },
      ],
    });
    const user = userEvent.setup();
    renderEdit();

    await screen.findByRole("button", { name: "Update reseller" });
    await user.click(screen.getByRole("combobox"));
    expect(await screen.findByRole("option", { name: "Solo (2 GB / 1 domain)" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Team (512 MB / 25 domains)" })).toBeInTheDocument();
  });

  it("describes each plan in Romanian", async () => {
    api.listPlans.mockResolvedValue({
      data: [
        { id: "p1", name: "Solo", disk_space_mb: 2048, max_domains: 1 },
        { id: "p2", name: "Trio", disk_space_mb: 512, max_domains: 3 },
        { id: "p3", name: "Team", disk_space_mb: 512, max_domains: 25 },
      ],
    });
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderEdit();

      await user.click(await screen.findByRole("combobox"));
      expect(await screen.findByRole("option", { name: "Solo (2 GB / 1 domeniu)" })).toBeInTheDocument();
      expect(screen.getByRole("option", { name: "Trio (512 MB / 3 domenii)" })).toBeInTheDocument();
      expect(screen.getByRole("option", { name: "Team (512 MB / 25 de domenii)" })).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("ResellerFormPage history jump", () => {
  it("opens an empty form when the address changes from a reseller to a new reseller", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter initialEntries={["/resellers/r1"]}>
        <Link to="/resellers/new">jump to new</Link>
        <Routes>
          <Route path="/resellers/new" element={<ResellerFormPage />} />
          <Route path="/resellers/:id" element={<ResellerFormPage />} />
        </Routes>
      </MemoryRouter>,
    );
    await waitFor(() => expect(screen.getByLabelText("Display name")).toHaveValue("Res"));

    await user.click(screen.getByRole("link", { name: "jump to new" }));

    expect(await screen.findByRole("heading", { name: "Create reseller" })).toBeInTheDocument();
    expect(screen.getByLabelText("Display name")).toHaveValue("");
  });
});
