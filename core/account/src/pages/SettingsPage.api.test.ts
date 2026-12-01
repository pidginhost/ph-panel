import { afterEach, expect, it, vi } from "vitest";
import { profile } from "../lib/api/account";

afterEach(() => vi.restoreAllMocks());

// /api/account/* is for account users only; a reseller's own profile must
// go through the endpoint every signed-in role may use.
it("reads and saves the profile through the endpoint every role may use", async () => {
  const fetchMock = vi.spyOn(globalThis, "fetch")
    .mockImplementation(async () => new Response(JSON.stringify({ data: {} }), { status: 200 }));

  await profile.get();
  await profile.update({ display_name: "Reseller" });

  expect(fetchMock.mock.calls.map(([url, init]) => [url, init?.method ?? "GET"])).toEqual([
    ["/api/auth/me", "GET"],
    ["/api/auth/me", "PUT"],
  ]);
});
