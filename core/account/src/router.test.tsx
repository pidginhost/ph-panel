import { AccountKindContext } from "@phpanel/core-shared/lib/account-kind";
import { Sidebar } from "@phpanel/core-shared/components/layout/Sidebar";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";

const accountProfile = vi.hoisted(() => vi.fn(async (): Promise<{ data: { id?: string; kind?: string; billing_hold?: boolean } }> => ({ data: { kind: "hosting" } })));
vi.mock("./lib/api/account", async importOriginal => ({
  ...await importOriginal<typeof import("./lib/api/account")>(),
  accountProfile,
}));

vi.mock("@phpanel/core-shared/components/layout/AppShell", async () => {
  const { Outlet } = await import("react-router");
  return { AppShell: ({ notice }: { notice?: React.ReactNode }) => <main>{notice}<Outlet /></main> };
});
vi.mock("./pages/DashboardPage", () => ({ DashboardPage: () => <div>dashboard</div> }));
vi.mock("./pages/account/DomainsPage", () => ({ DomainsPage: () => <div>account domains</div> }));
vi.mock("./pages/SettingsPage", () => ({ SettingsPage: () => <div>settings</div> }));
vi.mock("./pages/auth/LoginPage", () => ({ LoginPage: () => <div>sign in</div> }));
vi.mock("./pages/account/CronPage", () => ({ CronPage: () => { throw new Error("render failed"); } }));

import { AccountRouter } from "./router";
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

function open(path: string, role: User["role"]) {
  signIn(role);
  window.history.pushState({}, "", path);
  render(<AccountRouter />);
}

afterEach(() => {
  cleanup();
  useAuthStore.setState({ isImpersonating: false });
  useAuthStore.setState({ user: null, isAuthenticated: false });
});

// Account pages call /api/account/*, which refuses every other role.
it("sends a reseller who opens an account page back to the dashboard", async () => {
  open("/domains", "reseller");

  expect(await screen.findByText("dashboard")).toBeInTheDocument();
  expect(screen.queryByText("account domains")).not.toBeInTheDocument();
  expect(window.location.pathname).toBe("/");
});

it("keeps account pages open to account users", async () => {
  open("/domains", "account");

  expect(await screen.findByText("account domains")).toBeInTheDocument();
});

it("keeps settings open to resellers", async () => {
  open("/settings", "reseller");

  expect(await screen.findByText("settings")).toBeInTheDocument();
});

it("shows a not-found page inside the shell for an unknown address", async () => {
  open("/no-such-page", "account");

  const shell = await screen.findByRole("main");
  expect(await within(shell).findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
  expect(within(shell).getByRole("link", { name: "Go to the dashboard" })).toHaveAttribute("href", "/");
  expect(screen.queryByText("dashboard")).not.toBeInTheDocument();
  expect(window.location.pathname).toBe("/no-such-page");
});

it("sends a signed-out visitor on an unknown address to sign in", async () => {
  useAuthStore.setState({ user: null, isAuthenticated: false });
  window.history.pushState({}, "", "/no-such-page");
  render(<AccountRouter />);

  expect(await screen.findByText("sign in")).toBeInTheDocument();
  expect(window.location.pathname).toBe("/login");
});

it("shows a plain message and a way out when a page fails to render", async () => {
  const logged = vi.spyOn(console, "error").mockImplementation(() => {});
  open("/cron", "account");

  expect(await screen.findByRole("alert")).toHaveTextContent("This page hit an error and could not be shown.");
  expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Go to the dashboard" })).toHaveAttribute("href", "/");
  expect(screen.queryByText(/Unexpected Application Error/)).not.toBeInTheDocument();
  logged.mockRestore();
});

it("translates the not-found page and the page error to Romanian", async () => {
  const logged = vi.spyOn(console, "error").mockImplementation(() => {});
  await i18n.changeLanguage("ro");
  try {
    open("/no-such-page", "account");
    const shell = await screen.findByRole("main");
    expect(await within(shell).findByRole("heading", { name: "Pagina nu a fost găsită" })).toBeInTheDocument();
    expect(within(shell).getByText(/Verificați dacă este scrisă corect sau alegeți o pagină din meniu\./)).toBeInTheDocument();
    expect(within(shell).getByRole("link", { name: "Deschideți panoul de control" })).toHaveAttribute("href", "/");
    expect(rawKeys()).toEqual([]);
    cleanup();

    open("/cron", "account");
    expect(await screen.findByRole("alert")).toHaveTextContent("Această pagină a întâmpinat o eroare și nu a putut fi afișată.");
    expect(screen.getByRole("button", { name: "Reîncercați" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Deschideți panoul de control" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
    logged.mockRestore();
  }
});

it("opens the dashboard for an existing hosting profile without a kind", async () => {
  accountProfile.mockResolvedValueOnce({ data: { id: "legacy" } });
  open("/", "account");
  expect(await screen.findByText("dashboard")).toBeInTheDocument();
});

it("keeps unavailable deep links inside the shell and offers a way home", async () => {
  accountProfile.mockResolvedValueOnce({ data: { kind: "static" } });
  open("/email", "account");
  expect(await screen.findByText("This feature is not part of this plan.")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Go to the dashboard" })).toHaveAttribute("href", "/");
});

it("lists all static sections and omits the hosting tools", () => {
  signIn("account");
  render(<MemoryRouter><AccountKindContext value="static"><Sidebar app="account" /></AccountKindContext></MemoryRouter>);
  expect(screen.getAllByRole("link").map(link => link.getAttribute("href"))).toEqual([
    "/", "/domains", "/backups", "/webhooks", "/api-tokens", "/files", "/settings",
  ]);
});

it.each([true, false])("shows a private billing notice and refreshes it on focus (impersonating %s)", async (impersonating) => {
  useAuthStore.setState({ isImpersonating: impersonating });
  accountProfile.mockResolvedValueOnce({ data: { kind: "static", billing_hold: true } });
  open("/domains", "account");
  expect(await screen.findByText("account domains")).toBeInTheDocument();
  expect(screen.getByRole("status")).toHaveTextContent("Hosting is suspended by the billing system.");
  accountProfile.mockResolvedValueOnce({ data: { kind: "static", billing_hold: false } });
  window.dispatchEvent(new Event("focus"));
  await waitFor(() => expect(screen.queryByRole("status")).not.toBeInTheDocument());
});
