/**
 * Client sign-in page.
 *
 * The panel has no password reset, so the provider's contact details are the
 * only help a locked-out customer gets. They must show at every width.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { Toaster, toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { useWhitelabelStore } from "@phpanel/core-shared/stores/whitelabel.store";

import { LoginPage } from "./LoginPage";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const authStart = useAuthStore.getState();
const brandStart = useWhitelabelStore.getState();

function renderLogin(contact: { contact_email?: string; contact_phone?: string; contact_url?: string } = {}) {
  useWhitelabelStore.setState({
    settings: {
      brand_name: "Acme Hosting", logo_url: "", primary_color: "", client_url_path: "",
      contact_email: "", contact_phone: "", contact_url: "", ...contact,
    },
    fetchPublic: async () => {},
  });
  return render(<MemoryRouter><LoginPage /></MemoryRouter>);
}

function Where() {
  const location = useLocation();
  return <div>at {location.pathname + location.search}</div>;
}

// Opens the sign-in page the way the guard or an ended session does.
function renderLoginAt(entry: string | { pathname: string; search?: string; state?: unknown }) {
  useWhitelabelStore.setState({ settings: null, fetchPublic: async () => {} });
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  // The toaster follows the system theme, which jsdom cannot report.
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
});

afterEach(async () => {
  vi.unstubAllGlobals();
  useAuthStore.setState(authStart, true);
  useWhitelabelStore.setState(brandStart, true);
  await i18n.changeLanguage("en");
});

describe("client sign-in page", () => {
  it("shows the provider's contact details under the form at every width", () => {
    renderLogin({ contact_email: "help@acme.test", contact_phone: "+40 700 000 000", contact_url: "https://acme.test/support" });

    const help = screen.getByText("Forgot your password or cannot sign in? Contact support:").parentElement!;
    expect(within(help).getByRole("link", { name: "help@acme.test" })).toHaveAttribute("href", "mailto:help@acme.test");
    expect(within(help).getByRole("link", { name: "+40 700 000 000" })).toHaveAttribute("href", "tel:+40 700 000 000");
    expect(within(help).getByRole("link", { name: "acme.test" })).toHaveAttribute("href", "https://acme.test/support");
    // The side panel is hidden below the lg breakpoint.
    expect(help.closest(".hidden")).toBeNull();
    expect(screen.getAllByRole("link", { name: "help@acme.test" })).toHaveLength(1);
  });

  it("shows no contact line when the provider set no contact details", () => {
    renderLogin();

    expect(screen.queryByText(/Forgot your password/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("announces a failed sign-in", () => {
    useAuthStore.setState({ error: "Invalid username or password" });
    renderLogin();

    expect(screen.getByRole("alert")).toHaveTextContent("Invalid username or password");
  });

  it("clears a rejected 2FA code and puts the cursor back in the first box", async () => {
    const user = userEvent.setup();
    const verify2FA = vi.fn(async () => {
      useAuthStore.setState({ isLoading: true, error: null });
      await Promise.resolve();
      useAuthStore.setState({ isLoading: false, error: "Invalid code" });
    });
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", verify2FA });
    renderLogin();

    await user.type(screen.getByLabelText("Digit 1"), "123456");

    expect(await screen.findByRole("alert")).toHaveTextContent("Invalid code");
    expect(verify2FA).toHaveBeenCalledExactlyOnceWith("123456");
    await waitFor(() => expect(screen.getByLabelText("Digit 1")).toHaveFocus());
    for (const digit of within(screen.getByRole("group")).getAllByRole("textbox")) expect(digit).toHaveValue("");
  });

  it("names the backup code field", async () => {
    const user = userEvent.setup();
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge" });
    renderLogin();

    await user.click(screen.getByRole("button", { name: "Use a backup code instead" }));

    expect(screen.getByRole("textbox", { name: "Enter backup code" })).toHaveFocus();
  });

  it("explains the backup code step and offers to sign in, not to enable 2FA", async () => {
    const user = userEvent.setup();
    const verify2FA = vi.fn(async () => {});
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", verify2FA });
    renderLogin();

    await user.click(screen.getByRole("button", { name: "Use a backup code instead" }));

    expect(screen.getByText(/Enter one of the backup codes you saved/)).toBeInTheDocument();
    expect(screen.queryByText("Use a backup code instead")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Verify and enable" })).not.toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "Enter backup code" }), "abcd-efgh");
    await user.click(screen.getByRole("button", { name: "Sign in" }));

    expect(verify2FA).toHaveBeenCalledExactlyOnceWith("abcd-efgh");
  });

  it("returns to the page the visitor asked for after sign-in", async () => {
    renderLoginAt({ pathname: "/login", state: { from: { pathname: "/domains", search: "?tab=dns" } } });
    expect(screen.getByLabelText("Username")).toBeInTheDocument();

    useAuthStore.setState({ isAuthenticated: true });

    expect(await screen.findByText("at /domains?tab=dns")).toBeInTheDocument();
  });

  it("returns to the page an ended session left, and never to another site", async () => {
    const first = renderLoginAt("/login?reason=expired&next=%2Femail%3Ftab%3Dforwarders");
    useAuthStore.setState({ isAuthenticated: true });
    expect(await screen.findByText("at /email?tab=forwarders")).toBeInTheDocument();
    first.unmount();

    renderLoginAt("/login?next=%2F%2Fevil.example");
    expect(await screen.findByText("at /")).toBeInTheDocument();
  });

  it("says the session ended when that is why the visitor is here", () => {
    renderLoginAt("/login?reason=expired&next=%2Femail");

    expect(screen.getByRole("status")).toHaveTextContent("Your session has ended. Sign in again.");
  });

  it("shows no session notice on a plain visit or next to a sign-in error", () => {
    const plain = renderLoginAt("/login");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    plain.unmount();

    useAuthStore.setState({ error: "Invalid username or password" });
    renderLoginAt("/login?reason=expired");
    expect(screen.getByRole("alert")).toHaveTextContent("Invalid username or password");
    expect(screen.queryByText("Your session has ended. Sign in again.")).not.toBeInTheDocument();
  });

  it("still shows a message raised just before the panel signed the customer out", async () => {
    // Stands in for AppShell, which holds the signed-in toaster and unmounts on sign-out.
    const shell = render(<Toaster />);
    toast.success("Password changed. Sign in again with your new password.");
    expect(await screen.findByText(/Password changed/)).toBeInTheDocument();
    shell.unmount();
    expect(screen.queryByText(/Password changed/)).not.toBeInTheDocument();

    renderLogin();

    expect(await screen.findByText("Password changed. Sign in again with your new password.")).toBeInTheDocument();
  });

  it("translates the copyright line", async () => {
    await i18n.changeLanguage("ro");
    renderLogin();

    expect(screen.getByText(new RegExp(`© ${new Date().getFullYear()} Acme Hosting\\. Toate drepturile rezervate\\.`))).toBeInTheDocument();
    expect(screen.queryByText(/All rights reserved/)).not.toBeInTheDocument();
  });

  it("is translated to Romanian", async () => {
    const user = userEvent.setup();
    await i18n.changeLanguage("ro");
    renderLogin({ contact_email: "help@acme.test" });

    expect(screen.getByRole("heading", { name: "Autentificați-vă în contul dumneavoastră" })).toBeInTheDocument();
    expect(screen.getByText("Introduceți numele de utilizator și parola pentru a continua")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Panoul dumneavoastră de găzduire" })).toBeInTheDocument();
    expect(screen.getByText("Gestionați site-urile, emailul și bazele de date dintr-un singur loc.")).toBeInTheDocument();
    expect(screen.getByLabelText("Nume de utilizator")).toHaveAttribute("placeholder", "Introduceți numele de utilizator");
    expect(screen.getByLabelText("Parolă")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Autentificați-vă" })).toBeInTheDocument();
    expect(screen.getByText("Ați uitat parola sau nu vă puteți autentifica? Contactați echipa de suport:")).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);

    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge" });
    await user.click(await screen.findByRole("button", { name: "Folosiți un cod de rezervă" }));
    expect(screen.getByText(/^Introduceți unul dintre codurile de rezervă/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Autentificați-vă" })).toBeDisabled();
    expect(rawKeys()).toEqual([]);
  });
});

it("keeps the default illustration off a provider-branded sign-in page", () => {
  const own = renderLogin();
  expect(own.container.querySelector(".panel-art")).toBeNull();
  own.unmount();
  const plain = renderLoginAt("/login");
  expect(plain.container.querySelector(".panel-art")).toHaveAttribute("aria-hidden", "true");
});
