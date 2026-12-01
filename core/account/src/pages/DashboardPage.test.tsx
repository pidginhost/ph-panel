import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import type { User } from "@phpanel/core-shared/lib/types";

const api = vi.hoisted(() => ({
  usageGet: vi.fn(),
  nameserversList: vi.fn(),
  onboardingGet: vi.fn(),
  onboardingSkip: vi.fn(),
  onboardingResume: vi.fn(),
  onboardingComplete: vi.fn(),
  loadPreferences: vi.fn(),
  toastError: vi.fn(),
}));

vi.mock("../lib/api/account", () => ({
  usage: { get: api.usageGet },
  nameservers: { list: api.nameserversList },
  onboarding: {
    get: api.onboardingGet,
    skip: api.onboardingSkip,
    resume: api.onboardingResume,
    complete: api.onboardingComplete,
  },
}));
vi.mock("../lib/launch-app", () => ({ launchAppWindow: vi.fn() }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: api.toastError } }));

import { DashboardPage } from "./DashboardPage";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

function signIn(role: User["role"]) {
  const user: User = {
    id: "u1", username: "pat", email: "pat@example.test", role,
    display_name: "Pat", status: "active", totp_enabled: false,
    created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
  };
  useAuthStore.setState({ user, isAuthenticated: true });
}

function renderDashboard() {
  return render(<MemoryRouter><DashboardPage /></MemoryRouter>);
}

const steps = [
  { key: "domain", label: "Primary domain", complete: true, href: "/domains/new" },
  { key: "database", label: "First database", complete: false, href: "/databases" },
];

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset();
  api.usageGet.mockResolvedValue({ data: { quota_warnings: [] } });
  api.nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
  api.onboardingGet.mockResolvedValue({ data: null });
  api.loadPreferences.mockResolvedValue(undefined);
  usePreferencesStore.setState({ uiMode: "advanced", loaded: true, load: api.loadPreferences });
  signIn("account");
});

describe("reseller", () => {
  it("gets links to reseller work and no account-only requests", async () => {
    signIn("reseller");
    renderDashboard();

    expect(screen.getByRole("link", { name: "Accounts" })).toHaveAttribute("href", "/accounts");
    expect(screen.getByRole("link", { name: "New account" })).toHaveAttribute("href", "/accounts/new");
    expect(screen.getByRole("link", { name: "Plans" })).toHaveAttribute("href", "/plans");
    expect(screen.getByRole("link", { name: "cPanel migrations" })).toHaveAttribute("href", "/cpanel-migrations");
    expect(screen.queryByText("Account overview")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Add a domain" })).not.toBeInTheDocument();

    await act(() => Promise.resolve());
    expect(api.usageGet).not.toHaveBeenCalled();
    expect(api.onboardingGet).not.toHaveBeenCalled();
    expect(api.nameserversList).not.toHaveBeenCalled();
  });

  it("does not wait for preferences it does not use", () => {
    signIn("reseller");
    usePreferencesStore.setState({ loaded: false });
    renderDashboard();

    expect(screen.getByRole("link", { name: "Accounts" })).toBeInTheDocument();
  });
});

describe("interface mode", () => {
  it("waits for the saved mode before it draws either dashboard", async () => {
    usePreferencesStore.setState({ loaded: false, uiMode: "advanced" });
    renderDashboard();

    await act(() => Promise.resolve());
    expect(screen.queryByText("Account overview")).not.toBeInTheDocument();
    expect(api.usageGet).not.toHaveBeenCalled();
    // A tab that got its session from another tab never loaded them.
    expect(api.loadPreferences).toHaveBeenCalledTimes(1);

    act(() => usePreferencesStore.setState({ loaded: true, uiMode: "simple" }));
    expect(await screen.findByRole("heading", { name: "Welcome, Pat!" })).toBeInTheDocument();
    expect(screen.queryByText("Account overview")).not.toBeInTheDocument();
    expect(api.usageGet).toHaveBeenCalledTimes(1);
  });

  it("does not reload preferences that are already loaded", async () => {
    renderDashboard();

    expect(await screen.findByText("Account overview")).toBeInTheDocument();
    expect(api.loadPreferences).not.toHaveBeenCalled();
  });
});

describe("tiles", () => {
  it("open the page their label names", async () => {
    const { container } = renderDashboard();

    expect(await screen.findByRole("link", { name: "Forwarders" })).toHaveAttribute("href", "/email?tab=forwarders");
    expect(screen.getByRole("link", { name: "Databases" })).toHaveAttribute("href", "/databases");
    expect(container.querySelector('a[href="/profile"]')).toBeNull();
    expect(screen.queryByRole("link", { name: "Disk usage" })).not.toBeInTheDocument();
  });
});

describe("sections", () => {
  it("say whether they are open", async () => {
    const user = userEvent.setup();
    renderDashboard();

    const toggle = await screen.findByRole("button", { name: "Email" });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    await user.click(toggle);

    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("link", { name: "Forwarders" })).not.toBeInTheDocument();
  });
});

describe("account information", () => {
  it("names the role the way the top bar does, not as the stored value", async () => {
    api.usageGet.mockResolvedValue({ data: { account: {}, quota_warnings: [] } });
    renderDashboard();

    const role = (await screen.findByText("Role")).parentElement!;
    expect(role).toHaveTextContent("Customer");
    expect(role).not.toHaveTextContent("account");
  });
});

