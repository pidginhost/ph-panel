import { afterEach, beforeEach, expect, it, vi } from "vitest";

// The client remembers that it is redirecting, so every test loads a fresh one.
async function freshClient(onRefresh: () => Promise<boolean | "unavailable">) {
  vi.resetModules();
  const client = await import("@phpanel/core-shared/lib/api/client");
  const onUnauthorized = vi.fn();
  client.setTokenGetter(() => "session-token");
  client.setOnRefresh(onRefresh);
  client.setOnUnauthorized(onUnauthorized);
  return { ...client, onUnauthorized };
}

const location = { pathname: "/domains/abc", search: "?tab=dns", hash: "#records", href: "" };

beforeEach(() => {
  location.href = "";
  vi.stubGlobal("location", location);
  vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("{}", { status: 401 }));
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("sends an expired session to sign-in with the reason and the page to return to", async () => {
  const { apiGet, onUnauthorized } = await freshClient(async () => false);

  const error = await apiGet("/api/account/domains/abc").catch((err: unknown) => err);

  expect((error as Error).message).toBe("Your session has ended. Sign in again.");
  expect(onUnauthorized).toHaveBeenCalledTimes(1);
  expect(location.href).toBe("/login?reason=expired&next=%2Fdomains%2Fabc%3Ftab%3Ddns%23records");

  // Requests still in the queue fail with the same words.
  const later = await apiGet("/api/account/profile").catch((err: unknown) => err);
  expect((later as Error).message).toBe("Your session has ended. Sign in again.");
});

it("keeps the session when the refresh could not be reached", async () => {
  const { apiGet, onUnauthorized } = await freshClient(async () => "unavailable");

  const error = await apiGet("/api/account/domains/abc").catch((err: unknown) => err);

  expect(error).toMatchObject({
    status: 503,
    message: "Could not reach the server to keep you signed in. Check your connection and try again.",
  });
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(onUnauthorized).not.toHaveBeenCalled();
  expect(location.href).toBe("");
});

it("reports a wrong two-factor code after refreshing an expired access token", async () => {
  const { apiPost, onUnauthorized } = await freshClient(async () => true);
  vi.mocked(fetch)
    .mockResolvedValueOnce(new Response("{}", { status: 401 }))
    .mockResolvedValueOnce(new Response(JSON.stringify({ error: "invalid_2fa_code" }), { status: 401 }));

  await expect(apiPost("/api/auth/2fa/disable", { code: "000000" })).rejects.toMatchObject({ code: "invalid_2fa_code" });
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(onUnauthorized).not.toHaveBeenCalled();
});

it("ignores a 401 whose error body finishes after a switch of user", async () => {
  const refresh = vi.fn(async () => true);
  const { apiPost, setTokenGetter, onUnauthorized } = await freshClient(refresh);
  let user = "first";
  setTokenGetter(() => user, () => user);
  const response = new Response("{}", { status: 401 });
  const body = response.clone();
  vi.spyOn(response, "clone").mockReturnValue(body);
  vi.spyOn(body, "json").mockImplementation(async () => {
    user = "second";
    return {};
  });
  vi.mocked(fetch).mockResolvedValueOnce(response);
  await expect(apiPost("/api/account/domains", {})).rejects.toThrow("different user");
  expect(refresh).not.toHaveBeenCalled();
  expect(onUnauthorized).not.toHaveBeenCalled();
});
