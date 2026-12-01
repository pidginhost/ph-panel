/**
 * AdminRouter: an address that matches no page and a page that throws while
 * rendering must both show a message instead of a blank screen.
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const dashboard = vi.hoisted(() => ({ crash: false }));

// The real shell loads the sidebar, status bar and their data.
vi.mock("@phpanel/core-shared/components/layout/AppShell", async () => {
  const { Outlet } = await import("react-router");
  return { AppShell: () => <div data-testid="shell"><Outlet /></div> };
});

vi.mock("./pages/auth/LoginPage", () => ({ LoginPage: () => <div>login page</div> }));

vi.mock("./pages/DashboardPage", () => ({
  DashboardPage: () => {
    if (dashboard.crash) throw new Error("render failed");
    return <div>dashboard page</div>;
  },
}));

import { AdminRouter } from "./router";

const initialAuth = useAuthStore.getState();

function signIn() {
  useAuthStore.setState({
    isAuthenticated: true,
    user: {
      id: "u-1", email: "owner@example.test", username: "owner", role: "owner",
      display_name: "Owner", status: "active", totp_enabled: false, created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:00Z",
    },
  });
}

afterEach(() => {
  useAuthStore.setState(initialAuth, true);
  dashboard.crash = false;
  vi.restoreAllMocks();
});

describe("AdminRouter", () => {
  it("shows a not-found page inside the shell for an unknown address", async () => {
    signIn();
    window.history.pushState({}, "", "/nope");
    render(<AdminRouter />);

    const shell = await screen.findByTestId("shell");
    expect(within(shell).getByRole("heading", { name: "Page not found" })).toBeInTheDocument();
    expect(within(shell).getByRole("link", { name: "Go to the dashboard" })).toHaveAttribute("href", "/");
  });

  it("sends a signed-out visitor to the login page from an unknown address", async () => {
    window.history.pushState({}, "", "/nope");
    render(<AdminRouter />);

    expect(await screen.findByText("login page")).toBeInTheDocument();
  });

  it("shows a message with a retry when a page throws while rendering", async () => {
    vi.spyOn(console, "error").mockImplementation(() => undefined);
    signIn();
    dashboard.crash = true;
    window.history.pushState({}, "", "/");
    render(<AdminRouter />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("This page hit an error and could not be shown.");
    expect(screen.getByRole("link", { name: "Go to the dashboard" })).toHaveAttribute("href", "/");

    dashboard.crash = false;
    await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("dashboard page")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the not-found page and the crash message in Romanian", async () => {
    vi.spyOn(console, "error").mockImplementation(() => undefined);
    signIn();
    await i18n.changeLanguage("ro");
    try {
      window.history.pushState({}, "", "/nope");
      const notFound = render(<AdminRouter />);
      expect(await screen.findByRole("heading", { name: "Pagina nu a fost găsită" })).toBeInTheDocument();
      expect(screen.getByText(/Această adresă nu corespunde niciunei pagini\./)).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Deschideți panoul de control" })).toHaveAttribute("href", "/");
      expect(rawKeys()).toEqual([]);
      notFound.unmount();

      dashboard.crash = true;
      window.history.pushState({}, "", "/");
      render(<AdminRouter />);
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Această pagină a întâmpinat o eroare și nu a putut fi afișată.");
      expect(within(alert).getByRole("button", { name: "Reîncercați" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
