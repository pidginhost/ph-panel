// Login feature test.
//
// Drives the form with @testing-library/user-event so the assertions reflect
// what a screen reader (and a real user) would see: labelled inputs, an
// accessible submit button, and post-submit navigation. We mock `@/lib/rpc`
// to avoid touching `fetch`; the mock asserts that `call('Session/login',
// ...)` is invoked with the typed credentials and that a successful
// resolution drives the router to `/inbox`.
//
// React Router ships `MemoryRouter`, `Routes`, and `Route` from the
// `react-router` package — there is no `react-router-dom` peer.

import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { axe } from "vitest-axe";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Routes, Route } from "react-router";

const callMock = vi.fn();

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
  RpcError: class RpcError extends Error {
    public readonly method: string;
    public readonly detail: string;
    constructor(method: string, detail: string) {
      super(`${method}: ${detail}`);
      this.name = "RpcError";
      this.method = method;
      this.detail = detail;
    }
  },
}));

// Import the component AFTER vi.mock so the mock binding is the one Login
// resolves at module-eval time.
import Login from "./Login";
import { useAuth } from "./authStore";
import {
  THEME_CATALOGUE_QUERY_KEY,
  THEME_ID_PREF_QUERY_KEY,
  THEME_PREF_QUERY_KEY,
} from "@/app/theme";
import { COLLAPSED_FOLDERS_QUERY_KEY } from "@/features/inbox/collapsedFolders";

function renderLogin() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const invalidateQueries = vi.spyOn(qc, "invalidateQueries");
  const result = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/login"]}>
        <Routes>
          <Route path="/login" element={<Login />} />
          <Route path="/inbox" element={<div>Inbox here</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...result, invalidateQueries, queryClient: qc };
}

describe("Login", () => {
  beforeEach(() => {
    callMock.mockReset();
    useAuth.setState({ ownerEmail: null });
  });

  it("submits credentials and navigates to inbox", async () => {
    callMock.mockResolvedValueOnce({
      session_state: "S",
      email: "owner@example.com",
    });
    const user = userEvent.setup();
    renderLogin();
    await user.type(screen.getByLabelText(/email/i), "user@example.com");
    await user.type(screen.getByLabelText(/password/i), "hunter2");
    await user.click(screen.getByLabelText(/remember me/i));
    await user.click(screen.getByRole("button", { name: /sign in/i }));
    expect(await screen.findByText("Inbox here")).toBeInTheDocument();
    expect(callMock).toHaveBeenCalledWith("Session/login", {
      email: "user@example.com",
      password: "hunter2",
      remember: true,
    });
    expect(useAuth.getState().ownerEmail).toBe("owner@example.com");
  });

  it("refreshes tenant-scoped UI prefs after login", async () => {
    callMock.mockResolvedValueOnce({
      session_state: "S",
      email: "user@example.com",
    });
    const user = userEvent.setup();
    const { invalidateQueries, queryClient } = renderLogin();
    queryClient.setQueryData<string[]>(COLLAPSED_FOLDERS_QUERY_KEY, [
      "Projects",
    ]);
    await user.type(screen.getByLabelText(/email/i), "user@example.com");
    await user.type(screen.getByLabelText(/password/i), "hunter2");
    await user.click(screen.getByRole("button", { name: /sign in/i }));
    expect(await screen.findByText("Inbox here")).toBeInTheDocument();
    expect(queryClient.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([]);
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: COLLAPSED_FOLDERS_QUERY_KEY,
    });
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: THEME_PREF_QUERY_KEY,
    });
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: THEME_ID_PREF_QUERY_KEY,
    });
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: THEME_CATALOGUE_QUERY_KEY,
    });
  });

  it("has no detectable accessibility violations", async () => {
    const { container } = renderLogin();
    expect(await axe(container)).toHaveNoViolations();
  });

  it("surfaces the server error detail without navigating", async () => {
    callMock.mockRejectedValueOnce(
      Object.assign(new Error("Session/login: invalid credentials"), {
        name: "RpcError",
        method: "Session/login",
        detail: "invalid credentials",
      }),
    );
    const user = userEvent.setup();
    renderLogin();
    await user.type(screen.getByLabelText(/email/i), "user@example.com");
    await user.type(screen.getByLabelText(/password/i), "wrong");
    await user.click(screen.getByRole("button", { name: /sign in/i }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /invalid credentials/i,
    );
    expect(screen.queryByText("Inbox here")).not.toBeInTheDocument();
    expect(useAuth.getState().ownerEmail).toBeNull();
  });
});
