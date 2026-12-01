import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { apiGet } from "@phpanel/core-shared/lib/api/client";

beforeEach(() => {
  let pending = Promise.resolve();
  vi.stubGlobal("navigator", {
    locks: {
      request: vi.fn((_name: string, run: () => Promise<unknown>) => {
        const next = pending.then(run);
        pending = next.then(() => {}, () => {});
        return next;
      }),
    },
  });
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  useAuthStore.setState({
    user: null, accessToken: null, refreshToken: null, isAuthenticated: false,
    requires2FA: false, challengeToken: null, error: null,
  });
  localStorage.clear();
});

// Tabs share one session. When another tab refreshes it, this tab must
// take the new tokens: presenting the refresh token that tab already used
// is reuse, and the panel ends the session.
it("takes over the tokens another tab refreshed", async () => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  const otherTab = JSON.stringify({
    state: {
      user: null,
      accessToken: "new-access",
      refreshToken: "new-refresh",
      isAuthenticated: true,
      isImpersonating: false,
      impersonationReturnUrl: null,
    },
    version: 0,
  });
  localStorage.setItem("phpanel-auth", otherTab);

  window.dispatchEvent(new StorageEvent("storage", { key: "phpanel-auth", newValue: otherTab }));

  await vi.waitFor(() => expect(useAuthStore.getState().refreshToken).toBe("new-refresh"));
  expect(useAuthStore.getState().accessToken).toBe("new-access");
});

function refreshedResponse() {
  return new Response(JSON.stringify({
    data: { user: null, access_token: "new-access", refresh_token: "new-refresh" },
  }), { status: 200 });
}

it("serializes simultaneous refreshes from separate tabs", async () => {
  vi.resetModules();
  const { useAuthStore: otherTab } = await import("@phpanel/core-shared/stores/auth.store");
  const tokens = { accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true };
  useAuthStore.setState(tokens);
  otherTab.setState(tokens);
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async () => refreshedResponse());

  await Promise.all([useAuthStore.getState().refresh(), otherTab.getState().refresh()]);

  expect(fetchMock).toHaveBeenCalledTimes(1);
  expect(JSON.parse(fetchMock.mock.calls[0][1]!.body as string)).toEqual({ refresh_token: "old-refresh" });
  expect(useAuthStore.getState().refreshToken).toBe("new-refresh");
  expect(otherTab.getState().refreshToken).toBe("new-refresh");
});

it("reads persisted tokens before refresh even when the storage event is delayed", async () => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  localStorage.setItem("phpanel-auth", JSON.stringify({
    state: { accessToken: "new-access", refreshToken: "new-refresh", isAuthenticated: true }, version: 0,
  }));
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async () => refreshedResponse());

  await useAuthStore.getState().refresh();

  expect(fetchMock).not.toHaveBeenCalled();
  expect(useAuthStore.getState().refreshToken).toBe("new-refresh");
});

it("shares a rotation between explicit and automatic refresh", async () => {
  const expiring = `header.${btoa(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 5 }))}.signature`;
  useAuthStore.setState({ accessToken: expiring, refreshToken: "old-refresh", isAuthenticated: true });
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async () => refreshedResponse());

  await Promise.all([useAuthStore.getState().refresh(), apiGet("/api/account/profile")]);

  expect(fetchMock.mock.calls.filter(([url]) => url === "/api/auth/refresh")).toHaveLength(1);
  expect(fetchMock.mock.calls.find(([url]) => url === "/api/account/profile")?.[1]?.headers)
    .toMatchObject({ Authorization: "Bearer new-access" });
});

it("does not restore tokens when another tab logs out during refresh", async () => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  let respond!: (response: Response) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(() => new Promise((resolve) => { respond = resolve; }));
  const pending = useAuthStore.getState().refresh();
  await vi.waitFor(() => expect(respond).toBeDefined());
  localStorage.setItem("phpanel-auth", JSON.stringify({
    state: { user: null, accessToken: null, refreshToken: null, isAuthenticated: false }, version: 0,
  }));
  respond(refreshedResponse());
  await pending;

  expect(useAuthStore.getState().refreshToken).toBeNull();
  expect(useAuthStore.getState().isAuthenticated).toBe(false);
});

it.each(["phpanel-auth", null])("clears auth when storage is removed (%s)", async (key) => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  localStorage.clear();
  window.dispatchEvent(new StorageEvent("storage", { key }));

  await vi.waitFor(() => expect(useAuthStore.getState().isAuthenticated).toBe(false));
  expect(useAuthStore.getState().refreshToken).toBeNull();
});

