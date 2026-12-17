// core/shared has no test runner, so the admin suite covers the shared
// shell: Sidebar, TopBar and AppShell.

import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes } from "react-router";
import { toast } from "sonner";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import type { User, UserRole } from "@phpanel/core-shared/lib/types";

const prefsApi = vi.hoisted(() => ({ get: vi.fn(), set: vi.fn() }));
const whitelabelApi = vi.hoisted(() => ({ getEffective: vi.fn(), getBranding: vi.fn() }));
vi.mock("@phpanel/core-shared/lib/api/preferences", () => ({ preferences: prefsApi }));
vi.mock("@phpanel/core-shared/lib/api/whitelabel", () => ({ whitelabel: whitelabelApi }));

import i18n from "@phpanel/core-shared/i18n";
import { AppShell } from "@phpanel/core-shared/components/layout/AppShell";
import { Sidebar } from "@phpanel/core-shared/components/layout/Sidebar";
import { TopBar } from "@phpanel/core-shared/components/layout/TopBar";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";
import { useWhitelabelStore } from "@phpanel/core-shared/stores/whitelabel.store";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const brand = {
  brand_name: "Acme Hosting",
  logo_url: "",
  primary_color: "",
  contact_email: "",
  contact_phone: "",
  contact_url: "",
  client_url_path: "",
};

function signIn(role: UserRole) {
  const user = { id: "u-1", username: "dana", display_name: "Dana", role } as User;
  useAuthStore.setState({ user, isAuthenticated: true, isImpersonating: false, impersonationReturnUrl: null });
}

function stubViewport(desktop: boolean) {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: desktop && query.includes("min-width"),
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
  }));
}

function renderSidebar(path: string, app: "admin" | "account" = "admin") {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Sidebar app={app} />
    </MemoryRouter>,
  );
}

