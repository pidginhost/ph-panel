import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router";

const api = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPut: vi.fn(),
  logout: vi.fn(),
}));

vi.mock("@phpanel/core-shared/lib/api/client", () => ({
  apiGet: api.apiGet,
  apiPut: api.apiPut,
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const auth = vi.hoisted(() => ({ role: "owner" }));

vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (s: { logout: () => Promise<void>; user: { role: string } }) => unknown) =>
    selector({ logout: api.logout, user: { role: auth.role } }),
}));

vi.mock("@phpanel/core-shared/components/TwoFactorSettings", () => ({
  TwoFactorSettings: () => null,
}));

vi.mock("../components/CAAIssuersCard", () => ({
  CAAIssuersCard: () => <div>caa issuers card</div>,
}));
vi.mock("../components/FleetNameserversCard", () => ({
  FleetNameserversCard: () => <div>fleet nameservers card</div>,
}));

import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { SettingsPage } from "./SettingsPage";

// jsdom lacks the pointer and scroll APIs a Radix select calls when it opens.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderSettings(path = "/settings") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <SettingsPage />
    </MemoryRouter>,
  );
}

describe("SettingsPage profile form", () => {
  beforeEach(() => {
    api.apiGet.mockReset();
    api.apiPut.mockReset();
    api.logout.mockReset();
    api.apiGet.mockImplementation((url: string) =>
      Promise.resolve(
        url === "/api/auth/me"
          ? { data: { username: "owner", email: "owner@example.test", display_name: "Owner" } }
          : { data: {} },
      ),
    );
    api.apiPut.mockResolvedValue({ data: {} });
    api.logout.mockResolvedValue(undefined);
  });

  async function renderProfileForm() {
    const user = userEvent.setup();
    renderSettings();
    expect(await screen.findByDisplayValue("owner@example.test")).toBeInTheDocument();
    return user;
  }

  it("sends the current password with a password change and signs out after it", async () => {
    const user = await renderProfileForm();

    await user.type(screen.getByLabelText("New password"), "new-secret");
    await user.type(screen.getByLabelText("Confirm new password"), "new-secret");
    await user.type(screen.getByLabelText("Current password"), "old-secret");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    await waitFor(() => expect(api.logout).toHaveBeenCalledTimes(1));
    expect(api.apiPut).toHaveBeenCalledWith("/api/auth/me", {
      display_name: "Owner",
      email: "owner@example.test",
      password: "new-secret",
      current_password: "old-secret",
    });
  });

  it("keeps the session and the typed password when the server refuses", async () => {
    api.apiPut.mockRejectedValue(new Error("Current password is incorrect"));
    const user = await renderProfileForm();

    await user.type(screen.getByLabelText("New password"), "new-secret");
    await user.type(screen.getByLabelText("Confirm new password"), "new-secret");
    await user.type(screen.getByLabelText("Current password"), "guess");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    expect(await screen.findAllByText("Current password is incorrect")).toHaveLength(1);
    expect(screen.getByRole("alert")).toHaveTextContent("Current password is incorrect");
    expect(api.logout).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Current password")).toHaveValue("guess");
  });

  it("shows a failed profile load instead of an empty form", async () => {
    api.apiGet.mockImplementation((url: string) =>
      url === "/api/auth/me" ? Promise.reject(new Error("Request failed (HTTP 502)")) : Promise.resolve({ data: {} }),
    );
    const user = userEvent.setup();
    renderSettings();

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load your profile: Request failed (HTTP 502)");
    expect(screen.queryByRole("button", { name: "Update profile" })).not.toBeInTheDocument();

    api.apiGet.mockResolvedValue({ data: { username: "owner", email: "owner@example.test", display_name: "Owner" } });
    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByDisplayValue("owner@example.test")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Update profile" })).toBeEnabled();
  });

  it("names the role in words, not as the stored value", async () => {
    api.apiGet.mockResolvedValue({ data: { username: "root", email: "owner@example.test", display_name: "Root", role: "owner" } });
    renderSettings();

    expect(await screen.findByText("Administrator")).toBeInTheDocument();
    expect(screen.queryByText("owner")).not.toBeInTheDocument();
  });

  it("keeps the profile form locked until the profile has loaded", async () => {
    api.apiGet.mockReturnValue(new Promise(() => {}));
    renderSettings();

    expect(await screen.findByRole("button", { name: "Update profile" })).toBeDisabled();
  });
});

