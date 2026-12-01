/**
 * ImpersonateHandoffPage tests.
 *
 * The page is the cross-origin landing route for impersonation: it
 * exchanges the one-time code in the URL for a tenant session, stores
 * it, and redirects to the tenant dashboard. We mock the auth API and
 * drive the real auth store, asserting the resulting state + navigation.
 * The server side of the exchange is covered by the Go integration test.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { StrictMode } from "react";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Routes, Route } from "react-router";

const { mockHandoff, mockLogout } = vi.hoisted(() => ({
  mockHandoff: vi.fn(),
  mockLogout: vi.fn(),
}));
vi.mock("@phpanel/core-shared/lib/api/auth", () => ({
  impersonationHandoff: mockHandoff,
  logout: mockLogout,
}));

import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";
import { ImpersonateHandoffPage } from "./ImpersonateHandoffPage";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

function userFixture(overrides: Partial<User>): User {
  return {
    id: "user-1",
    email: "user@example.test",
    username: "user",
    role: "account",
    display_name: "User",
    status: "active",
    totp_enabled: false,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function renderAt(entry: string, { strict = false } = {}) {
  const tree = (
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/impersonate" element={<ImpersonateHandoffPage />} />
        <Route path="/" element={<div>TENANT HOME</div>} />
        <Route path="/login" element={<div>LOGIN PAGE</div>} />
      </Routes>
    </MemoryRouter>
  );
  return render(strict ? <StrictMode>{tree}</StrictMode> : tree);
}

beforeEach(() => {
  mockHandoff.mockReset();
  mockLogout.mockReset();
  mockLogout.mockResolvedValue({ data: undefined });
  window.sessionStorage.clear();
  useAuthStore.setState({
    user: null,
    accessToken: null,
    refreshToken: null,
    isAuthenticated: false,
    isImpersonating: false,
    impersonationReturnUrl: null,
  });
});

describe("ImpersonateHandoffPage", () => {
  it("exchanges the code, stores the tenant session, and lands on the dashboard", async () => {
    mockHandoff.mockResolvedValueOnce({
      data: {
        user: { id: "tenant-1", username: "tenant1", role: "account" },
        access_token: "acc",
        refresh_token: "ref",
        return_url: "https://admin.example",
      },
    });

    renderAt("/impersonate?code=valid-code");

    await waitFor(() => expect(screen.getByText("TENANT HOME")).toBeInTheDocument());
    expect(mockHandoff).toHaveBeenCalledWith("valid-code");

    const state = useAuthStore.getState();
    expect(state.isImpersonating).toBe(true);
    expect(state.isAuthenticated).toBe(true);
    expect(state.user?.id).toBe("tenant-1");
    expect(state.accessToken).toBe("acc");
    expect(state.impersonationReturnUrl).toBe("https://admin.example");
  });

  it("exchanges the single-use code exactly once under StrictMode", async () => {
    mockHandoff.mockResolvedValue({
      data: {
        user: { id: "tenant-1", username: "x", role: "account" },
        access_token: "acc",
        refresh_token: "ref",
        return_url: "https://admin.example",
      },
    });

    renderAt("/impersonate?code=once", { strict: true });

    await waitFor(() => expect(screen.getByText("TENANT HOME")).toBeInTheDocument());
    expect(mockHandoff).toHaveBeenCalledTimes(1);
  });

  it("restores a same-origin reseller session when impersonation stops", async () => {
    useAuthStore.setState({
      user: userFixture({
        id: "reseller-1",
        email: "reseller@example.test",
        username: "reseller",
        role: "reseller",
      }),
      accessToken: "reseller-access",
      refreshToken: "reseller-refresh",
      isAuthenticated: true,
      isImpersonating: false,
      impersonationReturnUrl: null,
    });
    useAuthStore.getState().prepareImpersonationHandoff(window.location.origin);
    mockHandoff.mockResolvedValueOnce({
      data: {
        user: { id: "tenant-1", username: "tenant", role: "account" },
        access_token: "tenant-access",
        refresh_token: "tenant-refresh",
        return_url: window.location.origin,
      },
    });

    renderAt("/impersonate?code=same-origin");
    await waitFor(() => expect(screen.getByText("TENANT HOME")).toBeInTheDocument());

    expect(useAuthStore.getState().user?.id).toBe("tenant-1");
    await useAuthStore.getState().stopImpersonating();

    const state = useAuthStore.getState();
    expect(state.isAuthenticated).toBe(true);
    expect(state.isImpersonating).toBe(false);
    expect(state.user?.id).toBe("reseller-1");
    expect(state.accessToken).toBe("reseller-access");
    expect(state.refreshToken).toBe("reseller-refresh");
    expect(state.impersonationReturnUrl).toBeNull();
    expect(mockLogout).toHaveBeenCalledWith("tenant-refresh");
  });

  it("does not restore stale same-origin state for owner handoffs", async () => {
    useAuthStore.setState({
      user: userFixture({
        id: "reseller-1",
        email: "reseller@example.test",
        username: "reseller",
        role: "reseller",
      }),
      accessToken: "reseller-access",
      refreshToken: "reseller-refresh",
      isAuthenticated: true,
      isImpersonating: false,
      impersonationReturnUrl: null,
    });
    useAuthStore.getState().prepareImpersonationHandoff(window.location.origin);
    mockHandoff.mockResolvedValueOnce({
      data: {
        user: { id: "tenant-1", username: "tenant", role: "account" },
        access_token: "tenant-access",
        refresh_token: "tenant-refresh",
        return_url: "https://admin.example",
      },
    });

    renderAt("/impersonate?code=owner-origin");
    await waitFor(() => expect(screen.getByText("TENANT HOME")).toBeInTheDocument());

    await useAuthStore.getState().stopImpersonating();

    const state = useAuthStore.getState();
    expect(state.isAuthenticated).toBe(false);
    expect(state.isImpersonating).toBe(false);
    expect(state.user).toBeNull();
    expect(state.accessToken).toBeNull();
    expect(state.refreshToken).toBeNull();
    expect(state.impersonationReturnUrl).toBeNull();
    expect(mockLogout).toHaveBeenCalledWith("tenant-refresh");
  });

  it("shows a loader while the code is exchanged", async () => {

    mockHandoff.mockReturnValue(new Promise(() => {}));

    renderAt("/impersonate?code=abc");


    expect(await screen.findByRole("status")).toHaveTextContent("Starting impersonation session...");

  });


  it("shows an error state when the code is missing", async () => {
    renderAt("/impersonate");
    await waitFor(() =>
      expect(screen.getByText("Impersonation link expired")).toBeInTheDocument(),
    );
    expect(mockHandoff).not.toHaveBeenCalled();
    expect(useAuthStore.getState().isImpersonating).toBe(false);
  });

  it("shows an error state when the exchange fails", async () => {
    mockHandoff.mockRejectedValueOnce(new Error("invalid_handoff_code"));
    renderAt("/impersonate?code=dead");
    await waitFor(() =>
      expect(screen.getByText("Impersonation link expired")).toBeInTheDocument(),
    );
    expect(useAuthStore.getState().isImpersonating).toBe(false);
  });
});

describe("ImpersonateHandoffPage in Romanian", () => {
  it("translates the loader and the failed handoff", async () => {
    await i18n.changeLanguage("ro");
    try {
      mockHandoff.mockReturnValue(new Promise(() => {}));
      const loading = renderAt("/impersonate?code=abc");
      expect(await screen.findByRole("status")).toHaveTextContent("Se pornește sesiunea de impersonare...");
      expect(rawKeys()).toEqual([]);
      loading.unmount();

      renderAt("/impersonate");
      expect(await screen.findByText("Linkul de impersonare a expirat")).toBeInTheDocument();
      expect(screen.getByText("Acest link de impersonare nu este valid sau a fost deja folosit. Reveniți și porniți din nou impersonarea.")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Înapoi la autentificare" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
