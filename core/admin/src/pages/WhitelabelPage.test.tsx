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
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("sonner", () => ({ toast }));

vi.mock("@phpanel/core-shared/lib/api/whitelabel", () => ({
  whitelabel: { getOwn: api.getOwn, update: api.update },
}));
vi.mock("@phpanel/core-shared/stores/whitelabel.store", () => ({
  useWhitelabelStore: (select: (s: { fetchEffective: () => Promise<void> }) => unknown) =>
    select({ fetchEffective: api.fetchEffective }),
}));

import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { WhitelabelPage } from "./WhitelabelPage";

const stored = {
  brand_name: "Acme Hosting", logo_url: "", primary_color: "#112233", contact_email: "help@acme.test",
  contact_phone: "", contact_url: "", client_url_path: "",
};

describe("WhitelabelPage", () => {
  beforeEach(() => {
    for (const fn of Object.values(api)) fn.mockReset();
    toast.success.mockReset();
    toast.error.mockReset();
    api.fetchEffective.mockResolvedValue(undefined);
  });

  it("shows a failed load instead of an empty form", async () => {
    const user = userEvent.setup();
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

  it("does not offer the client URL path, which nothing reads", async () => {
    api.getOwn.mockResolvedValue({ ...stored, client_url_path: "/client" });
    api.update.mockResolvedValue(stored);
    const user = userEvent.setup();
    render(<WhitelabelPage />);

    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    expect(screen.queryByText("Client URL Path")).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue("/client")).not.toBeInTheDocument();

    // The stored value still round-trips, so a save does not clear it.
    await user.click(screen.getByRole("button", { name: /save/i }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith({ ...stored, client_url_path: "/client" }));
  });

  async function renderLoaded() {
    api.getOwn.mockResolvedValue(stored);
    api.update.mockResolvedValue(stored);
    const user = userEvent.setup();
    render(<WhitelabelPage />);
    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    return user;
  }

  it("ties every field to its label", async () => {
    await renderLoaded();

    expect(screen.getByLabelText("Brand name")).toHaveValue("Acme Hosting");
    expect(screen.getByLabelText("Logo URL")).toHaveValue("");
    expect(screen.getByRole("textbox", { name: "Primary color" })).toHaveValue("#112233");
    expect(screen.getByLabelText("Support email")).toHaveValue("help@acme.test");
    expect(screen.getByLabelText("Phone number")).toHaveValue("");
    expect(screen.getByLabelText("Website URL")).toHaveValue("");
    // The swatch next to the hex field has a name of its own.
    const named = screen.getAllByLabelText("Primary color");
    expect(named.some((el) => el.getAttribute("type") === "color")).toBe(true);
  });

  it("saves when Enter is pressed in a field", async () => {
    const user = await renderLoaded();

    await user.type(screen.getByLabelText("Brand name"), "{Enter}");

    await waitFor(() => expect(api.update).toHaveBeenCalledWith(stored));
    expect(toast.success).toHaveBeenCalledWith("Whitelabel settings saved");
  });

  it("lets the colour field be emptied to type a new value", async () => {
    const user = await renderLoaded();
    const color = screen.getByRole("textbox", { name: "Primary color" });

    await user.clear(color);
    expect(color).toHaveValue("");

    await user.type(color, "#0a0B0c");
    expect(color).toHaveValue("#0a0B0c");
    await user.click(screen.getByRole("button", { name: /save/i }));
    await waitFor(() => expect(api.update).toHaveBeenCalledWith({ ...stored, primary_color: "#0a0B0c" }));
  });

  it("does not save a colour that is not a full hex code", async () => {
    const user = await renderLoaded();
    const color = screen.getByRole("textbox", { name: "Primary color" });

    await user.clear(color);
    await user.type(color, "#12");
    await user.click(screen.getByRole("button", { name: /save/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Enter the color as # followed by six hex digits, such as #4F46E5, or leave it empty for the default.",
    );
    expect(color).toHaveAttribute("aria-invalid", "true");
    expect(api.update).not.toHaveBeenCalled();
  });

  it("reports a failed save with the server message alone", async () => {
    const user = await renderLoaded();
    api.update.mockRejectedValue(Object.assign(new Error("failed to save settings"), { name: "ApiError" }));

    await user.click(screen.getByRole("button", { name: /save/i }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("failed to save settings"));
  });

  it("announces that the settings are loading", async () => {
    let resolve: (value: unknown) => void = () => undefined;
    api.getOwn.mockReturnValue(new Promise((r) => { resolve = r; }));
    render(<WhitelabelPage />);

    expect(screen.getByRole("status")).toHaveTextContent("Loading...");
    resolve(stored);
    expect(await screen.findByDisplayValue("Acme Hosting")).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("shows the previews in Romanian", async () => {
    api.getOwn.mockResolvedValue({ ...stored, logo_url: "https://acme.test/logo.png" });
    await i18n.changeLanguage("ro");
    try {
      render(<WhitelabelPage />);

      expect(await screen.findByRole("img", { name: "Previzualizare logo" })).toBeInTheDocument();
      expect(screen.getByText("Previzualizare")).toBeInTheDocument();
      expect(screen.queryByText("Preview")).not.toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("addresses the operator politely in Romanian", async () => {
    api.getOwn.mockResolvedValue(stored);
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      render(<WhitelabelPage />);

      expect(
        await screen.findByText("Personalizați aspectul brandului pentru clienții dumneavoastră"),
      ).toBeInTheDocument();
      const color = screen.getByRole("textbox", { name: "Culoare principală" });
      await user.clear(color);
      await user.type(color, "#12");
      await user.click(screen.getByRole("button", { name: "Salvați" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Introduceți culoarea ca # urmat de șase cifre hexazecimale, de exemplu #4F46E5, sau lăsați câmpul gol pentru culoarea implicită.",
      );
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("reports a failed load in Romanian", async () => {
    api.getOwn.mockRejectedValue(new Error(""));
    await i18n.changeLanguage("ro");
    try {
      render(<WhitelabelPage />);

      expect(await screen.findByRole("alert")).toHaveTextContent("Setările whitelabel nu au putut fi încărcate");
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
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
