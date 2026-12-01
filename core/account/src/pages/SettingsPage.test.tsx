import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  getProfile: vi.fn(),
  updateProfile: vi.fn(),
  logout: vi.fn(),
  listSessions: vi.fn(),
  revokeSession: vi.fn(),
  user: undefined as { role: string } | undefined,
}));

vi.mock("../lib/api/account", () => ({
  profile: { get: api.getProfile, update: api.updateProfile },
  sessions: { list: api.listSessions, revoke: api.revokeSession },
}));

vi.mock("@phpanel/core-shared/components/TwoFactorSettings", () => ({
  TwoFactorSettings: () => null,
}));

vi.mock("@phpanel/core-shared/stores/auth.store", () => ({
  useAuthStore: (selector: (s: { logout: () => Promise<void>; user?: { role: string } }) => unknown) =>
    selector({ logout: api.logout, user: api.user }),
}));

import { SettingsPage } from "./SettingsPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  api.getProfile.mockResolvedValue({ data: {} });
  api.updateProfile.mockReset();
  api.logout.mockReset();
  api.listSessions.mockReset();
  api.listSessions.mockResolvedValue({ data: [] });
  api.user = undefined;
});

it("leaves spam filtering to the email hub", async () => {
  render(<SettingsPage />);
  expect(await screen.findByRole("tab", { name: "Sessions" })).toBeInTheDocument();
  expect(screen.queryByRole("tab", { name: "Mail" })).not.toBeInTheDocument();
});

it("lists every session with its last activity and revokes it by session id", async () => {
  api.listSessions.mockResolvedValue({
    data: [
      {
        id: "phone-session",
        ip: "198.51.100.7",
        user_agent: "Phone browser",
        issued_at: "2026-10-01T08:00:00Z",
        last_seen_at: "2026-10-06T09:30:00Z",
        expires_at: "2026-10-13T09:30:00Z",
        current: false,
      },
    ],
  });
  api.revokeSession.mockResolvedValue({});

  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Sessions" }));

  expect(await screen.findByText("198.51.100.7")).toBeInTheDocument();
  expect(screen.getByRole("columnheader", { name: "Last active" })).toBeInTheDocument();
  expect(screen.getByText(formatDateTime("2026-10-06T09:30:00Z"))).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "Revoke" }));
  // The confirmation names the session and what revoking does to it.
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("Revoke the session from 198.51.100.7?");
  expect(dialog).toHaveTextContent("Phone browser");
  expect(api.revokeSession).not.toHaveBeenCalled();
  await user.click(within(dialog).getByRole("button", { name: "Revoke" }));
  await waitFor(() => expect(api.revokeSession).toHaveBeenCalledWith("phone-session"));
  await waitFor(() => expect(api.listSessions).toHaveBeenCalledTimes(2));
  expect(api.logout).not.toHaveBeenCalled();
});

it("shows session times in the panel language and asks plainly about a session with no address", async () => {
  api.listSessions.mockResolvedValue({
    data: [{
      id: "old-session", ip: "", user_agent: "",
      issued_at: "2026-10-01T08:00:00Z", last_seen_at: "2026-10-06T09:30:00Z",
      expires_at: "2026-10-13T09:30:00Z", current: false,
    }],
  });
  const user = userEvent.setup();
  await i18n.changeLanguage("ro");
  try {
    render(<SettingsPage />);
    await user.click(screen.getByRole("tab", { name: "Sesiuni" }));

    const seen = new Date("2026-10-06T09:30:00Z").toLocaleString("ro", { dateStyle: "medium", timeStyle: "short" });
    expect(await screen.findByText(seen)).toBeInTheDocument();
  } finally {
    await i18n.changeLanguage("en");
  }

  // The missing address and browser use the same placeholder as the dialog.
  expect(await screen.findAllByRole("cell", { name: "-" })).toHaveLength(2);
  await user.click(await screen.findByRole("button", { name: "Revoke" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).getByRole("heading")).toHaveTextContent("Revoke this session?");
  expect(dialog).not.toHaveTextContent("from ?");
  expect(dialog).toHaveTextContent("Browser: -");
});

it("shows a loader, not an empty form, while the profile loads", async () => {
  let finish!: () => void;
  api.getProfile.mockImplementationOnce(() => new Promise((resolve) => {
    finish = () => resolve({ data: { username: "tenant", email: "tenant@example.test", role: "account" } });
  }));
  render(<SettingsPage />);

  expect(screen.getByRole("status")).toBeInTheDocument();
  expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();
  await waitFor(() => expect(finish).toBeDefined());
  finish();
  expect(await screen.findByDisplayValue("tenant@example.test")).toBeInTheDocument();
  expect(screen.queryByRole("status")).not.toBeInTheDocument();
  // The role is named the way the top bar names it, not as the stored value.
  expect(screen.getByText("Customer")).toBeInTheDocument();
  expect(screen.queryByText("account")).not.toBeInTheDocument();
});

it("names the language picker and spells Romanian correctly", async () => {
  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Appearance" }));

  await user.click(screen.getByRole("combobox", { name: "Language" }));
  expect(await screen.findByRole("option", { name: "Română" })).toBeInTheDocument();
});

it("signs out cleanly after revoking the session in use", async () => {
  api.listSessions.mockResolvedValue({
    data: [{
      id: "this-session", ip: "203.0.113.9", user_agent: "This browser",
      issued_at: "2026-10-01T08:00:00Z", last_seen_at: "2026-10-06T09:30:00Z",
      expires_at: "2026-10-13T09:30:00Z", current: true,
    }],
  });
  api.revokeSession.mockResolvedValue({});
  api.logout.mockResolvedValue(undefined);

  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Sessions" }));
  await user.click(await screen.findByRole("button", { name: "Revoke" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("This is the session you are using now.");
  await user.click(within(dialog).getByRole("button", { name: "Revoke" }));

  await waitFor(() => expect(api.logout).toHaveBeenCalledTimes(1));
  expect(api.revokeSession).toHaveBeenCalledWith("this-session");
});

it("shows a failed session load with a retry, not the empty list text", async () => {
  api.listSessions.mockRejectedValueOnce(new Error("Service unavailable"));
  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Sessions" }));

  expect(await screen.findByRole("alert")).toHaveTextContent("Service unavailable");
  expect(screen.queryByText(/No tracked sessions yet/)).not.toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByText(/No tracked sessions yet/)).toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
});

it("keeps the sessions on screen under the error when a refresh fails", async () => {
  const session = { id: "phone-session", ip: "198.51.100.7", user_agent: "Phone browser", issued_at: "2026-10-01T08:00:00Z", last_seen_at: "2026-10-06T09:30:00Z", expires_at: "2026-10-13T09:30:00Z", current: false };
  api.listSessions.mockResolvedValueOnce({ data: [session] }).mockRejectedValueOnce(new Error("Refresh failed"));
  api.revokeSession.mockResolvedValue({});
  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Sessions" }));

  await user.click(await screen.findByRole("button", { name: "Revoke" }));
  await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }));

  expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
  expect(screen.getByText("198.51.100.7")).toBeInTheDocument();
});