it("keeps a replacement login when an earlier refresh request fails", async () => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  let reject!: (error: Error) => void;
  vi.spyOn(globalThis, "fetch").mockImplementation(() => new Promise((_resolve, fail) => { reject = fail; }));
  const pending = useAuthStore.getState().refresh();
  await vi.waitFor(() => expect(reject).toBeDefined());
  useAuthStore.setState({ accessToken: "login-access", refreshToken: "login-refresh", isAuthenticated: true });
  reject(new Error("network unavailable"));
  await pending;

  expect(useAuthStore.getState().refreshToken).toBe("login-refresh");
  expect(useAuthStore.getState().isAuthenticated).toBe(true);
});

// A refresh that never reached the panel says nothing about the token.
it.each([
  ["a network error", () => Promise.reject(new TypeError("Failed to fetch"))],
  ["a 502 from the proxy", async () => new Response("Bad Gateway", { status: 502 })],
  ["a 429", async () => new Response("{}", { status: 429 })],
])("keeps the session when refresh fails with %s", async (_name, respond) => {
  const expiring = `header.${btoa(JSON.stringify({ exp: Math.floor(Date.now() / 1000) + 5 }))}.signature`;
  useAuthStore.setState({ accessToken: expiring, refreshToken: "old-refresh", isAuthenticated: true });
  const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (url) => (
    url === "/api/auth/refresh" ? respond() : new Response(JSON.stringify({ data: {} }), { status: 200 })
  ));

  await useAuthStore.getState().refresh();
  expect(useAuthStore.getState().isAuthenticated).toBe(true);
  expect(useAuthStore.getState().refreshToken).toBe("old-refresh");

  // The token is still valid for a few seconds, so the request goes out with it.
  await apiGet("/api/account/profile");
  expect(fetchMock.mock.calls.find(([url]) => url === "/api/account/profile")?.[1]?.headers)
    .toMatchObject({ Authorization: `Bearer ${expiring}` });
  expect(useAuthStore.getState().isAuthenticated).toBe(true);
});

it("ends the session when the panel rejects the refresh token", async () => {
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(JSON.stringify({ error: "refresh_token_revoked" }), { status: 401 }),
  );

  await useAuthStore.getState().refresh();

  expect(useAuthStore.getState().isAuthenticated).toBe(false);
  expect(useAuthStore.getState().refreshToken).toBeNull();
});

// The six code boxes cannot recover from an expired challenge.
it("returns to the password form when the 2FA challenge has expired", async () => {
  useAuthStore.setState({ requires2FA: true, challengeToken: "expired-challenge" });
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(JSON.stringify({ error: "invalid_challenge_token" }), { status: 401 }),
  );

  await useAuthStore.getState().verify2FA("123456");

  expect(useAuthStore.getState()).toMatchObject({
    requires2FA: false,
    challengeToken: null,
    error: "The verification step has expired. Sign in again.",
  });
});

it("keeps the 2FA prompt open after a wrong code", async () => {
  useAuthStore.setState({ requires2FA: true, challengeToken: "challenge" });
  vi.spyOn(globalThis, "fetch").mockResolvedValue(
    new Response(JSON.stringify({ error: "invalid_2fa_code" }), { status: 401 }),
  );

  await useAuthStore.getState().verify2FA("123456");

  expect(useAuthStore.getState()).toMatchObject({ requires2FA: true, challengeToken: "challenge" });
  expect(useAuthStore.getState().error).toBeTruthy();
});

// A failure that carries no words must still tell the user something.
it("says that sign-in failed when the error has no message", async () => {
  vi.spyOn(globalThis, "fetch").mockRejectedValue(new Error(""));
  await useAuthStore.getState().login("dana", "secret");
  expect(useAuthStore.getState()).toMatchObject({ error: "Could not sign in. Try again.", isLoading: false });

  useAuthStore.setState({ requires2FA: true, challengeToken: "challenge", error: null });
  vi.spyOn(globalThis, "fetch").mockRejectedValue("offline");
  await useAuthStore.getState().verify2FA("123456");
  expect(useAuthStore.getState()).toMatchObject({ error: "Could not verify the code. Try again.", isLoading: false });
});

it("does not risk reusing a token without cross-tab locking", async () => {
  vi.stubGlobal("navigator", {});
  useAuthStore.setState({ accessToken: "old-access", refreshToken: "old-refresh", isAuthenticated: true });
  const fetchMock = vi.spyOn(globalThis, "fetch");

  await useAuthStore.getState().refresh();

  expect(fetchMock).not.toHaveBeenCalled();
  expect(useAuthStore.getState().isAuthenticated).toBe(false);
});
