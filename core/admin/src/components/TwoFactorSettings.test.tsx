import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  getStatus: vi.fn(),
  setup: vi.fn(),
  enable: vi.fn(),
  disable: vi.fn(),
  regenerateBackupCodes: vi.fn(),
}));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("@phpanel/core-shared/lib/api/two-factor", () => api);
vi.mock("sonner", () => ({ toast }));
vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (s: { user: { totp_enabled: boolean } }) => unknown) =>
    selector({ user: { totp_enabled: false } }),
}));

import i18n from "@phpanel/core-shared/i18n";
import { TwoFactorSettings } from "@phpanel/core-shared/components/TwoFactorSettings";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

async function renderWith(enabled: boolean) {
  api.getStatus.mockResolvedValue({ data: { enabled, backup_codes_left: enabled ? 10 : 0 } });
  const user = userEvent.setup();
  render(<TwoFactorSettings />);
  await screen.findByText(enabled ? "Enabled" : "Disabled");
  return user;
}

async function openDialog(user: ReturnType<typeof userEvent.setup>, name: string) {
  await user.click(screen.getByRole("button", { name }));
  return screen.findByRole("dialog");
}

describe("TwoFactorSettings", () => {
  beforeEach(() => {
    Object.values(api).forEach((fn) => fn.mockReset());
    toast.success.mockReset();
    toast.error.mockReset();
  });

  it("sends all six typed digits when disabling", async () => {
    api.disable.mockResolvedValue({ data: { status: "ok" } });
    const user = await renderWith(true);
    const dialog = await openDialog(user, "Disable two-factor authentication");

    await user.click(within(dialog).getByLabelText("Digit 1"));
    await user.keyboard("123456");

    await waitFor(() => expect(api.disable).toHaveBeenCalledWith("123456"));
    expect(api.disable).toHaveBeenCalledTimes(1);
  });

  it("sends all six typed digits when regenerating backup codes", async () => {
    api.regenerateBackupCodes.mockResolvedValue({ data: { backup_codes: ["11112222"] } });
    const user = await renderWith(true);
    const dialog = await openDialog(user, "Regenerate backup codes");

    await user.click(within(dialog).getByLabelText("Digit 1"));
    await user.keyboard("123456");

    await waitFor(() => expect(api.regenerateBackupCodes).toHaveBeenCalledWith("123456"));
    expect(api.regenerateBackupCodes).toHaveBeenCalledTimes(1);
  });

  it("clears a rejected code so retyping it submits once, not once per digit", async () => {
    api.disable.mockRejectedValue(new Error("That verification code is not valid. Try again."));
    const user = await renderWith(true);
    const dialog = await openDialog(user, "Disable two-factor authentication");

    await user.click(within(dialog).getByLabelText("Digit 1"));
    await user.keyboard("123456");
    expect(await within(dialog).findByText("That verification code is not valid. Try again.")).toBeInTheDocument();
    await waitFor(() => expect(within(dialog).getByLabelText("Digit 1")).toHaveFocus());
    expect(within(dialog).getByLabelText("Digit 6")).toHaveValue("");

    await user.keyboard("654321");

    await waitFor(() => expect(api.disable).toHaveBeenCalledWith("654321"));
    expect(api.disable).toHaveBeenCalledTimes(2);
  });

  it("says what failed when the server gives no reason", async () => {
    api.disable.mockRejectedValue(new Error(""));
    api.regenerateBackupCodes.mockRejectedValue("offline");
    const user = await renderWith(true);

    let dialog = await openDialog(user, "Disable two-factor authentication");
    await user.click(within(dialog).getByLabelText("Digit 1"));
    await user.keyboard("123456");
    expect(await within(dialog).findByText("Could not turn off two-factor authentication. Try again.")).toBeInTheDocument();
    await user.keyboard("{Escape}");

    dialog = await openDialog(user, "Regenerate backup codes");
    await user.click(within(dialog).getByLabelText("Digit 1"));
    await user.keyboard("123456");
    expect(await within(dialog).findByText("Could not create new backup codes. Try again.")).toBeInTheDocument();
  });

  it("says the code could not be verified when setup fails without a reason", async () => {
    api.setup.mockResolvedValue({ data: { secret: "SECRETKEY", qr_code: "data:image/png;base64,AA==" } });
    api.enable.mockRejectedValue(new Error(""));
    const user = await renderWith(false);

    await user.click(screen.getByRole("button", { name: "Enable two-factor authentication" }));
    await user.click(await screen.findByRole("button", { name: "Next" }));
    await user.click(screen.getByLabelText("Digit 1"));
    await user.keyboard("123456");

    expect(await screen.findByText("Could not verify the code. Try again.")).toBeInTheDocument();
  });

  it("disables two-factor authentication with a backup code", async () => {
    api.disable.mockResolvedValue({ data: { status: "ok" } });
    const user = await renderWith(true);
    const dialog = await openDialog(user, "Disable two-factor authentication");

    await user.click(within(dialog).getByRole("button", { name: "Use a backup code instead" }));
    await user.type(within(dialog).getByLabelText("Backup code"), "12345678");
    await user.click(within(dialog).getByRole("button", { name: "Disable two-factor authentication" }));

    await waitFor(() => expect(api.disable).toHaveBeenCalledWith("12345678"));
    expect(toast.success).toHaveBeenCalledWith("Two-factor authentication disabled");
  });

  it("says why setup could not start", async () => {
    api.setup.mockRejectedValue(new Error("no key"));
    const user = await renderWith(false);

    await user.click(screen.getByRole("button", { name: "Enable two-factor authentication" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("no key"));
  });

  it("shows a failed status load with a retry instead of a guessed state", async () => {
    api.getStatus.mockRejectedValueOnce(new Error("boom"));
    api.getStatus.mockResolvedValue({ data: { enabled: true, backup_codes_left: 7 } });
    const user = userEvent.setup();
    render(<TwoFactorSettings />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText("Disabled")).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Enabled")).toBeInTheDocument();
  });

  it("falls back to a plain message when the status load fails without one", async () => {
    api.getStatus.mockRejectedValue(new Error(""));
    render(<TwoFactorSettings />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load your two-factor authentication status");
  });

  it("counts the last backup code in the singular", async () => {
    api.getStatus.mockResolvedValue({ data: { enabled: true, backup_codes_left: 1 } });
    render(<TwoFactorSettings />);

    expect(await screen.findByText("1 backup code remaining")).toBeInTheDocument();
  });

  // The language picker sits on the same Settings page as this card.
  it("does not reload the status when the interface language changes", async () => {
    await renderWith(true);
    expect(api.getStatus).toHaveBeenCalledTimes(1);

    await act(async () => { await i18n.changeLanguage("ro"); });
    await act(async () => { await i18n.changeLanguage("en"); });

    expect(api.getStatus).toHaveBeenCalledTimes(1);
    expect(screen.getByText("Enabled")).toBeInTheDocument();
  });

  it("reports a failed copy of the backup codes", async () => {
    api.setup.mockResolvedValue({ data: { secret: "SECRETKEY", qr_code: "data:image/png;base64,AA==" } });
    api.enable.mockResolvedValue({ data: { backup_codes: ["11112222", "33334444"] } });
    const user = await renderWith(false);
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("denied"));

    await user.click(screen.getByRole("button", { name: "Enable two-factor authentication" }));
    await user.click(await screen.findByRole("button", { name: "Copy" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not copy to clipboard"));
    toast.error.mockReset();

    await user.click(screen.getByRole("button", { name: "Next" }));
    await user.click(screen.getByLabelText("Digit 1"));
    await user.keyboard("123456");
    await user.click(await screen.findByRole("button", { name: "Copy all" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not copy to clipboard"));
    expect(toast.success).not.toHaveBeenCalledWith("Copied to clipboard");
  });

  it("shows the card, the setup steps and the dialogs in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      api.getStatus.mockResolvedValue({ data: { enabled: false, backup_codes_left: 0 } });
      api.setup.mockResolvedValue({ data: { secret: "SECRETKEY", qr_code: "data:image/png;base64,AA==" } });
      api.enable.mockResolvedValue({ data: { backup_codes: ["11112222", "33334444"] } });
      const user = userEvent.setup();
      render(<TwoFactorSettings />);

      expect(await screen.findByText("Dezactivată")).toBeInTheDocument();
      expect(screen.getByText(/^Adăugați un nivel suplimentar de securitate contului dumneavoastră/)).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Activați autentificarea cu doi factori" }));

      expect(await screen.findByText("Configurați aplicația de autentificare")).toBeInTheDocument();
      expect(screen.getByAltText("Cod QR pentru aplicația de autentificare")).toBeInTheDocument();
      expect(screen.getByText("Sau introduceți manual această cheie:")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Copiați" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Continuați" }));

      expect(screen.getByText("Verificați configurarea")).toBeInTheDocument();
      expect(screen.getByRole("group", { name: "Cod de verificare" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Verificați și activați" })).toBeDisabled();
      expect(rawKeys()).toEqual([]);
      await user.click(screen.getByLabelText("Cifra 1"));
      await user.keyboard("123456");

      expect(await screen.findByText("Salvați codurile de rezervă")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Copiați toate" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Gata" }));

      expect(screen.getByText("Activată")).toBeInTheDocument();
      expect(screen.getByText("2 coduri de rezervă rămase")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Regenerați codurile de rezervă" })).toBeInTheDocument();
      const dialog = await openDialog(user, "Dezactivați autentificarea cu doi factori");
      expect(within(dialog).getByText(/^Introduceți un cod din aplicația de autentificare pentru a dezactiva/)).toBeInTheDocument();
      await user.click(within(dialog).getByRole("button", { name: "Folosiți un cod de rezervă" }));
      expect(within(dialog).getByPlaceholderText("Introduceți codul de rezervă")).toBeInTheDocument();
      expect(within(dialog).getByRole("button", { name: "Folosiți aplicația de autentificare" })).toBeInTheDocument();
      expect(within(dialog).getByRole("button", { name: "Anulați" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
