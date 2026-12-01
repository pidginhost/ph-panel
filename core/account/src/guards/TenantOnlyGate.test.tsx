import { afterEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import i18n from "@phpanel/core-shared/i18n";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";
import { TenantOnlyGate } from "./TenantOnlyGate";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const start = useAuthStore.getState();

function open(role: User["role"]) {
  useAuthStore.setState({ user: { id: "u1", username: "pat", role } as User, isAuthenticated: true });
  return render(
    <MemoryRouter>
      <Routes>
        <Route element={<TenantOnlyGate />}>
          <Route path="/" element={<div>customer pages</div>} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );
}

afterEach(async () => {
  useAuthStore.setState(start, true);
  await i18n.changeLanguage("en");
});

describe("TenantOnlyGate", () => {
  it("lets customers and resellers through", () => {
    open("account");

    expect(screen.getByText("customer pages")).toBeInTheDocument();
  });

  it("tells an administrator where to go, in plain words", () => {
    open("owner");

    expect(screen.queryByText("customer pages")).not.toBeInTheDocument();
    expect(screen.getByText("This is the customer panel")).toBeInTheDocument();
    expect(screen.getByText(/Open the admin panel to manage accounts, or sign out and sign in as a customer\./)).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/tenant/i);
    expect(screen.getByRole("link", { name: "Open admin panel" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument();
  });

  it("is translated", async () => {
    await i18n.changeLanguage("ro");
    open("owner");

    expect(screen.getByText("Acesta este panoul pentru clienți")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Deschideți panoul de administrare" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Deconectați-vă" })).toBeInTheDocument();
    expect(screen.getByText(/Sunteți autentificat cu un cont de administrator\./)).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  });
});