describe("SettingsPage wording", () => {
  beforeEach(() => {
    api.apiGet.mockReset();
    api.apiPut.mockReset();
    api.apiGet.mockImplementation((url: string) =>
      Promise.resolve(
        url === "/api/auth/me"
          ? { data: { username: "owner", email: "owner@example.test", display_name: "Owner", role: "owner" } }
          : { data: { "ssl.acme.email": "ops@example.test" } },
      ),
    );
  });

  it("labels the profile in sentence case", async () => {
    renderSettings();

    expect(await screen.findByLabelText("Display name")).toHaveValue("Owner");
    expect(screen.getByText("Account details")).toBeInTheDocument();
    expect(screen.getByText("Display name:")).toBeInTheDocument();
  });

  it("says what could not be done when a refused request carries no reason", async () => {
    api.apiPut.mockRejectedValue("boom");
    const user = userEvent.setup();
    const profile = renderSettings();

    await screen.findByDisplayValue("owner@example.test");
    await user.click(screen.getByRole("button", { name: "Update profile" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not update your profile");
    profile.unmount();

    renderSettings("/settings?tab=fleet");
    await screen.findByDisplayValue("ops@example.test");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not save the contact email");
  });

  it("shows the profile tab in Romanian with no English or raw keys left", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderSettings();

      expect(await screen.findByDisplayValue("owner@example.test")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Setări" })).toBeInTheDocument();
      expect(screen.getByLabelText("Nume afișat")).toHaveValue("Owner");
      expect(screen.getByLabelText("Parolă nouă")).toHaveAttribute(
        "placeholder", "Lăsați gol pentru a păstra parola curentă",
      );
      expect(screen.getByLabelText("Confirmați parola nouă")).toBeInTheDocument();
      expect(screen.getByLabelText("Parola curentă")).toBeInTheDocument();
      expect(screen.getByText("Necesară pentru a schimba emailul sau parola.")).toBeInTheDocument();
      expect(screen.getByText("Schimbați numele afișat, emailul sau parola")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Actualizați profilul" })).toBeInTheDocument();
      expect(screen.getByText("Administrator")).toBeInTheDocument();
      for (const english of ["Settings", "Profile", "Account details", "Display name", "Update profile", "Fleet"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("reports a failed profile load and a refused update in Romanian", async () => {
    let profileLoads = 0;
    api.apiGet.mockImplementation((url: string) => {
      if (url !== "/api/auth/me") return Promise.resolve({ data: {} });
      profileLoads += 1;
      return profileLoads === 1
        ? Promise.reject(new Error(""))
        : Promise.resolve({ data: { username: "owner", email: "owner@example.test", display_name: "Owner" } });
    });
    api.apiPut.mockRejectedValue("boom");
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderSettings();

      expect(await screen.findByRole("alert")).toHaveTextContent("Profilul nu a putut fi încărcat");
      await user.click(screen.getByRole("button", { name: "Reîncercați" }));
      await screen.findByDisplayValue("owner@example.test");
      await user.click(screen.getByRole("button", { name: "Actualizați profilul" }));
      expect(await screen.findByRole("alert")).toHaveTextContent("Profilul nu a putut fi actualizat");
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("says in Romanian that the contact email could not be saved", async () => {
    api.apiPut.mockRejectedValue("boom");
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    try {
      renderSettings("/settings?tab=fleet");

      await screen.findByDisplayValue("ops@example.test");
      await user.click(screen.getByRole("button", { name: i18n.t("common.save") }));
      expect(await screen.findByRole("alert")).toHaveTextContent("Adresa de contact nu a putut fi salvată");
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows the appearance and fleet tabs in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      const appearance = renderSettings("/settings?tab=appearance");
      expect(await screen.findByRole("button", { name: "Luminos" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Întunecat" })).toBeInTheDocument();
      expect(screen.getByRole("combobox", { name: "Limbă" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
      appearance.unmount();

      renderSettings("/settings?tab=fleet");
      expect(await screen.findByText("Adresa de contact pentru Let's Encrypt")).toBeInTheDocument();
      expect(screen.getByText(/Nodurile preiau modificarea în cel mult cinci minute, fără repornire\./)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Salvați" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("SettingsPage appearance", () => {
  it("marks the chosen theme as pressed", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    api.apiPut.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderSettings("/settings?tab=appearance");

    const dark = await screen.findByRole("button", { name: "Dark" });
    expect(dark).toHaveAttribute("aria-pressed", "false");
    expect(dark).toHaveAttribute("type", "button");

    await user.click(dark);

    expect(dark).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Light" })).toHaveAttribute("aria-pressed", "false");
  });

  it("names the language picker and spells Romanian with its own letters", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderSettings("/settings?tab=appearance");

    await user.click(await screen.findByRole("combobox", { name: "Language" }));

    expect(await screen.findByRole("option", { name: "Română" })).toBeInTheDocument();
  });
});

describe("SettingsPage ACME email", () => {
  beforeEach(() => {
    api.apiGet.mockReset();
    api.apiPut.mockReset();
    api.apiPut.mockResolvedValue({ data: {} });
  });

  it("shows a failed load instead of an empty address that Save would store", async () => {
    api.apiGet.mockImplementation((url: string) =>
      url === "/api/auth/me" ? Promise.resolve({ data: {} }) : Promise.reject(new Error("Request failed (HTTP 502)")),
    );
    const user = userEvent.setup();
    renderSettings("/settings?tab=fleet");

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the contact email: Request failed (HTTP 502)");
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();

    api.apiGet.mockResolvedValue({ data: { "ssl.acme.email": "ops@example.test" } });
    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByDisplayValue("ops@example.test")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(api.apiPut).toHaveBeenCalledWith("/api/admin/settings", { "ssl.acme.email": "ops@example.test" }),
    );
  });

  it("keeps Save locked until the stored address has loaded", async () => {
    api.apiGet.mockReturnValue(new Promise(() => {}));
    renderSettings("/settings?tab=fleet");

    expect(await screen.findByRole("button", { name: "Save" })).toBeDisabled();
    expect(screen.getByLabelText("Email")).toBeDisabled();
  });

  it("reports a saved address once, in a toast", async () => {
    vi.mocked(toast.success).mockClear();
    api.apiGet.mockResolvedValue({ data: { "ssl.acme.email": "ops@example.test" } });
    const user = userEvent.setup();
    renderSettings("/settings?tab=fleet");

    await screen.findByDisplayValue("ops@example.test");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(toast.success).toHaveBeenCalledWith("Contact email saved. Nodes pick it up within five minutes."),
    );
    expect(toast.success).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("explains what an empty address means without internal terms", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    renderSettings("/settings?tab=fleet");

    const help = await screen.findByText(/Leave empty to use the address set in each node's own configuration/);
    expect(help).not.toHaveTextContent(/agent|ssl\.acme/i);
  });

  it("announces a refused save", async () => {
    api.apiGet.mockResolvedValue({ data: { "ssl.acme.email": "ops@example.test" } });
    api.apiPut.mockRejectedValue(new Error("invalid_email"));
    const user = userEvent.setup();
    renderSettings("/settings?tab=fleet");

    await screen.findByDisplayValue("ops@example.test");
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("invalid_email");
  });
});

describe("SettingsPage fleet tab", () => {
  it("holds the fleet nameservers card", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    const user = userEvent.setup();
    renderSettings();

    await user.click(screen.getByRole("tab", { name: "Fleet" }));
    expect(await screen.findByText("fleet nameservers card")).toBeInTheDocument();
    expect(screen.getByText("caa issuers card")).toBeInTheDocument();
  });

  it("opens on the tab named in the URL", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    renderSettings("/settings?tab=fleet");

    expect(await screen.findByText("fleet nameservers card")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Fleet" })).toHaveAttribute("aria-selected", "true");
  });

  it("falls back to the profile tab for an unknown tab name", async () => {
    api.apiGet.mockResolvedValue({ data: {} });
    renderSettings("/settings?tab=nope");

    expect(await screen.findByRole("tab", { name: "Profile" })).toHaveAttribute("aria-selected", "true");
  });

  it("leaves the nameservers card out for a reseller", async () => {
    auth.role = "reseller";
    try {
      api.apiGet.mockResolvedValue({ data: {} });
      const user = userEvent.setup();
      renderSettings();

      await user.click(screen.getByRole("tab", { name: "Fleet" }));
      expect(await screen.findByText("Let's Encrypt contact email")).toBeInTheDocument();
      expect(screen.queryByText("fleet nameservers card")).not.toBeInTheDocument();
      expect(screen.queryByText("caa issuers card")).not.toBeInTheDocument();
    } finally {
      auth.role = "owner";
    }
  });
});

it("saves static hosting upload limits separately from the ACME address", async () => {
  api.apiGet.mockImplementation(async (url: string) => ({
    data: url.includes("static_sites.") ? { "static_sites.max_entries":"1000" } : {},
  }));
  api.apiPut.mockResolvedValue({data:{}});
  const user = userEvent.setup();
  renderSettings("/settings?tab=fleet");
  const entries = await screen.findByDisplayValue("1000");
  expect(screen.getByDisplayValue("536870912")).toHaveAttribute("max", "1153433600");
  await user.clear(entries);
  await user.type(entries, "2000");
  await user.click(screen.getByRole("button", {name:"Save limits"}));
  expect(api.apiPut).toHaveBeenCalledWith("/api/admin/settings", {
    "static_sites.max_entries":"2000",
    "static_sites.max_archive_bytes":"536870912",
    "static_sites.max_extracted_bytes":"2147483648",
  });
});