it("does not call the session list empty while it is still loading", async () => {
  api.listSessions.mockReturnValue(new Promise(() => {}));
  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(screen.getByRole("tab", { name: "Sessions" }));

  expect(await screen.findByText("Active sessions")).toBeInTheDocument();
  expect(screen.queryByText(/No tracked sessions yet/)).not.toBeInTheDocument();
});

it("lists a reseller's sessions like anyone else's", async () => {
  api.user = { role: "reseller" };
  api.getProfile.mockResolvedValue({ data: { username: "reseller", email: "r@example.test" } });
  api.listSessions.mockResolvedValue({
    data: [{ id: "s1", ip: "203.0.113.9", user_agent: "Firefox", issued_at: "2026-11-20T10:00:00Z", last_seen_at: "2026-11-20T11:00:00Z", expires_at: "2026-11-27T10:00:00Z", current: true }],
  });
  const user = userEvent.setup();
  render(<SettingsPage />);

  await user.click(await screen.findByRole("tab", { name: "Sessions" }));
  expect(await screen.findByText("203.0.113.9")).toBeInTheDocument();
});

it("shows a failed profile load with a retry instead of an empty form", async () => {
  api.getProfile.mockRejectedValueOnce(new Error("boom"));
  const user = userEvent.setup();
  render(<SettingsPage />);

  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("Could not load your profile");
  expect(screen.queryByLabelText("New password")).not.toBeInTheDocument();

  api.getProfile.mockResolvedValue({ data: { username: "tenant", email: "tenant@example.test" } });
  await user.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByDisplayValue("tenant@example.test")).toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
});

