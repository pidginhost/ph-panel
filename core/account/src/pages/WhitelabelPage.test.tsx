/**
 * WhitelabelPage load failure.
 *
 * Saving sends the whole form, so a failed load must not leave an empty form
 * whose save would wipe the stored branding.
 */

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const api = vi.hoisted(() => ({ getOwn: vi.fn(), update: vi.fn(), fetchEffective: vi.fn() }));
const store = vi.hoisted(() => ({ settings: null as { id?: string } | null }));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("@phpanel/core-shared/lib/api/whitelabel", () => ({
  whitelabel: { getOwn: api.getOwn, update: api.update },
}));
vi.mock("@phpanel/core-shared/stores/whitelabel.store", () => ({
  useWhitelabelStore: (select: (s: { fetchEffective: () => Promise<void>; settings: { id?: string } | null }) => unknown) =>
    select({ fetchEffective: api.fetchEffective, settings: store.settings }),
}));
vi.mock("sonner", () => ({ toast }));

import { WhitelabelPage } from "./WhitelabelPage";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

describe("WhitelabelPage", () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    api.fetchEffective.mockResolvedValue(undefined);
    store.settings = null;
    toast.success.mockReset();
    toast.error.mockReset();
  });

  it("shows a failed load instead of an empty form", async () => {
    const user = userEvent.setup();
    const stored = {
      brand_name: "Acme Hosting", logo_url: "", primary_color: "#112233", contact_email: "help@acme.test",
      contact_phone: "", contact_url: "", client_url_path: "",
    };
    api.getOwn.mockRejectedValueOnce(new Error("Request failed (HTTP 502)")).mockResolvedValueOnce(stored);
    api.update.mockResolvedValue(stored);
    render(<WhitelabelPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load the whitelabel settings: Request failed (HTTP 502)",
    );
    expect(screen.queryByRole("button", { name: /save/i })).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /save/i }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith(stored));
  });

  it("shows a loader while the settings load", async () => {
    let finish!: () => void;
    api.getOwn.mockImplementationOnce(() => new Promise((resolve) => {
      finish = () => resolve({ id: "mine", brand_name: "Acme Hosting" });
    }));
    render(<WhitelabelPage />);

    expect(screen.getByRole("status")).toBeInTheDocument();
    finish();
    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("translates the preview texts", async () => {
    api.getOwn.mockResolvedValue({ id: "mine", brand_name: "Acme Hosting", logo_url: "https://acme.test/logo.png" });
    await i18n.changeLanguage("ro");
    try {
      render(<WhitelabelPage />);

      expect(await screen.findByRole("img", { name: "Previzualizare logo" })).toBeInTheDocument();
      expect(screen.getByText("Previzualizare")).toBeInTheDocument();
      expect(screen.getByPlaceholderText("Găzduire Exemplu")).toBeInTheDocument();
      expect(screen.getByPlaceholderText("+40 21 123 4567")).toBeInTheDocument();
      expect(screen.queryByPlaceholderText("My Hosting")).not.toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Setări whitelabel" })).toBeInTheDocument();
      expect(screen.getByText("Personalizați aspectul brandului pentru clienții dumneavoastră")).toBeInTheDocument();
      for (const name of ["Numele brandului", "URL-ul logoului", "Email de suport", "Număr de telefon", "Adresa site-ului web"]) {
        expect(screen.getByLabelText(name)).toBeInTheDocument();
      }
      expect(screen.getAllByLabelText("Culoare principală")).toHaveLength(2);
      expect(screen.getByText("Portalul clienților")).toBeInTheDocument();
      expect(screen.getByText(/văd brandul dumneavoastră pe pagina de autentificare/)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Salvați" })).toBeInTheDocument();
      // The host name placeholder is an example value, not a key.
      expect(rawKeys(["panel.reseller.com"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("lets the reseller set the address that shows their branding", async () => {
    const user = userEvent.setup();
    api.getOwn.mockResolvedValue({ id: "mine", brand_name: "Acme Hosting", client_url_path: "/client" });
    api.update.mockImplementation(async (data: unknown) => data);
    render(<WhitelabelPage />);

    const hostname = await screen.findByLabelText("Client hostname");
    expect(screen.queryByText("Client URL Path")).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue("/client")).not.toBeInTheDocument();
    await user.type(hostname, "brand.example.test");
    await user.click(screen.getByRole("button", { name: /save/i }));

    await waitFor(() => expect(api.update).toHaveBeenCalledWith(
      expect.objectContaining({ brand_name: "Acme Hosting", client_hostname: "brand.example.test" }),
    ));
  });

  it("says when the plan does not include custom branding", async () => {
    store.settings = { id: "owner" };
    api.getOwn.mockResolvedValue({ id: "mine", brand_name: "Acme Hosting" });
    render(<WhitelabelPage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Your plan does not include custom branding");
  });

  it.each([
    ["the reseller's own branding is in effect", { id: "mine" }, { id: "mine" }],
    ["nothing has been saved yet", { id: "00000000-0000-0000-0000-000000000000" }, { id: "owner" }],
    ["the branding in effect is not known", { id: "mine" }, null],
  ])("shows no plan notice when %s", async (_name, own, effective) => {
    store.settings = effective;
    api.getOwn.mockResolvedValue({ ...own, brand_name: "Acme Hosting" });
    render(<WhitelabelPage />);

    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows a failed save without the error class name", async () => {
    const user = userEvent.setup();
    api.getOwn.mockResolvedValue({ id: "mine", brand_name: "Acme Hosting" });
    const err = new Error("taken");
    err.name = "ApiError";
    api.update.mockRejectedValue(err);
    render(<WhitelabelPage />);

    await user.click(await screen.findByRole("button", { name: /save/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("taken"));
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("ties every label to its field", async () => {
    api.getOwn.mockResolvedValue({
      id: "mine", brand_name: "Acme Hosting", logo_url: "https://acme.test/logo.png", primary_color: "#112233",
      contact_email: "help@acme.test", contact_phone: "0700", contact_url: "https://acme.test",
    });
    render(<WhitelabelPage />);

    expect(await screen.findByLabelText("Brand name")).toHaveValue("Acme Hosting");
    expect(screen.getByLabelText("Logo URL")).toHaveValue("https://acme.test/logo.png");
    expect(screen.getByLabelText("Support email")).toHaveValue("help@acme.test");
    expect(screen.getByLabelText("Phone number")).toHaveValue("0700");
    expect(screen.getByLabelText("Website URL")).toHaveValue("https://acme.test");
    // The colour picker and its hex field are two controls for one value.
    expect(screen.getAllByLabelText("Primary color").map((el) => (el as HTMLInputElement).value))
      .toEqual(["#112233", "#112233"]);
  });
});

describe("WhitelabelPage in Romanian", () => {
  it("translates the failed load and the plan notice", async () => {
    api.fetchEffective.mockResolvedValue(undefined);
    store.settings = { id: "owner" };
    api.getOwn.mockReset().mockRejectedValueOnce(new Error("")).mockResolvedValueOnce({ id: "mine", brand_name: "Acme Hosting" });
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      render(<WhitelabelPage />);

      expect(await screen.findByRole("alert")).toHaveTextContent("Setările whitelabel nu au putut fi încărcate");
      await user.click(screen.getByRole("button", { name: "Reîncercați" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(/^Planul dumneavoastră nu include branding personalizat\./);
    } finally {
      await i18n.changeLanguage("en");
      store.settings = null;
    }
  });
});

it("isolates the saved logo and hides a stale preview while editing", async () => {
  const user = userEvent.setup();
  const preview = "/api/branding/logo/7e284c82-d1ef-4dbc-8031-20affa84de5f/" + "a".repeat(64);
  api.getOwn.mockResolvedValue({ logo_url: "https://cdn.example/brand.svg", logo_preview: preview });
  const { container } = render(<WhitelabelPage />);
  const field = await screen.findByDisplayValue("https://cdn.example/brand.svg");
  const frame = container.querySelector("iframe");
  expect(frame).toHaveAttribute("src", preview);
  expect(frame).toHaveAttribute("sandbox", "");
  expect(frame).toHaveAttribute("loading", "lazy");
  expect(frame).toHaveAttribute("referrerpolicy", "no-referrer");
  await user.clear(field);
  await user.type(field, "https://other.example/new.svg");
  expect(container.querySelector("iframe")).toBeNull();
  expect(container.querySelector("img")).toBeNull();
});
