import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { Toaster, toast } from "sonner";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

import { LoginPage } from "./LoginPage";

const initialAuth = useAuthStore.getState();

afterEach(() => {
  useAuthStore.setState(initialAuth, true);
});

function renderLogin() {
  return render(
    <MemoryRouter initialEntries={["/login"]}>
      <LoginPage />
    </MemoryRouter>,
  );
}

// Renders the login route next to a marker that prints where the router went.
function renderLoginAt(entry: string | { pathname: string; state: unknown }) {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="*" element={<LocationMarker />} />
      </Routes>
    </MemoryRouter>,
  );
}

function LocationMarker() {
  const location = useLocation();
  return <p>at {location.pathname + location.search}</p>;
}

const owner = { id: "u1", username: "root", role: "owner" } as NonNullable<ReturnType<typeof useAuthStore.getState>["user"]>;

function digitBoxes() {
  return [1, 2, 3, 4, 5, 6].map((n) => screen.getByLabelText(`Digit ${n}`) as HTMLInputElement);
}

describe("LoginPage", () => {
  it("still shows a message raised just before the panel signed the operator out", async () => {
    // Stands in for AppShell, which holds the signed-in toaster and
    // unmounts with it on logout.
    const shell = render(<Toaster />);
    toast.success("Password changed. Sign in again with your new password.");
    expect(await screen.findByText(/Password changed/)).toBeInTheDocument();
    shell.unmount();
    expect(screen.queryByText(/Password changed/)).not.toBeInTheDocument();

    render(
      <MemoryRouter initialEntries={["/login"]}>
        <LoginPage />
      </MemoryRouter>,
    );

    expect(await screen.findByText("Password changed. Sign in again with your new password.")).toBeInTheDocument();
    expect(screen.getByLabelText("Username")).toBeInTheDocument();
  });

  it("clears a refused 2FA code so the next digit does not send it again", async () => {
    const verify2FA = vi.fn(async () => {
      useAuthStore.setState({ error: "Invalid verification code" });
    });
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", verify2FA });
    renderLogin();

    await userEvent.type(screen.getByLabelText("Digit 1"), "123456");

    await waitFor(() => expect(verify2FA).toHaveBeenCalledTimes(1));
    expect(verify2FA).toHaveBeenCalledWith("123456");
    await waitFor(() => expect(digitBoxes().map((box) => box.value).join("")).toBe(""));
    expect(screen.getByRole("alert")).toHaveTextContent("Invalid verification code");
    expect(screen.getByLabelText("Digit 1")).toHaveFocus();

    await userEvent.keyboard("7");
    expect(screen.getByLabelText("Digit 1")).toHaveValue("7");
    expect(verify2FA).toHaveBeenCalledTimes(1);
  });

  it("announces a sign-in error", () => {
    useAuthStore.setState({ error: "Invalid credentials" });
    renderLogin();

    expect(screen.getByRole("alert")).toHaveTextContent("Invalid credentials");
  });

  it("asks for a backup code in plain words and signs in with it", async () => {
    const verify2FA = vi.fn(async () => undefined);
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", verify2FA });
    renderLogin();

    await userEvent.click(screen.getByRole("button", { name: "Use a backup code instead" }));

    expect(screen.getByText(/Enter one of the backup codes you saved/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Verify and enable" })).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Enter backup code"), "abcd-1234");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));

    expect(verify2FA).toHaveBeenCalledWith("abcd-1234");
  });

  it("returns a signed-in owner to the page the guard bounced them from", () => {
    useAuthStore.setState({ isAuthenticated: true, user: owner });
    renderLoginAt({ pathname: "/login", state: { from: { pathname: "/backups", search: "?q=1" } } });

    expect(screen.getByText("at /backups?q=1")).toBeInTheDocument();
  });

  it("returns a signed-in owner to the page an expired session left", () => {
    useAuthStore.setState({ isAuthenticated: true, user: owner });
    renderLoginAt("/login?reason=expired&next=%2Fnodes%2Fn1");

    expect(screen.getByText("at /nodes/n1")).toBeInTheDocument();
  });

  it("does not follow a return address on another site", () => {
    useAuthStore.setState({ isAuthenticated: true, user: owner });
    renderLoginAt("/login?next=%2F%2Fevil.example");

    expect(screen.getByText("at /")).toBeInTheDocument();
  });

  it("says the session ended when the panel sent the operator here for that", () => {
    renderLoginAt("/login?reason=expired&next=%2Fnodes");

    expect(screen.getByRole("status")).toHaveTextContent("Your session has ended. Sign in again.");
  });

  it("shows no session notice on a plain visit, and a sign-in error replaces it", () => {
    const plain = renderLoginAt("/login");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    plain.unmount();

    useAuthStore.setState({ error: "Invalid credentials" });
    renderLoginAt("/login?reason=expired");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("Invalid credentials");
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderLoginAt("/login?reason=expired");

      expect(screen.getByRole("heading", { name: "Autentificați-vă în contul dumneavoastră" })).toBeInTheDocument();
      expect(screen.getByText("Sunt necesare datele de acces de administrator")).toBeInTheDocument();
      expect(screen.getByLabelText("Nume de utilizator")).toHaveAttribute(
        "placeholder", "Introduceți numele de utilizator",
      );
      expect(screen.getByLabelText("Parolă")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Autentificați-vă" })).toBeInTheDocument();
      expect(screen.getByRole("status")).toHaveTextContent("Sesiunea s-a încheiat. Autentificați-vă din nou.");
      expect(
        screen.getByText("Gestionați planurile, resellerii, nodurile și setările întregului sistem dintr-un singur loc."),
      ).toBeInTheDocument();
      expect(screen.getByRole("region", { name: /^Notificări/ })).toBeInTheDocument();
      for (const english of ["Username", "Password", "Sign in", "Administration"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("asks for the second factor in Romanian", async () => {
    useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", isLoading: true });
    await i18n.changeLanguage("ro");
    try {
      renderLogin();

      expect(screen.getByRole("heading", { name: "Autentificare cu doi factori" })).toBeInTheDocument();
      expect(screen.getByText("Introduceți codul din 6 cifre din aplicația de autentificare")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);

      await userEvent.click(screen.getByRole("button", { name: "Folosiți un cod de rezervă" }));
      expect(screen.getByLabelText("Introduceți codul de rezervă")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Se autentifică..." })).toBeDisabled();
      expect(screen.getByRole("button", { name: "Înapoi la autentificare" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

it("keeps the admin illustration decorative", () => {
  const { container } = renderLoginAt("/login");
  expect(container.querySelector(".panel-art")).toHaveAttribute("aria-hidden", "true");
});