describe("profile form", () => {
  beforeEach(() => {
    api.getProfile.mockResolvedValue({
      data: { username: "tenant", email: "tenant@example.test", display_name: "Tenant" },
    });
      api.updateProfile.mockResolvedValue({ data: {} });
    api.logout.mockResolvedValue(undefined);
  });

  async function renderProfileForm() {
    const user = userEvent.setup();
    render(<SettingsPage />);
    expect(await screen.findByDisplayValue("tenant@example.test")).toBeInTheDocument();
    return user;
  }

  it("sends the current password with a password change and signs out after it", async () => {
    const user = await renderProfileForm();

    await user.type(screen.getByLabelText("Current password"), "old-secret");
    await user.type(screen.getByLabelText("New password"), "new-secret");
    await user.type(screen.getByLabelText("Confirm new password"), "new-secret");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    await waitFor(() => expect(api.logout).toHaveBeenCalledTimes(1));
    expect(api.updateProfile).toHaveBeenCalledWith({
      display_name: "Tenant",
      email: "tenant@example.test",
      password: "new-secret",
      current_password: "old-secret",
    });
  });

  it("sends the current password with an email change and keeps the session", async () => {
    const user = await renderProfileForm();
    await waitFor(() => expect(api.listSessions).toHaveBeenCalledTimes(1));

    const email = screen.getByLabelText("Email");
    await user.clear(email);
    await user.type(email, "new@example.test");
    await user.type(screen.getByLabelText("Current password"), "old-secret");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    await waitFor(() => expect(api.updateProfile).toHaveBeenCalledTimes(1));
    expect(api.updateProfile).toHaveBeenCalledWith({
      display_name: "Tenant",
      email: "new@example.test",
      current_password: "old-secret",
    });
    expect(api.logout).not.toHaveBeenCalled();
    // The email change ended the other sessions; the list must not keep them.
    await waitFor(() => expect(api.listSessions).toHaveBeenCalledTimes(2));
  });

  it("refuses a new password that was not typed the same twice", async () => {
    const user = await renderProfileForm();

    await user.type(screen.getByLabelText("Current password"), "old-secret");
    await user.type(screen.getByLabelText("New password"), "new-secret");
    await user.type(screen.getByLabelText("Confirm new password"), "new-secrt");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    expect(await screen.findByText("Passwords do not match")).toBeInTheDocument();
    expect(api.updateProfile).not.toHaveBeenCalled();
    expect(api.logout).not.toHaveBeenCalled();
  });

  it("shows the server's answer when the current password is wrong", async () => {
    api.updateProfile.mockRejectedValue(new Error("Current password is incorrect"));
    const user = await renderProfileForm();

    await user.type(screen.getByLabelText("Current password"), "guess");
    await user.type(screen.getByLabelText("New password"), "new-secret");
    await user.type(screen.getByLabelText("Confirm new password"), "new-secret");
    await user.click(screen.getByRole("button", { name: "Update profile" }));

    expect(await screen.findByText("Current password is incorrect")).toBeInTheDocument();
    expect(api.logout).not.toHaveBeenCalled();
    expect(screen.getByLabelText("Current password")).toHaveValue("guess");
  });
});

it("tells screen readers which interface mode and theme are selected", async () => {
  usePreferencesStore.setState({ uiMode: "simple", theme: "dark" });
  const user = userEvent.setup();
  render(<SettingsPage />);
  await user.click(await screen.findByRole("tab", { name: "Appearance" }));

  expect(screen.getByRole("button", { name: /^Simple/ })).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByRole("button", { name: /^Advanced/ })).toHaveAttribute("aria-pressed", "false");
  expect(screen.getByRole("button", { name: "Dark" })).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByRole("button", { name: "Light" })).toHaveAttribute("aria-pressed", "false");
  expect(screen.getByRole("button", { name: "System" })).toHaveAttribute("aria-pressed", "false");
});

it("is translated to Romanian on every tab", async () => {
  api.getProfile.mockResolvedValue({ data: { username: "pat", email: "pat@example.test", display_name: "Pat", role: "account" } });
  api.listSessions.mockResolvedValue({
    data: [{
      id: "this-session", ip: "203.0.113.9", user_agent: "This browser",
      issued_at: "2026-10-01T08:00:00Z", last_seen_at: "2026-10-06T09:30:00Z",
      expires_at: "2026-10-13T09:30:00Z", current: true,
    }],
  });
  const user = userEvent.setup();
  await i18n.changeLanguage("ro");
  try {
    render(<SettingsPage />);

    expect(await screen.findByText("Detaliile contului")).toBeInTheDocument();
    expect(screen.getByText("Nume de utilizator:")).toBeInTheDocument();
    expect(screen.getByText("Schimbați numele afișat, emailul sau parola")).toBeInTheDocument();
    for (const name of ["Nume afișat", "Email", "Parolă nouă", "Confirmați parola nouă", "Parola curentă"]) {
      expect(screen.getByLabelText(name)).toBeInTheDocument();
    }
    expect(screen.getByPlaceholderText("Lăsați gol pentru a păstra parola curentă")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Actualizați profilul" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);

    await user.click(screen.getByRole("tab", { name: "Aspect" }));
    expect(screen.getByText("Alegeți cum arată și cum funcționează panoul")).toBeInTheDocument();
    for (const name of [/^Simplu/, /^Avansat/, "Luminos", "Întunecat", "Sistem"]) {
      expect(screen.getByRole("button", { name })).toBeInTheDocument();
    }
    expect(screen.getByRole("combobox", { name: "Limbă" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);

    await user.click(screen.getByRole("tab", { name: "Sesiuni" }));
    expect(await screen.findByText("Această sesiune")).toBeInTheDocument();
    expect(screen.getByText(/Revocați orice sesiune pe care nu o recunoașteți\./)).toBeInTheDocument();
    for (const name of ["Adresă IP", "Browser", "Autentificat la", "Ultima activitate", "Acțiuni"]) {
      expect(screen.getByRole("columnheader", { name })).toBeInTheDocument();
    }
    await user.click(screen.getByRole("button", { name: "Revocați" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByRole("heading")).toHaveTextContent("Revocați sesiunea de la 203.0.113.9?");
    expect(dialog).toHaveTextContent("Aceasta este sesiunea pe care o folosiți acum. Veți fi deconectat și va trebui să vă autentificați din nou.");
    expect(rawKeys()).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
  }
});
