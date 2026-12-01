import { useState } from "react";
import { act, cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, expect, it } from "vitest";
import { AuthGuard } from "@phpanel/core-shared/guards/AuthGuard";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";

function user(id: string): User {
  return {
    id, username: id, email: `${id}@example.com`, role: "account",
    display_name: id, status: "active", totp_enabled: false,
    created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
  };
}

function AccountPage() {
  const [loadedFor] = useState(() => useAuthStore.getState().user?.id);
  return <div>Account data for {loadedFor}</div>;
}

afterEach(() => {
  cleanup();
  useAuthStore.setState({ user: null, isAuthenticated: false });
  localStorage.clear();
});

it("discards the previous account's page state after a cross-tab account switch", async () => {
  useAuthStore.setState({ user: user("first"), isAuthenticated: true });
  render(
    <MemoryRouter>
      <Routes>
        <Route element={<AuthGuard />}>
          <Route path="/" element={<AccountPage />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );
  expect(screen.getByText("Account data for first")).toBeInTheDocument();

  await act(async () => {
    const stored = JSON.stringify({ state: { user: user("second"), isAuthenticated: true }, version: 0 });
    localStorage.setItem("phpanel-auth", stored);
    window.dispatchEvent(new StorageEvent("storage", { key: "phpanel-auth", newValue: stored }));
  });

  expect(screen.queryByText("Account data for first")).not.toBeInTheDocument();
  expect(screen.getByText("Account data for second")).toBeInTheDocument();
});

function LoginProbe() {
  const from = (useLocation().state as { from?: { pathname: string; search: string } } | null)?.from;
  return <div>Sign in to return to {from?.pathname}{from?.search}</div>;
}

it("tells the login page which page a signed-out visitor asked for", () => {
  render(
    <MemoryRouter initialEntries={["/domains/abc?tab=dns"]}>
      <Routes>
        <Route path="/login" element={<LoginProbe />} />
        <Route element={<AuthGuard />}>
          <Route path="/domains/:id" element={<AccountPage />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );

  expect(screen.getByText("Sign in to return to /domains/abc?tab=dns")).toBeInTheDocument();
});

// The next person to sign in on this browser may be someone else.
it("does not send the next sign-in to the page the previous user signed out from", () => {
  useAuthStore.setState({ user: user("first"), isAuthenticated: true });
  render(
    <MemoryRouter initialEntries={["/domains/abc?tab=dns"]}>
      <Routes>
        <Route path="/login" element={<LoginProbe />} />
        <Route element={<AuthGuard />}>
          <Route path="/domains/:id" element={<AccountPage />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  );
  expect(screen.getByText("Account data for first")).toBeInTheDocument();

  act(() => useAuthStore.setState({ user: null, isAuthenticated: false }));

  expect(screen.getByText("Sign in to return to")).toBeInTheDocument();
});