describe("usage", () => {
  it("shows that it is loading", async () => {
    api.usageGet.mockReturnValue(new Promise(() => {}));
    renderDashboard();

    expect(await screen.findByText("Loading...")).toBeInTheDocument();
  });

  it("shows a failed load with a retry", async () => {
    api.usageGet.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    renderDashboard();

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load dashboard statistics");
    api.usageGet.mockResolvedValue({
      data: { account: { cpu_pct_5min: 1, concurrent_procs: 1, memory_used_mb: 256, memory_limit_mb: 512 }, quota_warnings: [] },
    });
    await user.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("256 MB / 512 MB")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("setup checklist", () => {
  it("says so when it cannot be loaded and loads it on retry", async () => {
    api.onboardingGet.mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValueOnce({ data: { completed: false, skipped: false, steps } });
    const user = userEvent.setup();
    renderDashboard();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load the setup checklist");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByText("Create a database")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("names each step as an action, not with the label the server sends", async () => {
    api.onboardingGet.mockResolvedValue({
      data: {
        completed: false, skipped: false,
        steps: [...steps, { key: "future_step", label: "Something new", complete: false, href: "/apps" }],
      },
    });
    renderDashboard();

    expect(await screen.findByRole("link", { name: "Add your domain" })).toHaveAttribute("href", "/domains/new");
    expect(screen.getByRole("link", { name: "Create a database" })).toHaveAttribute("href", "/databases");
    expect(screen.queryByText("Primary domain")).not.toBeInTheDocument();
    // A step this build has no name for keeps the server's label.
    expect(screen.getByRole("link", { name: "Something new" })).toBeInTheDocument();
  });

  it("can be marked complete while steps are still open", async () => {
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: false, skipped: false } });
    api.onboardingComplete.mockResolvedValue({ data: { steps, completed: true, skipped: false } });
    const user = userEvent.setup();
    renderDashboard();

    await user.click(await screen.findByRole("button", { name: "Mark setup complete" }));

    await waitFor(() => expect(api.onboardingComplete).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText("Setup checklist")).not.toBeInTheDocument());
  });

  it("says so when hiding it fails", async () => {
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: false, skipped: false } });
    api.onboardingSkip.mockRejectedValue(new Error("onboarding_skip_failed"));
    const user = userEvent.setup();
    renderDashboard();

    await user.click(await screen.findByRole("button", { name: "Hide for now" }));

    await waitFor(() => expect(api.toastError).toHaveBeenCalledWith("Could not update the setup checklist. Try again."));
    expect(screen.getByText("Setup checklist")).toBeInTheDocument();
  });

  it("can be brought back or finished from the hidden note", async () => {
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: false, skipped: true } });
    api.onboardingComplete.mockResolvedValue({ data: { steps, completed: true, skipped: true } });
    const user = userEvent.setup();
    renderDashboard();

    expect(await screen.findByText("The setup checklist is hidden.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Show checklist" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Mark setup complete" }));

    await waitFor(() => expect(screen.queryByText("The setup checklist is hidden.")).not.toBeInTheDocument());
  });

  it("leaves no hidden note once setup is complete", async () => {
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: true, skipped: true } });
    renderDashboard();

    expect(await screen.findByText("Account overview")).toBeInTheDocument();
    await act(() => Promise.resolve());
    expect(screen.queryByText("The setup checklist is hidden.")).not.toBeInTheDocument();
  });
});

describe("in Romanian", () => {
  it("translates the customer dashboard and the setup checklist", async () => {
    api.usageGet.mockResolvedValue({ data: { account: {}, quota_warnings: [], domain_count: 2 } });
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: false, skipped: false } });
    await i18n.changeLanguage("ro");
    try {
      renderDashboard();

      expect(await screen.findByText("Listă de configurare")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Prezentarea contului" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Adăugați domeniul" })).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Creați o bază de date" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Marcați configurarea ca finalizată" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Ascundeți deocamdată" })).toBeInTheDocument();
      for (const name of ["Domenii", "Email", "Fișiere și baze de date", "Aplicații"]) {
        expect(screen.getByRole("button", { name })).toBeInTheDocument();
      }
      for (const name of [
        "Adăugați un domeniu", "Manager DNS", "Cutii poștale", "Redirecționări", "Manager de fișiere",
        "Manager de baze de date", "Baze de date", "Gestionați aplicațiile",
      ]) expect(screen.getByRole("link", { name })).toBeInTheDocument();
      expect(screen.getByText("Informații generale")).toBeInTheDocument();
      expect(screen.getByText("Utilizator curent")).toBeInTheDocument();
      expect(screen.getByText("Statistici")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the hidden checklist note", async () => {
    api.onboardingGet.mockResolvedValue({ data: { steps, completed: false, skipped: true } });
    await i18n.changeLanguage("ro");
    try {
      renderDashboard();

      expect(await screen.findByText("Lista de configurare este ascunsă.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Afișați lista" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the reseller dashboard", async () => {
    signIn("reseller");
    await i18n.changeLanguage("ro");
    try {
      renderDashboard();

      expect(screen.getByRole("heading", { name: "Panou de control" })).toBeInTheDocument();
      for (const name of ["Conturi", "Cont nou", "Planuri", "Migrări cPanel", "Domenii", "Email", "Jurnal de audit", "Whitelabel"]) {
        expect(screen.getByRole("link", { name })).toBeInTheDocument();
      }
      expect(screen.getByRole("button", { name: "Administrare" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