function renderShell(path: string, app: "admin" | "account" = "admin") {
  return render(
    <TooltipProvider>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route element={<AppShell app={app} />}>
            <Route path="*" element={<p>page</p>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </TooltipProvider>,
  );
}

beforeEach(() => {
  prefsApi.set.mockResolvedValue({});
  whitelabelApi.getEffective.mockResolvedValue(brand);
  useWhitelabelStore.setState({ settings: null, isLoaded: false });
  usePreferencesStore.setState({ uiMode: "advanced", theme: "system" });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ json: () => Promise.resolve({ version: "v1.0.0" }) }));
  stubViewport(true);
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe("Sidebar", () => {
  it("shows the whitelabel brand instead of PH Panel, and no role badge", () => {
    signIn("account");
    useWhitelabelStore.setState({ settings: brand });
    renderSidebar("/", "account");

    expect(screen.getByText("Acme Hosting")).toBeInTheDocument();
    expect(screen.queryByText("PH Panel")).not.toBeInTheDocument();
    expect(screen.queryByText("account")).not.toBeInTheDocument();
  });

  it("falls back to PH Panel without a brand name", () => {
    signIn("owner");
    renderSidebar("/");
    expect(screen.getByText("PH Panel")).toBeInTheDocument();
  });

  it("splits the owner menu into five named groups", () => {
    signIn("owner");
    renderSidebar("/");

    const nav = screen.getByRole("navigation");
    for (const heading of ["Customers", "Hosting", "Fleet", "Operations", "Branding"]) {
      expect(within(nav).getByText(heading)).toBeInTheDocument();
    }
    const order = nav.textContent ?? "";
    expect(order.indexOf("Updates")).toBeLessThan(order.indexOf("Operations"));
    expect(order.indexOf("Operations")).toBeLessThan(order.indexOf("Alerts"));
    expect(order.indexOf("Alerts")).toBeLessThan(order.indexOf("Branding"));
    expect(within(nav).getByRole("link", { name: "Mail queue" })).toHaveAttribute("href", "/mail-ops");
    expect(within(nav).getByRole("link", { name: "Audit log" })).toHaveAttribute("href", "/audit-log");
  });

  it.each([
    ["/cpanel-migrations", "Migrations"],
    ["/account-migrations", "Migrations"],
    ["/providers", "Nodes"],
    ["/tenants/t-1/restore", "Backups"],
    ["/fleet/alerts/channels", "Alerts"],
  ])("highlights the parent entry on %s", (path, label) => {
    signIn("owner");
    renderSidebar(path);
    expect(screen.getByRole("link", { name: label })).toHaveClass("font-medium");
    expect(screen.getByRole("link", { name: "Dashboard" })).not.toHaveClass("font-medium");
  });

  it("lets a customer in simple mode reveal the full menu and go back", async () => {
    const user = userEvent.setup();
    signIn("account");
    usePreferencesStore.setState({ uiMode: "simple" });
    renderSidebar("/", "account");

    expect(screen.queryByRole("link", { name: "Databases" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show all features" }));

    expect(screen.getByRole("link", { name: "Databases" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Backups" })).toBeInTheDocument();
    expect(prefsApi.set).toHaveBeenCalledWith("phpanel", { ui_mode: JSON.stringify("advanced") });

    await user.click(screen.getByRole("button", { name: "Simple view" }));
    expect(screen.queryByRole("link", { name: "Databases" })).not.toBeInTheDocument();
  });

  it("offers no menu switch to owners and resellers", () => {
    signIn("owner");
    renderSidebar("/");
    expect(screen.queryByRole("button", { name: "Simple view" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Show all features" })).not.toBeInTheDocument();
  });
});

describe("TopBar", () => {
  function renderTopBar() {
    return render(<TooltipProvider><TopBar showMenuButton onMenuClick={() => {}} /></TooltipProvider>);
  }

  it("names the menu and sign-out buttons", async () => {
    signIn("owner");
    renderTopBar();
    expect(screen.getByRole("button", { name: "Open menu" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument();
    await screen.findByText("Acme Hosting");
  });

  it("names a logo that comes without a brand name", async () => {
    whitelabelApi.getEffective.mockResolvedValue({ ...brand, brand_name: "", logo_url: "https://cdn.example.test/logo.png" });
    signIn("owner");
    renderTopBar();
    expect(await screen.findByRole("img", { name: "Logo" })).toBeInTheDocument();

    await act(async () => { await i18n.changeLanguage("ro"); });
    try {
      expect(screen.getByRole("img", { name: "Siglă" })).toBeInTheDocument();
    } finally {
      await act(async () => { await i18n.changeLanguage("en"); });
    }
  });

  it.each([
    ["owner", "Administrator"],
    ["reseller", "Reseller"],
    ["account", "Customer"],
  ] as const)("shows the %s role as %s", async (role, label) => {
    signIn(role);
    renderTopBar();
    expect(screen.getByText(label)).toBeInTheDocument();
    if (label.toLowerCase() !== role) expect(screen.queryByText(role)).not.toBeInTheDocument();
    await screen.findByText("Acme Hosting");
  });
});

describe("AppShell", () => {
  it.each([
    ["/fleet/alerts", "Alerts - Acme Hosting"],
    ["/cpanel-migrations", "Migrations - Acme Hosting"],
    ["/settings", "Settings - Acme Hosting"],
    ["/", "Dashboard - Acme Hosting"],
    ["/somewhere-else", "Acme Hosting"],
  ])("titles the tab for %s", async (path, title) => {
    signIn("owner");
    document.title = "PH Panel Admin";
    const view = renderShell(path);

    await waitFor(() => expect(document.title).toBe(title));
    // The sidebar header carries the same brand.
    expect(within(screen.getByRole("complementary")).getByText("Acme Hosting")).toBeInTheDocument();

    view.unmount();
    expect(document.title).toBe("PH Panel Admin");
  });

  // Hidden inputs of switches are absolutely positioned: without a positioned
  // scroll area they stretch the document and the whole shell scrolls away.
  it("contains the page scroll and keeps the dark menu's scrollbar dark", () => {
    signIn("owner");
    renderShell("/");
    expect(screen.getByRole("main")).toHaveClass("relative", "overflow-auto");
    expect(screen.getByRole("complementary")).toHaveClass("scheme-dark");
  });

  it("titles a page that simple mode hides from the menu", async () => {
    signIn("account");
    usePreferencesStore.setState({ uiMode: "simple" });
    renderShell("/databases", "account");
    await waitFor(() => expect(document.title).toBe("Databases - Acme Hosting"));
  });

  it("stops impersonating once from a labelled button", async () => {
    const user = userEvent.setup();
    signIn("account");
    let finish = () => {};
    const stopImpersonating = vi.fn(() => new Promise<void>((resolve) => { finish = resolve; }));
    useAuthStore.setState({ isImpersonating: true, impersonationReturnUrl: "#operator", stopImpersonating });
    renderShell("/");

    expect(screen.getByText("You are impersonating dana.")).toBeInTheDocument();
    const stop = screen.getByRole("button", { name: "Stop impersonating" });
    expect(stop).toHaveTextContent("Stop impersonating");
    await user.dblClick(stop);

    expect(stopImpersonating).toHaveBeenCalledTimes(1);
    expect(stop).toBeDisabled();
    expect(stop).toHaveTextContent("Returning to your account...");

    await act(async () => finish());
    await waitFor(() => expect(window.location.hash).toBe("#operator"));
  });

  it("renders toasts in the chosen theme", async () => {
    signIn("owner");
    usePreferencesStore.setState({ theme: "dark" });
    renderShell("/");

    act(() => { toast.success("Saved"); });
    await screen.findByText("Saved");
    expect(document.querySelector("[data-sonner-toaster]")).toHaveAttribute("data-sonner-theme", "dark");
  });

  it("names the mobile navigation sheet", async () => {
    const user = userEvent.setup();
    stubViewport(false);
    signIn("owner");
    renderShell("/");

    await user.click(screen.getByRole("button", { name: "Open menu" }));
    expect(await screen.findByRole("dialog", { name: "Navigation" })).toBeInTheDocument();
  });
});

describe("the shell in Romanian", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("ro");
  });

  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it.each([
    ["owner", "admin", [
      "Panou de control", "Conturi", "Reselleri", "Planuri", "Migrări", "Domenii", "Emailuri", "Coada de mail", "DNS",
      "Runtime-uri", "Aplicații", "Backup-uri", "Noduri", "Starea flotei", "Clustere de baze de date", "Evenimente noduri",
      "Resurse orfane", "Actualizări", "Alerte", "Securitate", "Rapoarte", "Jurnale de conexiuni", "Jurnal de audit",
      "Integrări de facturare", "Webhook-uri", "Whitelabel", "Setări",
    ]],
    ["reseller", "account", [
      "Panou de control", "Planuri", "Conturi", "Domenii", "Email", "Migrări cPanel", "Jurnal de audit", "Whitelabel", "Setări",
    ]],
    ["account", "account", [
      "Panou de control", "Domenii", "Email", "Baze de date", "Backup-uri", "Runtime", "Sarcini cron", "Git", "Webhook-uri",
      "Tokenuri API", "Aplicații", "Setări",
    ]],
  ] as const)("names every entry of the %s menu", (role, app, labels) => {
    signIn(role);
    renderSidebar("/", app);

    expect(screen.getAllByRole("link").map((link) => link.textContent)).toEqual(labels);
    if (role === "owner") {
      for (const heading of ["Clienți", "Găzduire", "Infrastructură", "Operațiuni", "Brand"]) {
        expect(screen.getByText(heading)).toBeInTheDocument();
      }
    }
    if (role === "account") expect(screen.getByRole("button", { name: "Vizualizare simplă" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("offers the full menu from simple mode", () => {
    signIn("account");
    usePreferencesStore.setState({ uiMode: "simple" });
    renderSidebar("/", "account");

    expect(screen.getByRole("button", { name: "Afișați toate funcțiile" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });

  it("translates the top bar, the sign-out dialog and the impersonation strip", async () => {
    const user = userEvent.setup();
    stubViewport(false);
    signIn("account");
    useAuthStore.setState({ isImpersonating: true });
    renderShell("/", "account");

    expect(screen.getByText("Lucrați în contul utilizatorului dana.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Opriți impersonarea" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Deschideți meniul" })).toBeInTheDocument();
    expect(screen.getByText("Client")).toBeInTheDocument();
    await screen.findByText("Acme Hosting");

    await user.click(screen.getByRole("button", { name: "Deconectați-vă" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Vă deconectați?" });
    expect(within(dialog).getByText("Va trebui să vă autentificați din nou pentru a accesa panoul.")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Anulați" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
    expect(document.body.textContent).not.toMatch(/Sign out|Open menu|impersonat/i);
  });
});
